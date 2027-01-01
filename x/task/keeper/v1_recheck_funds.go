package keeper

import (
	"context"
	"encoding/hex"

	"cosmossdk.io/collections"
	errorsmod "cosmossdk.io/errors"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/internal/blockstep"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// The money of a held order. What happens to its verification fee is in
// v1_recheck_verify_fee.go. Holding moves the Worker's net of the order from
// worker_due to recheck_held_amount of its batch; no coin moves, the funds stay in
// the holding account of the batches. Every order leaves again in one of three
// ways, and for every V1 batch, while its member rows are kept:
//
//	worker_due (paid_amount once paid) + recheck_held_amount
//	  + recheck_refunded_amount + forfeited_amount = sum of worker_net
//
//	released   back into worker_due, or paid out if the batch was paid meanwhile;
//	           then it waits while a pending effect can still take the batch back
//	refunded   to the user
//	forfeited  with the batch, when what a paid batch paid is taken back, or when
//	           a refund cannot be paid out

const (
	rcOrderHeld        = types.RecheckOrderStatusV1_RECHECK_ORDER_STATUS_V1_HELD
	rcOrderAuditing    = types.RecheckOrderStatusV1_RECHECK_ORDER_STATUS_V1_AUDITING
	rcOrderQueued      = types.RecheckOrderStatusV1_RECHECK_ORDER_STATUS_V1_QUEUED
	rcOrderReleased    = types.RecheckOrderStatusV1_RECHECK_ORDER_STATUS_V1_RELEASED
	rcOrderRefunded    = types.RecheckOrderStatusV1_RECHECK_ORDER_STATUS_V1_REFUNDED
	rcOrderForfeited   = types.RecheckOrderStatusV1_RECHECK_ORDER_STATUS_V1_FORFEITED
	rcOrderReleaseWait = types.RecheckOrderStatusV1_RECHECK_ORDER_STATUS_V1_RELEASE_WAIT
)

// v1OptionalAmount reads an amount a row may leave unset.
func v1OptionalAmount(amount *shared.Amount) (uint64, error) {
	if amount == nil {
		return 0, nil
	}
	return shared.ParseAmount(*amount)
}

func v1AmountPointer(amount uint64) *shared.Amount {
	out := shared.NewAmount(amount)
	return &out
}

// v1RecheckHoldEarnings takes the earnings of a settled order out of its batch.
// It reports false for an order that earned nothing or whose batch is over.
func (k Keeper) v1RecheckHoldEarnings(ctx context.Context, taskKey types.TaskKey) (bool, uint64, error) {
	member, batch, key, found, err := k.workerBatchOfTask(ctx, taskKey)
	if err != nil || !found {
		return false, 0, err
	}
	if freezeRuleBatch(batch) {
		return k.holdOrderForRecheck(ctx, key, member, batch)
	}
	if !member.Final || workerBatchEnded(batch.Status) {
		return false, 0, nil
	}
	net, err := shared.ParseAmount(member.WorkerNet)
	if err != nil || net == 0 {
		return false, 0, err
	}
	due, err := shared.ParseAmount(batch.WorkerDue)
	if err != nil {
		return false, 0, err
	}
	held, err := v1OptionalAmount(batch.RecheckHeldAmount)
	if err != nil {
		return false, 0, err
	}
	if due < net {
		return false, 0, errorsmod.Wrap(types.ErrInvariantBroken, "worker batch owes less than one of its orders earned")
	}
	total, overflow := checkedAddUint64(held, net)
	if overflow {
		return false, 0, errorsmod.Wrap(types.ErrInvariantBroken, "held earnings overflow")
	}
	batch.WorkerDue, batch.RecheckHeldAmount = shared.NewAmount(due-net), v1AmountPointer(total)
	batch.RecheckHeldCount++
	return true, net, k.WriteWorkerBatch(ctx, key, batch)
}

// v1RecheckBatch returns the batch of a held order and whether it still holds the
// order's earnings. A batch that was forfeited, or paid and then taken back, holds
// nothing any more.
func (k Keeper) v1RecheckBatch(ctx context.Context, order types.RecheckOrderState) (types.WorkerBatchState, collections.Pair[types.AddrKey, uint64], bool, error) {
	worker, err := k.v1WorkerKey(order.Worker)
	if err != nil {
		return types.WorkerBatchState{}, collections.Pair[types.AddrKey, uint64]{}, false, err
	}
	key := collections.Join(worker, order.Period)
	batch, err := k.WorkerBatch.Get(ctx, key)
	if errIsNotFound(err) {
		return batch, key, false, nil
	}
	if err != nil || !freezeRuleBatch(batch) {
		return batch, key, err == nil && batch.RecheckHeldCount != 0, err
	}
	member, err := k.WorkerBatchTask.Get(ctx, types.NewTaskKey(order.TaskId))
	if errIsNotFound(err) {
		return batch, key, false, nil
	}
	return batch, key, err == nil && (member.PayStatus == payRecheckHeld || member.PayStatus == payReviewHeld), err
}

func (k Keeper) v1RecheckHoldingLive(ctx context.Context, order types.RecheckOrderState) (bool, error) {
	_, _, live, err := k.v1RecheckBatch(ctx, order)
	return live, err
}

// v1TakeHeldEarnings takes amount out of what the batch holds.
func v1TakeHeldEarnings(batch *types.WorkerBatchState, amount uint64) error {
	held, err := v1OptionalAmount(batch.RecheckHeldAmount)
	if err != nil {
		return err
	}
	if held < amount || batch.RecheckHeldCount == 0 {
		return errorsmod.Wrap(types.ErrInvariantBroken, "worker batch holds less than one of its held orders")
	}
	batch.RecheckHeldAmount = v1AmountPointer(held - amount)
	batch.RecheckHeldCount--
	return nil
}

// v1RecheckRelease gives the earnings of a held order back to its batch. An order
// that was not audited loses its row and may be picked again later.
func (k Keeper) v1RecheckRelease(ctx context.Context, taskKey types.TaskKey, order types.RecheckOrderState, height uint64) error {
	amount, err := shared.ParseAmount(order.HeldAmount)
	if err != nil {
		return err
	}
	batch, key, live, err := k.v1RecheckBatch(ctx, order)
	if err != nil {
		return err
	}
	if !live {
		return k.v1RecheckEndOrder(ctx, taskKey, order, rcOrderForfeited)
	}
	if freezeRuleBatch(batch) {
		return k.letGoOfRecheckedOrder(ctx, taskKey, order, false)
	}
	// A batch that is not paid yet waits for its pending effects itself.
	if batch.Status == batchSettled {
		pending, err := k.v1PeriodMayForfeit(ctx, key.K1(), order.Period)
		if err != nil {
			return err
		}
		if pending {
			// The verification fee does not wait with the earnings.
			k.v1RecheckReturnVerifyFee(ctx, taskKey, &order)
			order.Status = rcOrderReleaseWait
			if err := k.V1RC.ReleaseWait.Set(ctx, collections.Join3(key.K1(), order.Period, types.Hash32Key(taskKey))); err != nil {
				return err
			}
			return k.V1RC.Order.Set(ctx, taskKey, order)
		}
	}
	if err := v1TakeHeldEarnings(&batch, amount); err != nil {
		return err
	}
	due, err := shared.ParseAmount(batch.WorkerDue)
	if err != nil {
		return err
	}
	due, overflow := checkedAddUint64(due, amount)
	if overflow {
		return errorsmod.Wrap(types.ErrInvariantBroken, "worker batch due overflows")
	}
	if batch.Status == batchSettled {
		// worker_due and paid_amount of a paid batch are the total it was paid,
		// which a later confirmed cheat takes back.
		if err := k.payWorkerBatch(ctx, key, &batch, amount, height); err != nil {
			return err
		}
		if batch.PaidAmount != nil {
			batch.PaidAmount = v1AmountPointer(due)
		}
	}
	batch.WorkerDue = shared.NewAmount(due)
	if err := k.WriteWorkerBatch(ctx, key, batch); err != nil {
		return err
	}
	return k.v1RecheckEndOrder(ctx, taskKey, order, rcOrderReleased)
}

// v1RecheckRefund gives the earnings of a held order back to the user. If they
// cannot be paid out (the note tree of a closed private session is full), they are
// forfeited: an order that failed its audit never pays the Worker.
func (k Keeper) v1RecheckRefund(ctx context.Context, taskKey types.TaskKey, order types.RecheckOrderState) error {
	amount, err := shared.ParseAmount(order.HeldAmount)
	if err != nil {
		return err
	}
	batch, key, live, err := k.v1RecheckBatch(ctx, order)
	if err != nil {
		return err
	}
	if !live {
		return k.v1RecheckEndOrder(ctx, taskKey, order, rcOrderForfeited)
	}
	if freezeRuleBatch(batch) {
		return k.letGoOfRecheckedOrder(ctx, taskKey, order, true)
	}
	if err := v1TakeHeldEarnings(&batch, amount); err != nil {
		return err
	}
	status := rcOrderRefunded
	if cause := blockstep.Run(ctx, func(ctx context.Context) error { return k.v1RefundUser(ctx, taskKey, amount) }); cause != nil {
		sdk.UnwrapSDKContext(ctx).Logger().Error("the refund of a rechecked order cannot be paid out; it is forfeited",
			"task_id", hex.EncodeToString(taskKey), "amount", amount, "error", cause.Error())
		status = rcOrderForfeited
		err = k.v1ForfeitHeld(ctx, &batch, amount)
	} else {
		var refunded uint64
		if refunded, err = v1OptionalAmount(batch.RecheckRefundedAmount); err != nil {
			return err
		}
		refunded, overflow := checkedAddUint64(refunded, amount)
		if overflow {
			return errorsmod.Wrap(types.ErrInvariantBroken, "refunded earnings overflow")
		}
		batch.RecheckRefundedAmount = v1AmountPointer(refunded)
	}
	if err != nil {
		return err
	}
	if err := k.WriteWorkerBatch(ctx, key, batch); err != nil {
		return err
	}
	return k.v1RecheckEndOrder(ctx, taskKey, order, status)
}

// v1RecheckEndOrder ends an order's part in the rechecks. The row of an audited
// order stays until the cleanup of the task.
func (k Keeper) v1RecheckEndOrder(ctx context.Context, taskKey types.TaskKey, order types.RecheckOrderState, status types.RecheckOrderStatusV1) error {
	audited := order.AuditHeight != 0
	k.v1RecheckReturnVerifyFee(ctx, taskKey, &order)
	returned, owed := v1VerifyFeeOfEndedOrder(order)
	if err := emitTypedEvent(ctx, &types.EventRecheckOrderEnded{
		TaskId: v1CloneBytes(taskKey), TriggerTaskId: v1CloneBytes(order.TriggerTaskId), Worker: order.Worker,
		Status: status, Audited: audited, Amount: order.HeldAmount,
		VerificationFeeRefund: returned, VerificationFeeRefundArrears: owed,
	}); err != nil {
		return err
	}
	if !audited {
		return k.V1RC.Order.Remove(ctx, taskKey)
	}
	order.Status, order.HeldAmount = status, shared.NewAmount(0)
	return k.V1RC.Order.Set(ctx, taskKey, order)
}

// v1RecheckForfeitHeld sends everything a batch still holds to the security fund
// and adds it to forfeited_amount: the batch is forfeited, or what it paid is taken
// back. The held orders find nothing left later. The caller stores the batch.
func (k Keeper) v1RecheckForfeitHeld(ctx context.Context, batch *types.WorkerBatchState) (uint64, error) {
	if batch.RecheckHeldCount == 0 {
		return 0, nil
	}
	held, err := v1OptionalAmount(batch.RecheckHeldAmount)
	if err != nil {
		return 0, err
	}
	if err := k.v1ForfeitHeld(ctx, batch, held); err != nil {
		return 0, err
	}
	batch.RecheckHeldAmount, batch.RecheckHeldCount = v1AmountPointer(0), 0
	return held, nil
}

// v1ForfeitHeld forfeits held earnings and adds them to forfeited_amount.
func (k Keeper) v1ForfeitHeld(ctx context.Context, batch *types.WorkerBatchState, amount uint64) error {
	forfeited, err := shared.ParseAmount(batch.ForfeitedAmount)
	if err != nil {
		return err
	}
	forfeited, overflow := checkedAddUint64(forfeited, amount)
	if overflow {
		return errorsmod.Wrap(types.ErrInvariantBroken, "worker batch forfeited amount overflows")
	}
	if amount != 0 {
		if err := k.v1ForfeitToSecurityFund(ctx, amount); err != nil {
			return err
		}
	}
	batch.ForfeitedAmount = shared.NewAmount(forfeited)
	return nil
}

// v1PeriodMayForfeit reports whether a pending effect can still forfeit, or take
// back, the Worker's batch of the period. The batch's own hold count does not
// tell: an effect confirmed after the batch was paid adds nothing to it.
func (k Keeper) v1PeriodMayForfeit(ctx context.Context, worker types.AddrKey, period uint64) (bool, error) {
	iter, err := k.V1C2.WorkerPendingIdx.Iterate(ctx, collections.NewPrefixedPairRange[types.AddrKey, uint64](worker))
	if err != nil {
		return false, err
	}
	defer iter.Close()
	for ; iter.Valid(); iter.Next() {
		key, err := iter.Key()
		if err != nil {
			return false, err
		}
		effect, err := k.V1C2.PendingEffect.Get(ctx, key.K2())
		if errIsNotFound(err) {
			continue
		}
		if err != nil {
			return false, err
		}
		if effect.TriggerPeriod == period && !effect.KeepBatch {
			return true, nil
		}
	}
	return false, nil
}

// v1RecheckEffectResolved has the orders that waited for a pending effect of the
// period looked at again. The read is free, as in v1WorkerHasRecheck.
func (k Keeper) v1RecheckEffectResolved(ctx context.Context, worker types.AddrKey, period uint64) error {
	waiting, err := v1AnyRow(withoutGas(ctx), k.V1RC.ReleaseWait, collections.NewSuperPrefixedTripleRange[types.AddrKey, uint64, types.Hash32Key](worker, period))
	if err != nil || !waiting {
		return err
	}
	return k.V1RC.ReleaseCheck.Set(ctx, collections.Join(worker, period))
}

// v1RecheckReleaseWaiting releases the orders of a batch that waited for a pending
// effect, a bounded number per block.
func (k Keeper) v1RecheckReleaseWaiting(ctx context.Context, key collections.Pair[types.AddrKey, uint64], height uint64) error {
	pending, err := k.v1PeriodMayForfeit(ctx, key.K1(), key.K2())
	if err != nil {
		return err
	}
	if !pending {
		iter, err := k.V1RC.ReleaseWait.Iterate(ctx, collections.NewSuperPrefixedTripleRange[types.AddrKey, uint64, types.Hash32Key](key.K1(), key.K2()))
		if err != nil {
			return err
		}
		var tasks []types.TaskKey
		more := false
		for ; iter.Valid(); iter.Next() {
			if more = len(tasks) == rcOrderItemsPerBlock; more {
				break
			}
			row, err := iter.Key()
			if err != nil {
				_ = iter.Close()
				return err
			}
			tasks = append(tasks, types.NewTaskKey(row.K3()))
		}
		if err := iter.Close(); err != nil {
			return err
		}
		for _, taskKey := range tasks {
			if err := k.V1RC.ReleaseWait.Remove(ctx, collections.Join3(key.K1(), key.K2(), types.Hash32Key(taskKey))); err != nil {
				return err
			}
			order, err := k.V1RC.Order.Get(ctx, taskKey)
			if err != nil {
				return err
			}
			if err := k.v1RecheckRelease(ctx, taskKey, order, height); err != nil {
				return err
			}
		}
		if more {
			return nil
		}
	}
	return k.V1RC.ReleaseCheck.Remove(ctx, key)
}

// v1RefundUser returns held earnings of a settled order to its user, out of the
// holding account of the batches. The session's rows outlive the order's.
func (k Keeper) v1RefundUser(ctx context.Context, taskKey types.TaskKey, amount uint64) error {
	if amount == 0 {
		return nil
	}
	core, err := k.TaskCore.Get(ctx, taskKey)
	if err != nil {
		return err
	}
	_, err = k.v1RefundSession(ctx, shared.TaskChallengeEffectModuleName, core.SessionId, nil, amount)
	return err
}

// v1RefundSession pays amount out of the module account from to the user of a
// session: to the balance of the session, or to where the session refunds once it is
// closed. A payment that comes late brings that target along, for the case that the
// session is cleaned up. It reports whether the balance was paid. The caller books
// the amount on the ledger of from.
func (k Keeper) v1RefundSession(ctx context.Context, from string, sessionID []byte, stored *types.SessionRefundTargetV1, amount uint64) (bool, error) {
	sessionKey, err := sessionStoreKey(sessionID)
	if err != nil {
		return false, err
	}
	stream, err := k.ReadStream(ctx, sessionKey)
	if err != nil && (stored == nil || !errIsNotFound(err)) {
		return false, err
	}
	if err == nil && stream.Status != types.SessionStatus_SESSION_STATUS_CLOSED {
		if err := k.v1SendModule(ctx, from, shared.TaskEscrowModuleName, amount); err != nil {
			return false, err
		}
		balance, err := shared.ParseAmount(stream.Balance)
		if err != nil {
			return false, err
		}
		next, overflow := checkedAddUint64(balance, amount)
		if overflow {
			return false, errorsmod.Wrap(types.ErrInvariantBroken, "session balance overflows")
		}
		previous := stream
		stream.Balance = shared.NewAmount(next)
		return true, k.replaceStreamState(ctx, previous, stream)
	}
	if stored == nil {
		stored = v1SessionRefundTarget(stream)
	}
	return false, k.v1RefundTarget(ctx, from, sessionID, stored, amount)
}

// v1SessionRefundTarget is where a session refunds once it is closed: its own target,
// or the account of its owner.
func v1SessionRefundTarget(stream types.StreamState) *types.SessionRefundTargetV1 {
	if target := stream.GetRefundTarget(); target != nil {
		return cloneRefundTarget(target)
	}
	return &types.SessionRefundTargetV1{
		Kind:        types.SessionRefundKindV1_SESSION_REFUND_KIND_V1_ACCOUNT,
		Destination: &types.SessionRefundTargetV1_AccountAddress{AccountAddress: stream.OwnerUserAddress},
	}
}

func (k Keeper) v1RefundTarget(ctx context.Context, from string, sessionID []byte, refund *types.SessionRefundTargetV1, amount uint64) error {
	switch refund.Kind {
	case types.SessionRefundKindV1_SESSION_REFUND_KIND_V1_SHIELD_NOTE:
		hook := k.getShieldRefundHook()
		if hook == nil {
			return errorsmod.Wrap(types.ErrInvariantBroken, "SHIELD_NOTE session refund hook is not wired")
		}
		// The slot reserved for the close is used up; a partial refund takes one
		// of its own and gives it back.
		if err := hook.ReserveShieldPartialWithdrawSlot(ctx); err != nil {
			return err
		}
		if err := k.v1SendModule(ctx, from, shared.ShieldPoolModuleName, amount); err != nil {
			return err
		}
		return hook.OnShieldSessionRefund(ctx, sessionID, refund.GetNoteCommitment(), amount, false)
	case types.SessionRefundKindV1_SESSION_REFUND_KIND_V1_ACCOUNT:
		recipient, err := k.sessionAddressToStore("recheck refund target", refund.GetAccountAddress())
		if err != nil {
			return err
		}
		coins, err := k.sessionCoins(ctx, amount)
		if err != nil {
			return err
		}
		return k.bankKeeper.SendCoinsFromModuleToAccount(ctx, from, sdk.AccAddress(recipient), coins)
	default:
		return errorsmod.Wrapf(types.ErrInvariantBroken, "unsupported session refund kind %d", refund.Kind)
	}
}

// v1AnyRow reports whether the range holds a row.
func v1AnyRow[K any](ctx context.Context, set collections.KeySet[K], ranger collections.Ranger[K]) (bool, error) {
	iter, err := set.Iterate(ctx, ranger)
	if err != nil {
		return false, err
	}
	defer iter.Close()
	return iter.Valid(), nil
}
