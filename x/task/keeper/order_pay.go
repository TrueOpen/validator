package keeper

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"slices"

	"cosmossdk.io/collections"
	errorsmod "cosmossdk.io/errors"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/internal/blockstep"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// Where the money of one order is, under freeze_rule 1. The status of the member row
// decides, not the sums of the batch: two orders of one batch can be apart, and what
// was refunded or paid for one must not be taken from the other. For every batch
//
//	worker_due (paid_amount once paid) + late_due + recheck_held + review_held
//	  + recheck_refunded + other_refunded + direct_paid + forfeited = member_net_total
//
// OrderPay moves an order and its batch together. The payment of a whole batch is the
// one exception: its orders stay BATCH_DUE, which reads as paid once the batch is.

const (
	payUnset       = types.OrderPayStatusV1_ORDER_PAY_STATUS_V1_UNSPECIFIED
	payOpenReview  = types.OrderPayStatusV1_ORDER_PAY_STATUS_V1_OPEN_IN_REVIEW
	payReleased    = types.OrderPayStatusV1_ORDER_PAY_STATUS_V1_LATE_DUE_RELEASED
	payReviewHeld  = types.OrderPayStatusV1_ORDER_PAY_STATUS_V1_REVIEW_HELD
	payOpen        = types.OrderPayStatusV1_ORDER_PAY_STATUS_V1_OPEN
	payBatchDue    = types.OrderPayStatusV1_ORDER_PAY_STATUS_V1_BATCH_DUE
	payLateDue     = types.OrderPayStatusV1_ORDER_PAY_STATUS_V1_LATE_DUE
	payRecheckHeld = types.OrderPayStatusV1_ORDER_PAY_STATUS_V1_RECHECK_HELD
	payPaid        = types.OrderPayStatusV1_ORDER_PAY_STATUS_V1_PAID
	payRefunded    = types.OrderPayStatusV1_ORDER_PAY_STATUS_V1_REFUNDED
	payForfeited   = types.OrderPayStatusV1_ORDER_PAY_STATUS_V1_FORFEITED

	workerOrderPayDomainV1 = "TRUEOPEN_WORKER_ORDER_PAY_V1"
	refundsOwedPerBlock    = 64
)

// freezeRuleBatch reports a batch under freeze_rule 1.
func freezeRuleBatch(batch types.WorkerBatchState) bool { return batch.Created != nil }

// batchHoldsFunds reports money of a batch, or an order of it, that is not at its end.
func batchHoldsFunds(batch types.WorkerBatchState) (bool, error) {
	if !workerBatchEnded(batch.Status) || batch.OpenTaskCount != 0 || batch.RecheckHeldCount != 0 {
		return true, nil
	}
	for _, amount := range []*shared.Amount{batch.LateDueAmount, batch.ReviewHeldAmount} {
		if value, err := v1OptionalAmount(amount); err != nil || value != 0 {
			return true, err
		}
	}
	return false, nil
}

// indexFreezeBatch keeps the derived rows of a batch under freeze_rule 1.
func (k Keeper) indexFreezeBatch(ctx context.Context, key collections.Pair[types.AddrKey, uint64], batch types.WorkerBatchState) error {
	funds, err := batchHoldsFunds(batch)
	if err != nil {
		return err
	}
	if !funds {
		if funds, err = k.batchHasDetached(ctx, key); err != nil {
			return err
		}
	}
	if err := setMember(ctx, k.Freeze.FundsBatch, key, funds); err != nil {
		return err
	}
	return setMember(ctx, k.Freeze.QueuedBatch, key, batch.Status == batchQueued)
}

func (k Keeper) batchHasDetached(ctx context.Context, key collections.Pair[types.AddrKey, uint64]) (bool, error) {
	return v1AnyRow(ctx, k.Freeze.Detached, collections.NewSuperPrefixedTripleRange[types.AddrKey, uint64, types.Hash32Key](key.K1(), key.K2()))
}

func setMember[K any](ctx context.Context, set collections.KeySet[K], key K, in bool) error {
	if in {
		return set.Set(ctx, key)
	}
	return set.Remove(ctx, key)
}

// orderPayStatus is the status of a member with the payment of its batch counted.
func orderPayStatus(member types.WorkerBatchTaskState, batch types.WorkerBatchState) types.OrderPayStatusV1 {
	if member.PayStatus == payBatchDue && batch.Status == batchSettled {
		return payPaid
	}
	return member.PayStatus
}

// orderPayMoves are the steps moveOrderPay takes.
var orderPayMoves = map[types.OrderPayStatusV1][]types.OrderPayStatusV1{
	payOpen:        {payOpenReview, payBatchDue, payLateDue, payRefunded, payForfeited},
	payBatchDue:    {payRecheckHeld, payReviewHeld, payReleased, payRefunded},
	payLateDue:     {payRecheckHeld, payReviewHeld, payReleased, payRefunded, payPaid},
	payRecheckHeld: {payReviewHeld, payBatchDue, payLateDue, payRefunded},
	payReviewHeld:  {payLateDue, payReleased, payRefunded, payForfeited},
	payReleased:    {payRefunded, payPaid},
}

func orderPayCanMove(from, to types.OrderPayStatusV1) bool {
	return slices.Contains(orderPayMoves[from], to)
}

// batchTakesPay reports whether an order can go to a status where its batch stands. What
// a review or a freeze let go of is paid on its own, wherever the batch stands.
func batchTakesPay(batch types.WorkerBatchStatusV1, from, to types.OrderPayStatusV1) bool {
	switch {
	case to == payBatchDue:
		return !workerBatchEnded(batch)
	case to == payLateDue && from != payReviewHeld:
		return workerBatchEnded(batch)
	case to == payForfeited && from != payReviewHeld:
		return workerBatchForfeited(batch)
	}
	return true
}

// adjustAmount adds to, or takes from, an amount that may be unset.
func adjustAmount(amount **shared.Amount, delta uint64, add bool) error {
	value, err := v1OptionalAmount(*amount)
	if err != nil {
		return err
	}
	if add {
		sum, overflow := checkedAddUint64(value, delta)
		if overflow {
			return errorsmod.Wrap(types.ErrInvariantBroken, "worker batch amount overflows")
		}
		*amount = v1AmountPointer(sum)
		return nil
	}
	if value < delta {
		return errorsmod.Wrap(types.ErrInvariantBroken, "worker batch holds less than one of its orders")
	}
	*amount = v1AmountPointer(value - delta)
	return nil
}

func adjustBatchBucket(batch *types.WorkerBatchState, from, status types.OrderPayStatusV1, net uint64, add bool) error {
	switch status {
	case payBatchDue:
		due := &batch.WorkerDue
		if err := adjustAmount(&due, net, add); err != nil {
			return err
		}
		batch.WorkerDue = *due
		return nil
	case payLateDue, payReleased:
		return adjustAmount(&batch.LateDueAmount, net, add)
	case payReviewHeld:
		return adjustAmount(&batch.ReviewHeldAmount, net, add)
	case payRecheckHeld:
		if add {
			batch.RecheckHeldCount++
		} else if batch.RecheckHeldCount == 0 {
			return errorsmod.Wrap(types.ErrInvariantBroken, "worker batch counts no order that a recheck holds")
		} else {
			batch.RecheckHeldCount--
		}
		return adjustAmount(&batch.RecheckHeldAmount, net, add)
	case payPaid:
		return adjustAmount(&batch.DirectPaidAmount, net, add)
	case payRefunded:
		if from == payRecheckHeld {
			return adjustAmount(&batch.RecheckRefundedAmount, net, add)
		}
		return adjustAmount(&batch.OtherRefundedAmount, net, add)
	case payForfeited:
		forfeited := &batch.ForfeitedAmount
		if err := adjustAmount(&forfeited, net, add); err != nil {
			return err
		}
		batch.ForfeitedAmount = *forfeited
		return nil
	default:
		return nil
	}
}

// moveOrderPay gives a member order a new status and moves its worker_net between the
// sums of the batch. Coins move where the caller moves them. The caller stores the
// batch; the member is stored here.
func (k Keeper) moveOrderPay(ctx context.Context, key collections.Pair[types.AddrKey, uint64], member *types.WorkerBatchTaskState, batch *types.WorkerBatchState, to types.OrderPayStatusV1, caseID uint64) error {
	from := orderPayStatus(*member, *batch)
	if !orderPayCanMove(from, to) || !batchTakesPay(batch.Status, from, to) {
		return errorsmod.Wrapf(types.ErrInvariantBroken, "the pay of an order cannot go from %s to %s", from, to)
	}
	net, err := shared.ParseAmount(member.WorkerNet)
	if err != nil {
		return err
	}
	if from == payOpen {
		if err := adjustAmount(&batch.MemberNetTotal, net, true); err != nil {
			return err
		}
	} else if err := adjustBatchBucket(batch, from, from, net, false); err != nil {
		return err
	}
	if err := adjustBatchBucket(batch, from, to, net, true); err != nil {
		return err
	}
	member.PayStatus = to
	taskKey := types.NewTaskKey(member.TaskId)
	if from == payOpen && member.Final {
		if err := k.Freeze.Detached.Remove(ctx, collections.Join3(key.K1(), key.K2(), types.Hash32Key(taskKey))); err != nil {
			return err
		}
	}
	single := collections.Join(key.K1(), types.Hash32Key(taskKey))
	if from == payLateDue || to == payLateDue {
		if err := setMember(ctx, k.Freeze.LateDue, single, to == payLateDue); err != nil {
			return err
		}
	}
	if from == payReleased || to == payReleased {
		if err := setMember(ctx, k.Freeze.Released, single, to == payReleased); err != nil {
			return err
		}
	}
	if err := k.WorkerBatchTask.Set(ctx, taskKey, *member); err != nil {
		return err
	}
	return emitOrderPay(ctx, taskKey, member.OperatorAddress, member.Period, from, to, member.WorkerNet, caseID)
}

func emitOrderPay(ctx context.Context, taskKey types.TaskKey, worker string, period uint64, from, to types.OrderPayStatusV1, amount shared.Amount, caseID uint64) error {
	return emitTypedEvent(ctx, &types.EventOrderPayChanged{
		TaskId: v1CloneBytes(taskKey), Worker: worker, Period: period, OldStatus: from, NewStatus: to, Amount: amount, CaseId: caseID,
	})
}

// closeOrderPay is closeWorkerBatchTask under freeze_rule 1: the order is settled and
// what it earned waits in the batch, or for a payment of its own when the batch is paid
// already. No batch is forfeited: that is up to the penalty of the Worker. An order of a
// batch that was forfeited before the chain had the rule goes the same way as the batch.
func (k Keeper) closeOrderPay(ctx context.Context, key collections.Pair[types.AddrKey, uint64], member types.WorkerBatchTaskState, batch types.WorkerBatchState, workerNet uint64, audited bool, height uint64) error {
	if member.Final {
		if member.PayStatus != payOpen {
			return nil // settled already
		}
		// A receipt that waited and that nobody confirmed (detachOpenOrder).
		if workerNet != 0 {
			return errorsmod.Wrap(types.ErrInvariantBroken, "an order outside its batch earned something")
		}
		if err := k.moveOrderPay(ctx, key, &member, &batch, payRefunded, 0); err != nil {
			return err
		}
		return k.WriteWorkerBatch(ctx, key, batch)
	}
	if member.PayStatus != payOpen {
		return errorsmod.Wrap(types.ErrInvariantBroken, "an order that is not open is settled")
	}
	leaveBatchOpenCount(&batch, audited)
	member.Final, member.WorkerNet = true, shared.NewAmount(workerNet)
	to := payBatchDue
	switch {
	case workerNet == 0:
		to = payRefunded
	case batch.Status == batchSettled:
		to = payLateDue
	case workerBatchForfeited(batch.Status):
		to = payForfeited
		if err := k.v1ForfeitToSecurityFund(ctx, workerNet); err != nil {
			return err
		}
	}
	if err := k.moveOrderPay(ctx, key, &member, &batch, to, 0); err != nil {
		return err
	}
	if err := k.v1QueueBatchIfPayable(ctx, key, &batch, height); err != nil {
		return err
	}
	return k.writePayableBatch(ctx, key, batch)
}

// detachOpenOrder lets the batch of an order go on without it while its receipt waits
// for the Task Builder. v1RejoinWorkerBatch takes it back in.
func (k Keeper) detachOpenOrder(ctx context.Context, taskKey types.TaskKey, height uint64) error {
	member, batch, key, found, err := k.workerBatchOfTask(ctx, taskKey)
	if err != nil || !found || member.Final {
		return err
	}
	member.Final = true
	if err := k.WorkerBatchTask.Set(ctx, taskKey, member); err != nil {
		return err
	}
	if err := k.Freeze.Detached.Set(ctx, collections.Join3(key.K1(), key.K2(), types.Hash32Key(taskKey))); err != nil {
		return err
	}
	leaveBatchOpenCount(&batch, false)
	if err := k.v1QueueBatchIfPayable(ctx, key, &batch, height); err != nil {
		return err
	}
	return k.writePayableBatch(ctx, key, batch)
}

func leaveBatchOpenCount(batch *types.WorkerBatchState, audited bool) {
	if batch.OpenTaskCount > 0 {
		batch.OpenTaskCount--
	}
	if audited && batch.AuditedCount != ^uint32(0) {
		batch.AuditedCount++
	}
}

// writePayableBatch stores a batch and has its Worker paid if something is ready.
func (k Keeper) writePayableBatch(ctx context.Context, key collections.Pair[types.AddrKey, uint64], batch types.WorkerBatchState) error {
	if err := k.WriteWorkerBatch(ctx, key, batch); err != nil {
		return err
	}
	if !freezeRuleBatch(batch) {
		return nil
	}
	return k.enterPayQueue(ctx, key.K1())
}

// settlementHoldsWorkerNet reports a task under freeze_rule 1. The read is free: under
// the other rule nothing of the settlement changes.
func (k Keeper) settlementHoldsWorkerNet(ctx context.Context, taskKey types.TaskKey) (bool, error) {
	params, err := k.ParamsForTask(withoutGas(ctx), taskKey)
	if errIsNotFound(err) {
		return false, nil
	}
	return err == nil && params.Verification.FreezeOn(), err
}

// settledTo is where the pay of an order goes that a review case took before it was
// settled.
type settledTo struct {
	status     types.OrderPayStatusV1
	reviewPaid bool
	caseID     uint64
}

func (to *settledTo) forfeits() bool { return to != nil && to.status == payForfeited }

// holdOrderPay records the pay of a settled order that is in no batch. The coins are in
// the account of the batches already.
func (k Keeper) holdOrderPay(ctx context.Context, taskKey types.TaskKey, worker string, amount, height uint64, to *settledTo) error {
	key, err := k.v1WorkerKey(worker)
	if err != nil {
		return err
	}
	if has, err := k.Freeze.HeldPay.Has(ctx, taskKey); err != nil || has {
		return errorsmod.Wrap(types.ErrInvariantBroken, "the pay of the order is recorded already")
	}
	clock, err := k.freezeClock(ctx)
	if err != nil {
		return err
	}
	from := payOpenReview
	if to == nil {
		from, to = payOpen, &settledTo{status: payLateDue}
	}
	row := types.HeldOrderPayState{
		TaskId: v1CloneBytes(taskKey), Worker: worker, Amount: shared.NewAmount(amount), Status: to.status, ReviewPaid: to.reviewPaid,
		Created: clock, RecordHeight: height,
	}
	if meta, err := k.V1.AuditMeta.Get(ctx, taskKey); err == nil {
		row.Period, row.RecordHeight = meta.DispatchPeriod, meta.RecordHeight
	} else if !errIsNotFound(err) {
		return err
	}
	if to.forfeits() {
		if err := k.forfeitReviewed(ctx, key, row.Period, amount); err != nil {
			return err
		}
	}
	if err := k.setHeldPay(ctx, key, row); err != nil {
		return err
	}
	if err := emitOrderPay(ctx, taskKey, worker, row.Period, from, row.Status, row.Amount, to.caseID); err != nil {
		return err
	}
	return k.enterPayQueue(ctx, key)
}

// setHeldPay stores the row and its derived rows.
func (k Keeper) setHeldPay(ctx context.Context, worker types.AddrKey, row types.HeldOrderPayState) error {
	taskKey := types.NewTaskKey(row.TaskId)
	key := collections.Join(worker, types.Hash32Key(taskKey))
	if err := setMember(ctx, k.Freeze.HeldPayByWorker, key, !types.OrderPayFinal(row.Status)); err != nil {
		return err
	}
	if err := setMember(ctx, k.Freeze.LateDue, key, row.Status == payLateDue); err != nil {
		return err
	}
	if err := setMember(ctx, k.Freeze.Released, key, row.Status == payReleased); err != nil {
		return err
	}
	if err := setMember(ctx, k.Freeze.PayAge, collections.Join3(worker, row.Created.RunMs, types.Hash32Key(taskKey)), row.Status == payLateDue); err != nil {
		return err
	}
	return k.Freeze.HeldPay.Set(ctx, taskKey, row)
}

// orderMoney is where the money of an order is: in a row of its own (held), or in its
// batch.
type orderMoney struct {
	taskKey    types.TaskKey
	worker     types.AddrKey
	address    string
	period     uint64
	amount     shared.Amount
	status     types.OrderPayStatusV1
	reviewPaid bool
	held       *types.HeldOrderPayState
	member     types.WorkerBatchTaskState
	batch      types.WorkerBatchState
}

func (k Keeper) orderMoneyOf(ctx context.Context, taskKey types.TaskKey) (orderMoney, bool, error) {
	if row, err := k.Freeze.HeldPay.Get(ctx, taskKey); err == nil {
		worker, err := k.v1WorkerKey(row.Worker)
		return orderMoney{
			taskKey: taskKey, worker: worker, address: row.Worker, period: row.Period, amount: row.Amount, status: row.Status, reviewPaid: row.ReviewPaid, held: &row,
		}, err == nil, err
	} else if !errIsNotFound(err) {
		return orderMoney{}, false, err
	}
	member, batch, key, found, err := k.workerBatchOfTask(ctx, taskKey)
	if err != nil || !found || !freezeRuleBatch(batch) {
		return orderMoney{}, false, err
	}
	return orderMoney{
		taskKey: taskKey, worker: key.K1(), address: member.OperatorAddress, period: member.Period, amount: member.WorkerNet,
		status: orderPayStatus(member, batch), reviewPaid: member.ReviewPaid, member: member, batch: batch,
	}, true, nil
}

// moveOrderMoney moves a settled order, and its coins when it is refunded or forfeited.
// The caller has paid an order that becomes PAID.
func (k Keeper) moveOrderMoney(ctx context.Context, money orderMoney, to types.OrderPayStatusV1, reviewPaid bool, caseID uint64) error {
	switch to {
	case payRefunded:
		if err := k.refundHeldEarnings(ctx, money.taskKey, money.amount); err != nil {
			return err
		}
	case payForfeited:
		amount, err := shared.ParseAmount(money.amount)
		if err != nil {
			return err
		}
		if err := k.forfeitReviewed(ctx, money.worker, money.period, amount); err != nil {
			return err
		}
	}
	if row := money.held; row != nil {
		if !orderPayCanMove(money.status, to) {
			return errorsmod.Wrapf(types.ErrInvariantBroken, "the pay of an order cannot go from %s to %s", money.status, to)
		}
		row.Status, row.ReviewPaid = to, reviewPaid
		if err := k.setHeldPay(ctx, money.worker, *row); err != nil {
			return err
		}
		if err := emitOrderPay(ctx, money.taskKey, money.address, money.period, money.status, to, money.amount, caseID); err != nil {
			return err
		}
	} else {
		key := collections.Join(money.worker, money.period)
		money.member.ReviewPaid = reviewPaid
		if err := k.moveOrderPay(ctx, key, &money.member, &money.batch, to, caseID); err != nil {
			return err
		}
		if err := k.WriteWorkerBatch(ctx, key, money.batch); err != nil {
			return err
		}
	}
	if types.OrderPayFinal(to) {
		return nil
	}
	return k.enterPayQueue(ctx, money.worker)
}

// forfeitReviewed takes the net of an order from the Worker: what the audit pool paid for
// the audits of its period goes back to the pool first, the rest is for the security fund.
func (k Keeper) forfeitReviewed(ctx context.Context, worker types.AddrKey, period, amount uint64) error {
	key := collections.Join(worker, period)
	subsidy, err := k.V1C2.AuditSubsidy.Get(ctx, key)
	if err != nil && !errIsNotFound(err) {
		return err
	}
	if err == nil {
		paid, err := shared.ParseAmount(subsidy.PoolSubsidyPaid)
		if err != nil {
			return err
		}
		reimbursed, err := shared.ParseAmount(subsidy.PoolSubsidyReimbursed)
		if err != nil {
			return err
		}
		if back := min(paid-min(paid, reimbursed), amount); back != 0 {
			if err := k.moveHeldBatchFunds(ctx, types.AuditPoolModuleName, back); err != nil {
				return err
			}
			if err := k.v1PoolCredit(ctx, back); err != nil {
				return err
			}
			subsidy.PoolSubsidyReimbursed = shared.NewAmount(reimbursed + back)
			if err := k.V1C2.AuditSubsidy.Set(ctx, key, subsidy); err != nil {
				return err
			}
			amount -= back
		}
	}
	if amount == 0 {
		return nil
	}
	return k.v1ForfeitToSecurityFund(ctx, amount)
}

// refundEquivocalOrder gives an order whose Worker signed two outputs back to the user,
// when it is settled and not paid. An order that is still open is refunded when it is
// settled (orderIsEquivocal), one that a recheck holds when the recheck lets it go. One
// that is paid, or that a review decided, stays as it is.
func (k Keeper) refundEquivocalOrder(ctx context.Context, taskKey types.TaskKey, height uint64) error {
	money, found, err := k.orderMoneyOf(ctx, taskKey)
	if err != nil || !found || money.reviewPaid {
		return err
	}
	switch money.status {
	case payBatchDue, payLateDue, payReleased:
		return k.moveOrderMoney(ctx, money, payRefunded, false, 0)
	case payOpenReview, payReviewHeld:
		return k.decideReviewed(ctx, taskKey, reviewRefund, reviewByAudit, height)
	}
	return nil
}

// orderIsEquivocal reports an order with accepted evidence that its Worker signed two
// outputs. It never earns the Worker anything under freeze_rule 1.
func (k Keeper) orderIsEquivocal(ctx context.Context, taskKey types.TaskKey, worker string, params types.TaskParamsV1) (bool, error) {
	if !params.Verification.FreezeOn() || worker == "" {
		return false, nil
	}
	_, found, err := k.firstWorkerEvidenceReceipt(ctx, taskKey, worker,
		types.WorkerEvidenceKindV1_WORKER_EVIDENCE_KIND_V1_OUTPUT_CHUNK_EQUIVOCATION, params.Evidence.MaxOutputMmrLeaves)
	return found, err
}

// ---- held by a recheck ----------------------------------------------------------------

// holdOrderForRecheck is v1RecheckHoldEarnings under freeze_rule 1. It also takes an
// order whose batch is paid and that is not.
func (k Keeper) holdOrderForRecheck(ctx context.Context, key collections.Pair[types.AddrKey, uint64], member types.WorkerBatchTaskState, batch types.WorkerBatchState) (bool, uint64, error) {
	if from := orderPayStatus(member, batch); member.ReviewPaid || from != payBatchDue && from != payLateDue {
		return false, 0, nil
	}
	net, err := shared.ParseAmount(member.WorkerNet)
	if err != nil {
		return false, 0, err
	}
	if err := k.moveOrderPay(ctx, key, &member, &batch, payRecheckHeld, 0); err != nil {
		return false, 0, err
	}
	return true, net, k.WriteWorkerBatch(ctx, key, batch)
}

// letGoOfRecheckedOrder ends the hold of a recheck: the order goes back to its batch,
// or waits for a payment of its own, or is refunded. Nothing is paid here. When a review
// case took the order meanwhile, the case has the money.
func (k Keeper) letGoOfRecheckedOrder(ctx context.Context, taskKey types.TaskKey, order types.RecheckOrderState, refund bool) error {
	money, found, err := k.orderMoneyOf(ctx, taskKey)
	if err != nil {
		return err
	}
	if !found || money.held != nil || money.amount != order.HeldAmount || (money.status != payRecheckHeld && money.status != payReviewHeld) {
		return errorsmod.Wrap(types.ErrInvariantBroken, "a recheck holds an order that its batch does not")
	}
	if !refund {
		params, err := k.ParamsForTask(ctx, taskKey)
		if err != nil {
			return err
		}
		if refund, err = k.orderIsEquivocal(ctx, taskKey, order.Worker, params); err != nil {
			return err
		}
	}
	if money.status == payReviewHeld {
		status, err := k.concludeRecheckedReview(ctx, taskKey, refund)
		if err != nil {
			return err
		}
		return k.v1RecheckEndOrder(ctx, taskKey, order, status)
	}
	to, status := payBatchDue, rcOrderReleased
	switch {
	case refund:
		to, status = payRefunded, rcOrderRefunded
	case money.batch.Status == batchSettled:
		to = payLateDue
	}
	if err := k.moveOrderMoney(ctx, money, to, false, 0); err != nil {
		return err
	}
	return k.v1RecheckEndOrder(ctx, taskKey, order, status)
}

// ---- refunds that cannot be paid out ----------------------------------------------------

// refundHeldEarnings gives the earnings of a settled order to its user. The decision is
// final: what cannot be paid out now is owed to the user and tried again.
func (k Keeper) refundHeldEarnings(ctx context.Context, taskKey types.TaskKey, amount shared.Amount) error {
	value, err := shared.ParseAmount(amount)
	if err != nil {
		return err
	}
	cause := blockstep.Run(ctx, func(ctx context.Context) error { return k.v1RefundUser(ctx, taskKey, value) })
	if cause == nil {
		return nil
	}
	core, err := k.TaskCore.Get(ctx, taskKey)
	if err != nil {
		return err
	}
	stream, err := k.ReadStream(ctx, types.NewTaskKey(core.SessionId))
	if err != nil {
		return err
	}
	height, err := currentBlockHeight(ctx)
	if err != nil {
		return err
	}
	owed := types.RefundOwedState{
		TaskId: v1CloneBytes(taskKey), SessionId: v1CloneBytes(core.SessionId), Amount: amount, DecidedHeight: height,
		RefundTarget: types.SessionRefundTargetV1{
			Kind:        types.SessionRefundKindV1_SESSION_REFUND_KIND_V1_ACCOUNT,
			Destination: &types.SessionRefundTargetV1_AccountAddress{AccountAddress: stream.OwnerUserAddress},
		},
	}
	if target := stream.GetRefundTarget(); target != nil {
		owed.RefundTarget = *target
	}
	return k.deferRefundOwed(ctx, owed, height, cause)
}

func (k Keeper) deferRefundOwed(ctx context.Context, owed types.RefundOwedState, height uint64, cause error) error {
	if owed.Failures < ^uint32(0) {
		owed.Failures++
	}
	next, overflow := checkedHeightAdd(height, types.V1QuarantineBackoff(owed.Failures))
	if overflow {
		return errorsmod.Wrap(types.ErrInvariantBroken, "refund retry height overflows")
	}
	owed.NextAttemptHeight = next
	sdk.UnwrapSDKContext(ctx).Logger().Error("a refund cannot be paid out; it is owed to the user",
		"task_id", hex.EncodeToString(owed.TaskId), "amount", owed.Amount.AtomicUnits, "failures", owed.Failures, "error", cause.Error())
	if err := k.setRefundOwed(ctx, owed); err != nil {
		return err
	}
	return emitTypedEvent(ctx, &types.EventRefundOwed{TaskId: owed.TaskId, SessionId: owed.SessionId, Amount: owed.Amount, Failures: owed.Failures})
}

func (k Keeper) setRefundOwed(ctx context.Context, owed types.RefundOwedState) error {
	taskKey := types.NewTaskKey(owed.TaskId)
	if err := k.Freeze.RefundOwedDue.Set(ctx, types.NewDeadlineIndexKey(owed.NextAttemptHeight, taskKey)); err != nil {
		return err
	}
	return k.Freeze.RefundOwed.Set(ctx, taskKey, owed)
}

// payRefundsOwed tries the refunds again whose turn it is. A refund that fails holds up
// nobody and is never turned into anything else.
func (k Keeper) payRefundsOwed(ctx context.Context, height uint64) error {
	return sweepDueRows(ctx, k, k.Freeze.RefundOwedDue, dueBy(pairHeight[types.Hash32Key], height), height, refundsOwedPerBlock,
		func(ctx context.Context, due types.DeadlineIndexKey) error {
			taskKey := types.NewTaskKey(due.K2())
			owed, err := k.Freeze.RefundOwed.Get(ctx, taskKey)
			if err != nil {
				return err
			}
			if err := k.Freeze.RefundOwedDue.Remove(ctx, due); err != nil {
				return err
			}
			amount, err := shared.ParseAmount(owed.Amount)
			if err != nil {
				return err
			}
			if cause := blockstep.Run(ctx, func(ctx context.Context) error {
				return k.v1RefundSession(ctx, types.NewTaskKey(owed.SessionId), &owed.RefundTarget, amount)
			}); cause != nil {
				return k.deferRefundOwed(ctx, owed, height, cause)
			}
			if err := k.Freeze.RefundOwed.Remove(ctx, taskKey); err != nil {
				return err
			}
			return emitTypedEvent(ctx, &types.EventRefundOwed{
				TaskId: owed.TaskId, SessionId: owed.SessionId, Amount: owed.Amount, Failures: owed.Failures, Paid: true,
			})
		}, nil)
}

// workerOrderPayID is the 32-byte identifier of the payment of one order in Hub's
// credit records. The id of the task itself stands for its other payees.
func workerOrderPayID(chainID string, taskKey types.TaskKey) []byte {
	h := sha256.New()
	h.Write([]byte(workerOrderPayDomainV1))
	h.Write([]byte(chainID))
	h.Write(taskKey)
	return h.Sum(nil)
}

// ---- cleanup ----------------------------------------------------------------------------

// orderMoneyEnded reports an order whose money is at its end. The member row of an order
// that a review case took before it was settled stays as it is: the case tells, and the
// row of its pay.
func (k Keeper) orderMoneyEnded(ctx context.Context, money orderMoney) (bool, error) {
	if money.status != payOpenReview {
		return types.OrderPayFinal(money.status), nil
	}
	meta, err := k.V1.AuditMeta.Get(ctx, money.taskKey)
	if err != nil {
		return false, err
	}
	order, err := k.Freeze.ReviewOrder.Get(ctx, collections.Join(meta.ReviewCaseId, types.Hash32Key(money.taskKey)))
	if errIsNotFound(err) {
		return true, nil // removed with the pay of the order
	}
	return err == nil && order.Executed, err
}

// freezeKeepsTask reports an order whose rows are still needed: its pay is not at its
// end, its review case is not closed, or a freeze waits for what comes of it.
func (k Keeper) freezeKeepsTask(ctx context.Context, taskKey types.TaskKey) (bool, error) {
	if on, err := k.settlementHoldsWorkerNet(ctx, taskKey); err != nil || !on {
		return false, err
	}
	money, found, err := k.orderMoneyOf(ctx, taskKey)
	if err != nil {
		return false, err
	}
	if found {
		if ended, err := k.orderMoneyEnded(ctx, money); err != nil || !ended {
			return true, err
		}
	}
	meta, err := k.V1.AuditMeta.Get(ctx, taskKey)
	if errIsNotFound(err) || (err == nil && meta.Worker == "") {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if meta.ReviewCaseId != 0 {
		review, err := k.Freeze.Review.Get(ctx, meta.ReviewCaseId)
		if err == nil && review.Status != reviewClosed {
			return true, nil
		}
		if err != nil && !errIsNotFound(err) {
			return false, err
		}
	}
	worker, err := k.v1WorkerKey(meta.Worker)
	if err != nil {
		return false, err
	}
	freeze, frozen, err := k.workerFreeze(ctx, worker)
	if err != nil || !frozen {
		return false, err
	}
	for _, cause := range allFreezeCauses(freeze) {
		if bytes.Equal(cause.TaskId, taskKey) {
			return true, nil
		}
	}
	return false, nil
}

// cleanupHeldPay removes the pay row of an order with the rest of its evidence, and its
// row in a closed review case. The case goes with its last order.
func (k Keeper) cleanupHeldPay(ctx context.Context, taskKey types.TaskKey) (bool, error) {
	row, err := k.Freeze.HeldPay.Get(withoutGas(ctx), taskKey)
	if err == nil && types.OrderPayFinal(row.Status) {
		return true, k.Freeze.HeldPay.Remove(ctx, taskKey)
	}
	if err != nil && !errIsNotFound(err) {
		return false, err
	}
	meta, err := k.V1.AuditMeta.Get(withoutGas(ctx), taskKey)
	if errIsNotFound(err) || (err == nil && meta.ReviewCaseId == 0) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return k.forgetReviewOrder(ctx, meta.ReviewCaseId, taskKey)
}
