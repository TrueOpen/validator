package keeper

import (
	"context"

	"cosmossdk.io/collections"
	errorsmod "cosmossdk.io/errors"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/internal/blockstep"
	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// The payment of Workers under freeze_rule 1. Nothing is paid where an order is
// settled: Workers with something ready queue up, one place per Worker however many
// batches it has, and are paid at the very end of the block, after every conclusion and
// penalty of it. A freeze takes the Worker out of the queue.

const (
	// One turn of a Worker pays this many batches, or this many single orders.
	payTurnBatches = 8
	payTurnOrders  = 64
	// ordersPerBatchShare single orders count as one batch in the limit of the block.
	ordersPerBatchShare = 8
	payRetriesPerBlock  = 64
)

// workerPayHeld reports what holds the pay of a Worker. A pending penalty holds all of it;
// a freeze alone holds nothing that is released.
func (k Keeper) workerPayHeld(ctx context.Context, worker types.AddrKey) (frozen, penalty bool, err error) {
	if frozen, err = k.Freeze.Row.Has(ctx, worker); err != nil {
		return false, false, err
	}
	penalty, err = k.hasPendingPenalty(ctx, worker)
	return frozen, penalty, err
}

func (k Keeper) workerPayReady(ctx context.Context, worker types.AddrKey, frozen bool) (bool, error) {
	if ready, err := v1AnyRow(ctx, k.Freeze.Released, collections.NewPrefixedPairRange[types.AddrKey, types.Hash32Key](worker)); err != nil || ready || frozen {
		return ready, err
	}
	if ready, err := v1AnyRow(ctx, k.Freeze.QueuedBatch, collections.NewPrefixedPairRange[types.AddrKey, uint64](worker)); err != nil || ready {
		return ready, err
	}
	return v1AnyRow(ctx, k.Freeze.LateDue, collections.NewPrefixedPairRange[types.AddrKey, types.Hash32Key](worker))
}

// enterPayQueue puts a Worker with something ready to be paid at the end of the queue,
// unless its pay is held, or it waits after a failed payment.
func (k Keeper) enterPayQueue(ctx context.Context, worker types.AddrKey) error {
	if queued, err := k.Freeze.PayQueue.Has(ctx, worker); err != nil || queued {
		return err
	}
	if waits, err := k.Freeze.PayRetry.Has(ctx, worker); err != nil || waits {
		return err
	}
	frozen, penalty, err := k.workerPayHeld(ctx, worker)
	if err != nil || penalty {
		return err
	}
	if ready, err := k.workerPayReady(ctx, worker, frozen); err != nil || !ready {
		return err
	}
	sequence, err := nextNumber(ctx, k.Freeze.NextPay)
	if err != nil {
		return err
	}
	address, err := k.v1Address(worker)
	if err != nil {
		return err
	}
	if err := k.Freeze.PayOrder.Set(ctx, collections.Join(sequence, worker)); err != nil {
		return err
	}
	return k.Freeze.PayQueue.Set(ctx, worker, types.WorkerPayQueueState{Worker: address, Sequence: sequence})
}

// leavePayQueue takes a Worker out of the queue, and out of the wait after a failure.
func (k Keeper) leavePayQueue(ctx context.Context, worker types.AddrKey) error {
	place, err := k.Freeze.PayQueue.Get(ctx, worker)
	if err != nil && !errIsNotFound(err) {
		return err
	}
	if err == nil {
		if err := k.Freeze.PayOrder.Remove(ctx, collections.Join(place.Sequence, worker)); err != nil {
			return err
		}
		if err := k.Freeze.PayQueue.Remove(ctx, worker); err != nil {
			return err
		}
	}
	return k.clearPayRetry(ctx, worker)
}

func (k Keeper) clearPayRetry(ctx context.Context, worker types.AddrKey) error {
	at, err := k.Freeze.PayRetry.Get(ctx, worker)
	if errIsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := k.Freeze.PayRetryDue.Remove(ctx, collections.Join(at, worker)); err != nil {
		return err
	}
	return k.Freeze.PayRetry.Remove(ctx, worker)
}

// payWorkerNet is the only way earnings of orders get to a Worker under freeze_rule 1.
// released is set for an order that a freeze does not hold any more.
func (k Keeper) payWorkerNet(ctx context.Context, worker types.AddrKey, address string, id []byte, released bool, amount, height uint64) error {
	frozen, penalty, err := k.workerPayHeld(ctx, worker)
	if err != nil {
		return err
	}
	if penalty || (frozen && !released) {
		return errorsmod.Wrap(types.ErrInvariantBroken, "the pay of the Worker is held")
	}
	return k.creditWorkerNet(ctx, address, id, amount, height)
}

// creditWorkerNet moves amount out of the account of the batches and credits it.
func (k Keeper) creditWorkerNet(ctx context.Context, address string, id []byte, amount, height uint64) error {
	if amount == 0 {
		return nil
	}
	if err := k.moveHeldBatchFunds(ctx, hubtypes.RewardsModuleName, amount); err != nil {
		return err
	}
	return k.hubKeeper.CreditTaskSettlementEarnings(ctx, id, id, []hubtypes.TaskEarningsCredit{
		{Beneficiary: address, Amount: shared.NewAmount(amount)},
	}, height)
}

// processWorkerPay pays the Workers in the queue, the longest wait first. limit is the
// number of batches of one block; single orders count for a share of a batch.
func (k Keeper) processWorkerPay(ctx context.Context, height, limit uint64) error {
	if err := sweepDueRows(ctx, k, k.Freeze.PayRetryDue, dueBy(pairHeight[types.AddrKey], height), height, payRetriesPerBlock,
		func(ctx context.Context, due collections.Pair[uint64, types.AddrKey]) error {
			worker := append(types.AddrKey(nil), due.K2()...)
			if err := k.clearPayRetry(ctx, worker); err != nil {
				return err
			}
			return k.enterPayQueue(ctx, worker)
		}, nil); err != nil {
		return err
	}
	budget := limit * ordersPerBatchShare
	for turns := uint64(0); turns < limit && budget > 0; turns++ {
		worker, found, err := k.nextPaidWorker(ctx)
		if err != nil || !found {
			return err
		}
		used, failed := uint64(0), false
		cause := blockstep.Run(ctx, func(ctx context.Context) (err error) {
			used, failed, err = k.payWorkerTurn(ctx, worker, budget, height)
			return err
		})
		if cause != nil || (failed && used == 0) {
			if err := k.deferWorkerPay(ctx, worker, height); err != nil {
				return err
			}
			if cause != nil {
				sdk.UnwrapSDKContext(ctx).Logger().Error("the turn of a Worker in the payment queue failed", "error", cause.Error())
			}
			budget--
			continue
		}
		if used == 0 {
			// What is left of the block is too little for its next batch.
			return nil
		}
		budget -= used
	}
	return nil
}

func (k Keeper) nextPaidWorker(ctx context.Context) (types.AddrKey, bool, error) {
	iter, err := k.Freeze.PayOrder.Iterate(ctx, nil)
	if err != nil {
		return nil, false, err
	}
	defer iter.Close()
	if !iter.Valid() {
		return nil, false, nil
	}
	key, err := iter.Key()
	return append(types.AddrKey(nil), key.K2()...), err == nil, err
}

// payWorkerTurn pays the batches of a Worker that are ready, or when there is none, its
// single orders. Every payment stands on its own: one that fails is left where it is.
// The Worker then goes to the end of the queue if there is more. used is what it took of
// the budget; a payment that failed takes nothing, and failed reports it.
func (k Keeper) payWorkerTurn(ctx context.Context, worker types.AddrKey, budget, height uint64) (used uint64, failed bool, err error) {
	frozen, _, err := k.workerPayHeld(ctx, worker)
	if err != nil {
		return 0, false, err
	}
	var periods []uint64
	if !frozen {
		if periods, err = firstPairSuffixes(ctx, k.Freeze.QueuedBatch, worker, payTurnBatches); err != nil {
			return 0, false, err
		}
	}
	pay := func(cost uint64, step func(context.Context) error) {
		if cause := blockstep.Run(ctx, step); cause != nil {
			failed = true
			sdk.UnwrapSDKContext(ctx).Logger().Error("a payment to a Worker failed and is tried again", "error", cause.Error())
			return
		}
		used += cost
	}
	for _, period := range periods {
		if used+ordersPerBatchShare > budget {
			break
		}
		pay(ordersPerBatchShare, func(ctx context.Context) error {
			return k.payFrozenRuleBatch(ctx, collections.Join(worker, period), height)
		})
	}
	if len(periods) == 0 {
		limit := int(min(budget, payTurnOrders))
		orders, err := firstPairSuffixes(ctx, k.Freeze.Released, worker, limit)
		if err != nil {
			return 0, false, err
		}
		if !frozen && len(orders) < limit {
			due, err := firstPairSuffixes(ctx, k.Freeze.LateDue, worker, limit-len(orders))
			if err != nil {
				return 0, false, err
			}
			orders = append(orders, due...)
		}
		if len(orders) == 0 {
			// Its orders were taken by a recheck or refunded meanwhile.
			return 1, false, k.leavePayQueue(ctx, worker)
		}
		for _, order := range orders {
			pay(1, func(ctx context.Context) error { return k.paySingleOrder(ctx, worker, types.NewTaskKey(order), height) })
		}
	}
	if used == 0 {
		return 0, failed, nil
	}
	if err := k.V1C2.DeadlineRetry.Remove(ctx, payRetryKey(worker)); err != nil {
		return 0, false, err
	}
	if err := k.settleCarry(ctx, worker); err != nil {
		return 0, false, err
	}
	if err := k.leavePayQueue(ctx, worker); err != nil {
		return 0, false, err
	}
	return used, failed, k.enterPayQueue(ctx, worker)
}

// payFrozenRuleBatch pays a queued batch.
func (k Keeper) payFrozenRuleBatch(ctx context.Context, key collections.Pair[types.AddrKey, uint64], height uint64) error {
	batch, err := k.WorkerBatch.Get(ctx, key)
	if err != nil {
		return err
	}
	if batch.Status != batchQueued || !workerBatchPayable(batch) {
		return errorsmod.Wrap(types.ErrInvariantBroken, "a batch that is not ready is in the payment queue")
	}
	due, err := shared.ParseAmount(batch.WorkerDue)
	if err != nil {
		return err
	}
	if err := k.payWorkerNet(ctx, key.K1(), batch.OperatorAddress, workerBatchID(sdkChainID(ctx), key.K1(), batch.Period), false, due, height); err != nil {
		return err
	}
	if err := emitTypedEvent(ctx, &types.EventWorkerBatchSettled{
		OperatorAddress: batch.OperatorAddress, Period: batch.Period, Paid: batch.WorkerDue, TaskCount: batch.TaskCount,
	}); err != nil {
		return err
	}
	batch.Status, batch.SettledHeight, batch.PaidAmount = batchSettled, height, v1AmountPointer(due)
	if err := k.v1ScheduleBatchPrune(ctx, key, height); err != nil {
		return err
	}
	return k.WriteWorkerBatch(ctx, key, batch)
}

// paySingleOrder pays an order that is not paid with a batch.
func (k Keeper) paySingleOrder(ctx context.Context, worker types.AddrKey, taskKey types.TaskKey, height uint64) error {
	money, found, err := k.orderMoneyOf(ctx, taskKey)
	if err != nil {
		return err
	}
	if !found || (money.status != payLateDue && money.status != payReleased) {
		return errorsmod.Wrap(types.ErrInvariantBroken, "an order that is not due is in the payment queue")
	}
	amount, err := shared.ParseAmount(money.amount)
	if err != nil {
		return err
	}
	if err := k.payWorkerNet(ctx, worker, money.address, workerOrderPayID(sdkChainID(ctx), taskKey), money.status == payReleased, amount, height); err != nil {
		return err
	}
	return k.moveOrderMoney(ctx, money, payPaid, money.reviewPaid, 0)
}

func payRetryKey(worker types.AddrKey) collections.Pair[uint32, []byte] {
	return collections.Join(types.V1DeadlineWorkerPay, v1CloneBytes(worker))
}

// deferWorkerPay takes a Worker whose payment failed out of the queue for a while. The
// wait doubles with every failure.
func (k Keeper) deferWorkerPay(ctx context.Context, worker types.AddrKey, height uint64) error {
	if err := k.leavePayQueue(ctx, worker); err != nil {
		return err
	}
	at, _, err := k.v1DeferDeadline(ctx, types.V1DeadlineWorkerPay, worker, height)
	if err != nil {
		return err
	}
	return k.setPayRetry(ctx, worker, at)
}

func (k Keeper) setPayRetry(ctx context.Context, worker types.AddrKey, at uint64) error {
	if err := k.Freeze.PayRetryDue.Set(ctx, collections.Join(at, worker)); err != nil {
		return err
	}
	return k.Freeze.PayRetry.Set(ctx, worker, at)
}

// firstPairSuffixes returns the second parts of the first limit keys that begin with
// prefix.
func firstPairSuffixes[A, B any](ctx context.Context, set collections.KeySet[collections.Pair[A, B]], prefix A, limit int) ([]B, error) {
	iter, err := set.Iterate(ctx, collections.NewPrefixedPairRange[A, B](prefix))
	if err != nil {
		return nil, err
	}
	defer iter.Close()
	var out []B
	for ; iter.Valid() && len(out) < limit; iter.Next() {
		key, err := iter.Key()
		if err != nil {
			return nil, err
		}
		out = append(out, key.K2())
	}
	return out, nil
}
