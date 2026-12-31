package keeper

import (
	"bytes"
	"context"
	"encoding/hex"

	"cosmossdk.io/collections"
	errorsmod "cosmossdk.io/errors"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/internal/blockstep"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// The end of a freeze at freeze_max_seconds. Every order that was dispatched and had its
// receipt by then is sorted once, by what is known then:
//
//	passed, or decided by a review     paid (released)
//	not drawn, Verifiers out of time   a review case
//	audit running, billing unchecked   a review case
//	material never registered          a review case that has decided: refunded
//
// The sweep takes a bounded number of orders per block. Whatever would change an order
// that it has not reached has the order sorted first (sortIfDue). The freeze ends when
// all orders are sorted.
//
// A freeze that follows an earlier one does not hold old batches from the start again:
// those that were held for freeze_max_seconds in all are sorted ahead, by a second sweep
// (the carried_ fields), and the freeze goes on.

const (
	sweepBatches    = types.SettlementSweepStageV1_SETTLEMENT_SWEEP_STAGE_V1_BATCHES
	sweepHeldPay    = types.SettlementSweepStageV1_SETTLEMENT_SWEEP_STAGE_V1_HELD_PAY
	sweepCaseOrders = types.SettlementSweepStageV1_SETTLEMENT_SWEEP_STAGE_V1_CASE_ORDERS
	sweepDone       = types.SettlementSweepStageV1_SETTLEMENT_SWEEP_STAGE_V1_DONE

	sortRetriesPerBlock = 64
)

// freezeSweep is one of the two sweeps of a freeze, or that of a penalty (forfeitSweep); the value is part of SortFailed.
type freezeSweep uint32

const (
	mainSweep    freezeSweep = 1
	carriedSweep freezeSweep = 2
)

func noOrders() *types.OrderTotalV1 { return &types.OrderTotalV1{Amount: shared.NewAmount(0)} }

func addOrder(total *types.OrderTotalV1, amount shared.Amount, add bool) error {
	sum := &total.Amount
	value, err := shared.ParseAmount(amount)
	if err != nil {
		return err
	}
	if err := adjustAmount(&sum, value, add); err != nil {
		return err
	}
	if !add && total.Orders == 0 {
		return errorsmod.Wrap(types.ErrInvariantBroken, "a total counts fewer orders than it has")
	}
	total.Amount = *sum
	if add {
		total.Orders++
	} else {
		total.Orders--
	}
	return nil
}

// sweepOf returns the cursor and the height of a sweep, or false when it does not run.
func sweepOf(freeze *types.WorkerFreezeState, sweep freezeSweep) (*types.SettlementSweepCursorV1, uint64, bool) {
	if sweep == carriedSweep {
		return freeze.CarriedCursor, freeze.CarriedExpiredHeight, freeze.CarriedCursor != nil
	}
	return &freeze.Cursor, freeze.ExpiredHeight, freeze.Phase == freezeExpiring
}

// expireFreeze ends the escalation of a freeze that reached its limit, and has its orders
// sorted. The hit of the escalation can confirm a cheat: that goes first.
func (k Keeper) expireFreeze(ctx context.Context, worker types.AddrKey, freeze types.WorkerFreezeState, height uint64) error {
	escalation, active, err := k.v1Escalation(ctx, worker)
	if err != nil {
		return err
	}
	if active && !escalation.Suspended {
		// The causes stay: the freeze does not end as one that was cleared.
		for i := range freeze.Causes {
			if freeze.Causes[i].EscalationId == escalation.EscalationId {
				freeze.Causes[i].EscalationId = 0
			}
		}
		if err := k.Freeze.Row.Set(ctx, worker, freeze); err != nil {
			return err
		}
		params, err := k.v1C2Params(ctx)
		if err != nil {
			return err
		}
		if err := k.v1ClearEscalation(ctx, worker); err != nil {
			return err
		}
		if err := emitTypedEvent(ctx, &types.EventMinerEscalationClosed{
			Worker: escalation.Worker, EscalationId: escalation.EscalationId, ResolvedOrders: escalation.ResolvedOrders,
		}); err != nil {
			return err
		}
		if err := k.v1RecordSporadicHit(ctx, params, escalation.Worker, escalationHit(escalation), height); err != nil {
			return err
		}
		if penalty, err := k.hasPendingPenalty(ctx, worker); err != nil {
			return err
		} else if penalty {
			return k.setFreezeWake(ctx, worker, 0)
		}
		if freeze, err = k.Freeze.Row.Get(ctx, worker); err != nil {
			return err
		}
	}
	freeze.Phase, freeze.ExpiredHeight, freeze.Cursor = freezeExpiring, height, types.SettlementSweepCursorV1{Stage: sweepBatches}
	freeze.SortedPaid, freeze.SortedRefunded, freeze.SortedReviewed = noOrders(), noOrders(), noOrders()
	if err := k.Freeze.Row.Set(ctx, worker, freeze); err != nil {
		return err
	}
	if err := k.setFreezeWake(ctx, worker, 0); err != nil {
		return err
	}
	return k.noteSweepWork(ctx, worker)
}

// ---- money that an earlier freeze held already --------------------------------------------

// heldBefore is how long money created at a reading of the clock was held before the
// present freeze.
func heldBefore(carry types.WorkerFreezeCarryState, created types.FreezeClockReadingV1) uint64 {
	return min(carry.FrozenMs, carry.Ended.RunMs-min(carry.Ended.RunMs, created.RunMs))
}

// longestHeld is how long the oldest money of a Worker that this freeze has not sorted
// was held in all. It is found only after an earlier freeze.
func (k Keeper) longestHeld(ctx context.Context, worker types.AddrKey, freeze types.WorkerFreezeState, lasted uint64) (uint64, bool, error) {
	carry, err := k.Freeze.Carry.Get(ctx, worker)
	if errIsNotFound(err) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	var oldest *types.FreezeClockReadingV1
	batch, _, found, err := k.nextBatchToSort(ctx, worker, freeze, carriedSweep, 0)
	if err != nil {
		return 0, false, err
	}
	if found {
		oldest = batch.Created
	}
	if single, found, err := k.oldestSinglePay(ctx, worker); err != nil {
		return 0, false, err
	} else if found && (oldest == nil || single < oldest.RunMs) {
		oldest = &types.FreezeClockReadingV1{RunMs: single}
	}
	if oldest == nil {
		return 0, false, nil
	}
	return lasted + heldBefore(carry, *oldest), true, nil
}

// oldestSinglePay is the reading of the clock at which the oldest unpaid order of a Worker
// that is paid on its own was settled.
func (k Keeper) oldestSinglePay(ctx context.Context, worker types.AddrKey) (uint64, bool, error) {
	iter, err := k.Freeze.PayAge.Iterate(ctx, collections.NewPrefixedTripleRange[types.AddrKey, uint64, types.Hash32Key](worker))
	if err != nil {
		return 0, false, err
	}
	defer iter.Close()
	if !iter.Valid() {
		return 0, false, nil
	}
	key, err := iter.Key()
	return key.K2(), err == nil, err
}

// sweepTakes tells which money a sweep of a Worker is about: the main one takes all, the
// carried one what was held for freeze_max_seconds.
func (k Keeper) sweepTakes(ctx context.Context, worker types.AddrKey, freeze types.WorkerFreezeState, sweep freezeSweep) (func(types.FreezeClockReadingV1) bool, error) {
	if sweep == mainSweep {
		return func(types.FreezeClockReadingV1) bool { return true }, nil
	}
	carry, err := k.Freeze.Carry.Get(ctx, worker)
	if errIsNotFound(err) {
		return func(types.FreezeClockReadingV1) bool { return false }, nil
	}
	if err != nil {
		return nil, err
	}
	clock, err := k.freezeClock(ctx)
	if err != nil {
		return nil, err
	}
	lasted := freezeClockSpan(freeze.Started, clock, freeze.Terms.OutageCreditMaxSeconds)
	return func(created types.FreezeClockReadingV1) bool {
		return lasted+heldBefore(carry, created) >= freeze.Terms.MaxSeconds*freezeMillisecondsPerSecond
	}, nil
}

// nextBatchToSort returns the first batch of a Worker, from a period on, that a sweep has
// to go through. The carried sweep passes over the ones this freeze has sorted, and over
// those with nothing left but what a review holds.
func (k Keeper) nextBatchToSort(ctx context.Context, worker types.AddrKey, freeze types.WorkerFreezeState, sweep freezeSweep, from uint64) (types.WorkerBatchState, uint64, bool, error) {
	iter, err := k.Freeze.FundsBatch.Iterate(ctx, collections.NewPrefixedPairRange[types.AddrKey, uint64](worker).StartInclusive(from))
	if err != nil {
		return types.WorkerBatchState{}, 0, false, err
	}
	defer iter.Close()
	for ; iter.Valid(); iter.Next() {
		key, err := iter.Key()
		if err != nil {
			return types.WorkerBatchState{}, 0, false, err
		}
		batch, err := k.WorkerBatch.Get(ctx, key)
		if err != nil {
			return types.WorkerBatchState{}, 0, false, err
		}
		if batch.Created == nil {
			continue
		}
		if sweep == carriedSweep {
			if batch.SortedFreezeId == freeze.FreezeId {
				continue
			}
			if left, err := k.batchCanBeSorted(ctx, key, batch); err != nil {
				return types.WorkerBatchState{}, 0, false, err
			} else if !left {
				continue
			}
		}
		return batch, key.K2(), true, nil
	}
	return types.WorkerBatchState{}, 0, false, nil
}

func (k Keeper) batchCanBeSorted(ctx context.Context, key collections.Pair[types.AddrKey, uint64], batch types.WorkerBatchState) (bool, error) {
	if !workerBatchEnded(batch.Status) || batch.OpenTaskCount != 0 || batch.RecheckHeldCount != 0 {
		return true, nil
	}
	if late, err := v1OptionalAmount(batch.LateDueAmount); err != nil || late != 0 {
		return true, err
	}
	return k.batchHasDetached(ctx, key)
}

// ---- one order ----------------------------------------------------------------------------

// sortIfDue sorts an order before something changes it that a sweep goes by. It reads
// free of charge: under freeze_rule 0 nothing of the transaction changes.
func (k Keeper) sortIfDue(ctx context.Context, taskKey types.TaskKey) error {
	_, err := k.sortIfDueNow(ctx, taskKey)
	return err
}

// sortIfDueNow is sortIfDue and tells whether the audit record can have changed.
func (k Keeper) sortIfDueNow(ctx context.Context, taskKey types.TaskKey) (bool, error) {
	ctx = withoutGas(ctx)
	if on, err := k.settlementHoldsWorkerNet(ctx, taskKey); err != nil || !on {
		return false, err
	}
	meta, err := k.V1.AuditMeta.Get(ctx, taskKey)
	if errIsNotFound(err) || (err == nil && (meta.Worker == "" || meta.ReviewCaseId != 0)) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	worker, err := k.v1WorkerKey(meta.Worker)
	if err != nil {
		return false, err
	}
	freeze, frozen, err := k.workerFreeze(ctx, worker)
	if err != nil || !frozen {
		return false, err
	}
	for _, sweep := range []freezeSweep{carriedSweep, mainSweep} {
		_, through, runs := sweepOf(&freeze, sweep)
		if !runs {
			continue
		}
		if !sweepCovers(through, meta) {
			continue
		}
		// A pending penalty stops the sweep, not this: what is changed now cannot be sorted
		// by what was known at the limit once the penalty is withdrawn.
		takes, err := k.sweepTakes(ctx, worker, freeze, sweep)
		if err != nil {
			return false, err
		}
		created, found, err := k.orderPayCreated(ctx, taskKey)
		if err != nil || !found {
			return false, err
		}
		if takes(created) {
			return true, k.sortOrder(ctx, worker, taskKey, sweep)
		}
	}
	return false, nil
}

// sweepCovers reports an order that was dispatched and had its receipt when a sweep began.
func sweepCovers(through uint64, meta types.TaskAuditMetaState) bool {
	return meta.RecordHeight <= through && meta.ReceiptHeight != 0 && meta.ReceiptHeight <= through
}

// orderPayCreated is the reading of the clock from which the money of an order counts as
// held: that of its batch, or of the row of its own.
func (k Keeper) orderPayCreated(ctx context.Context, taskKey types.TaskKey) (types.FreezeClockReadingV1, bool, error) {
	money, found, err := k.orderMoneyOf(ctx, taskKey)
	if err != nil || !found {
		return types.FreezeClockReadingV1{}, false, err
	}
	if money.held != nil {
		return money.held.Created, true, nil
	}
	return *money.batch.Created, true, nil
}

// sortOrder decides about one order. The status of its money tells whether it was sorted
// already, so an order can come here more than once. An order that a penalty covers is
// forfeited when it is settled.
func (k Keeper) sortOrder(ctx context.Context, worker types.AddrKey, taskKey types.TaskKey, sweep freezeSweep) error {
	if sweep == forfeitSweep {
		return k.forfeitOrder(ctx, worker, taskKey)
	}
	freeze, err := k.Freeze.Row.Get(ctx, worker)
	if err != nil {
		return err
	}
	_, through, runs := sweepOf(&freeze, sweep)
	if !runs {
		return errorsmod.Wrap(types.ErrInvariantBroken, "an order is sorted without a sweep")
	}
	money, found, err := k.orderMoneyOf(ctx, taskKey)
	if err != nil || !found {
		return err
	}
	switch money.status {
	case payBatchDue, payLateDue, payRecheckHeld, payOpen:
	default:
		return nil
	}
	meta, err := k.V1.AuditMeta.Get(ctx, taskKey)
	if errIsNotFound(err) && (money.status == payBatchDue || money.status == payLateDue) {
		// Settled long before the rule was switched on, and its evidence is gone: there is
		// nothing to review. Under freeze_rule 1 the evidence stays until the order is paid.
		if err := k.moveOrderMoney(ctx, money, payReleased, money.reviewPaid, 0); err != nil {
			return err
		}
		return k.countSorted(ctx, worker, sweep, payReleased, money.amount)
	}
	if err != nil {
		return err
	}
	if !sweepCovers(through, meta) {
		return nil
	}
	if _, covered, err := k.forfeitedRange(ctx, worker, meta.RecordHeight); err != nil || covered {
		return err
	}
	to := payReviewHeld
	order := types.SettlementReviewOrderState{TaskId: v1CloneBytes(taskKey), Settled: true, Amount: money.amount}
	switch {
	case money.status == payOpen:
		if meta.ForceClosedHeight != 0 {
			return nil // closed: only its refund is still to be paid out
		}
		return k.sortOpenOrder(ctx, worker, money, meta, sweep, through)
	case money.status == payRecheckHeld:
		order.Reason = reviewAuditOpen
		// Evidence of two signed outputs that came during the recheck has waited for its end.
		params, err := k.ParamsForTask(ctx, taskKey)
		if err != nil {
			return err
		}
		if refund, err := k.orderIsEquivocal(ctx, taskKey, meta.Worker, params); err != nil {
			return err
		} else if refund {
			height, err := currentBlockHeight(ctx)
			if err != nil {
				return err
			}
			order.Decision, order.Source, order.DecidedHeight, to = reviewRefund, reviewByAudit, height, payRefunded
		}
	case money.reviewPaid || meta.Conclusion == types.AuditConclusionV1_AUDIT_CONCLUSION_V1_PASS ||
		meta.Conclusion == types.AuditConclusionV1_AUDIT_CONCLUSION_V1_UNVERIFIED_TIMEOUT:
		// An order that nobody could verify counts as passed.
		if err := k.moveOrderMoney(ctx, money, payReleased, money.reviewPaid, 0); err != nil {
			return err
		}
		return k.countSorted(ctx, worker, sweep, payReleased, money.amount)
	case meta.Conclusion == types.AuditConclusionV1_AUDIT_CONCLUSION_V1_UNSELECTED_PASS:
		order.Reason = reviewNotAudited
	default:
		order.Reason = reviewVerifierTimeout
	}
	caseID, err := k.sortIntoReview(ctx, worker, order, sweep)
	if err != nil {
		return err
	}
	if err := k.moveOrderMoney(ctx, money, payReviewHeld, false, caseID); err != nil {
		return err
	}
	meta.ReviewCaseId = caseID
	if err := k.V1.AuditMeta.Set(ctx, taskKey, meta); err != nil {
		return err
	}
	return k.countSorted(ctx, worker, sweep, to, money.amount)
}

// sortOpenOrder takes an order that is not settled out of its batch and into a review
// case. Its session keeps the reservation.
func (k Keeper) sortOpenOrder(ctx context.Context, worker types.AddrKey, money orderMoney, meta types.TaskAuditMetaState, sweep freezeSweep, through uint64) error {
	height, err := currentBlockHeight(ctx)
	if err != nil {
		return err
	}
	budget, err := k.TaskBudget.Get(ctx, money.taskKey)
	if err != nil {
		return err
	}
	params, err := k.ParamsForTask(ctx, money.taskKey)
	if err != nil {
		return err
	}
	order := types.SettlementReviewOrderState{
		TaskId: v1CloneBytes(money.taskKey), Amount: budget.ReservedAmount, Reason: reviewAuditOpen, BillingUnproven: !meta.HasBuilderAttestation,
	}
	refund, err := k.orderIsEquivocal(ctx, money.taskKey, meta.Worker, params)
	if err != nil {
		return err
	}
	if !refund {
		if refund, err = k.materialIsOverdue(ctx, money.taskKey, meta, params, through); err != nil {
			return err
		}
	}
	if refund {
		order.Decision, order.Source, order.DecidedHeight = reviewRefund, reviewByAudit, height
	}
	concluded := meta.SettlementHeldForBilling
	if concluded {
		// Audited; only the billing check is missing. The case has a limit of its own.
		order.Reason = reviewVerifierTimeout
		if err := k.V1.BillingHoldDue.Remove(ctx, types.NewDeadlineIndexKey(meta.HoldExpireHeight, money.taskKey)); err != nil {
			return err
		}
		if err := k.v1LeaveTaskQueue(ctx, money.taskKey, &meta, types.V1QueueKindV1_V1_QUEUE_KIND_V1_BILLING_HOLD); err != nil {
			return err
		}
		meta.SettlementHeldForBilling, meta.ConclusionHeight = false, height
	}
	caseID, err := k.sortIntoReview(ctx, worker, order, sweep)
	if err != nil {
		return err
	}
	meta.ReviewCaseId = caseID
	if err := k.unwatchOrder(ctx, &meta); err != nil {
		return err
	}
	if err := k.V1.AuditMeta.Set(ctx, money.taskKey, meta); err != nil {
		return err
	}
	if err := k.detachForReview(ctx, worker, money, caseID, height); err != nil {
		return err
	}
	to := payReviewHeld
	if refund {
		to = payRefunded
	}
	if err := k.countSorted(ctx, worker, sweep, to, order.Amount); err != nil {
		return err
	}
	if !concluded {
		return nil
	}
	// The hold has kept the hooks waiting. What they do is no part of the sorting.
	if cause := blockstep.Run(ctx, func(ctx context.Context) error { return k.v1Hooks().OnAuditConcluded(ctx, meta) }); cause != nil {
		sdk.UnwrapSDKContext(ctx).Logger().Error("the conclusion of an order that was held for its billing check could not be handed on",
			"task_id", hex.EncodeToString(money.taskKey), "error", cause.Error())
	}
	return nil
}

// materialIsOverdue reports an audited order whose last window to register its material is
// was over at a height, that of the limit. The step that concludes it can have been too
// busy. A window that was open then ends as it always does.
func (k Keeper) materialIsOverdue(ctx context.Context, taskKey types.TaskKey, meta types.TaskAuditMetaState, params types.TaskParamsV1, height uint64) (bool, error) {
	if !meta.Sampled || meta.Conclusion != types.AuditConclusionV1_AUDIT_CONCLUSION_V1_UNSPECIFIED {
		return false, nil
	}
	lock, err := k.V1C2.MaterialLock.Get(ctx, taskKey)
	if errIsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	late := lock.Phase == types.V1MaterialPhaseV1_V1_MATERIAL_PHASE_V1_AWAITING_LATE
	upload := lock.Phase == types.V1MaterialPhaseV1_V1_MATERIAL_PHASE_V1_AWAITING_UPLOAD || lock.Phase == types.V1MaterialPhaseV1_V1_MATERIAL_PHASE_V1_AWAITING_REUPLOAD
	if !late && !(upload && lock.LateRecoveryUsed) || lock.DueHeight > height {
		return false, nil
	}
	clock, _, err := k.v1Clock(ctx)
	if err != nil {
		return false, err
	}
	return v1WorkerSideExtension(&meta, clock, params.Verification.OutageExtensionMaxBlocks) == 0, nil
}

// detachForReview lets the batch of an open order go on without it.
func (k Keeper) detachForReview(ctx context.Context, worker types.AddrKey, money orderMoney, caseID, height uint64) error {
	key, member, batch := collections.Join(worker, money.period), money.member, money.batch
	// One that has waited for its Task Builder left the count then (detachOpenOrder).
	counted := !member.Final
	member.Final = true
	if err := k.moveOrderPay(ctx, key, &member, &batch, payOpenReview, caseID); err != nil {
		return err
	}
	if counted {
		leaveBatchOpenCount(&batch, false)
		if err := k.v1QueueBatchIfPayable(ctx, key, &batch, height); err != nil {
			return err
		}
	}
	return k.writePayableBatch(ctx, key, batch)
}

// sortIntoReview enters an order in the case of its sweep, which begins with it.
func (k Keeper) sortIntoReview(ctx context.Context, worker types.AddrKey, order types.SettlementReviewOrderState, sweep freezeSweep) (uint64, error) {
	freeze, err := k.Freeze.Row.Get(ctx, worker)
	if err != nil {
		return 0, err
	}
	caseID := &freeze.ReviewCaseId
	if sweep == carriedSweep {
		caseID = &freeze.CarriedReviewCaseId
	}
	if *caseID == 0 {
		if *caseID, err = k.newReview(ctx, worker, freeze); err != nil {
			return 0, err
		}
		if err := k.Freeze.Row.Set(ctx, worker, freeze); err != nil {
			return 0, err
		}
	}
	return *caseID, k.addToReview(ctx, worker, *caseID, order)
}

func (k Keeper) countSorted(ctx context.Context, worker types.AddrKey, sweep freezeSweep, to types.OrderPayStatusV1, amount shared.Amount) error {
	freeze, err := k.Freeze.Row.Get(ctx, worker)
	if err != nil {
		return err
	}
	paid, refunded, reviewed := freeze.SortedPaid, freeze.SortedRefunded, freeze.SortedReviewed
	if sweep == carriedSweep {
		paid, refunded, reviewed = freeze.CarriedSortedPaid, freeze.CarriedSortedRefunded, freeze.CarriedSortedReviewed
	}
	total := reviewed
	switch to {
	case payReleased:
		total = paid
	case payRefunded:
		total = refunded
	}
	if err := addOrder(total, amount, true); err != nil {
		return err
	}
	return k.Freeze.Row.Set(ctx, worker, freeze)
}

// ---- the sweeps ---------------------------------------------------------------------------

// noteSweepWork lists a Worker while the sweeps have something to do for it now.
func (k Keeper) noteSweepWork(ctx context.Context, worker types.AddrKey) error {
	work, err := k.hasReviewWork(ctx, worker)
	if err != nil {
		return err
	}
	if !work {
		if work, err = k.hasForfeitWork(ctx, worker); err != nil {
			return err
		}
	}
	if !work {
		_, work, err = k.nextSweep(ctx, worker)
	}
	if err != nil {
		return err
	}
	return setMember(ctx, k.Freeze.SweepWork, worker, work)
}

// nextSweep is the sweep of a Worker that can go on, or be finished. A pending penalty
// stops both.
func (k Keeper) nextSweep(ctx context.Context, worker types.AddrKey) (freezeSweep, bool, error) {
	freeze, frozen, err := k.workerFreeze(ctx, worker)
	if err != nil || !frozen {
		return 0, false, err
	}
	for _, sweep := range []freezeSweep{mainSweep, carriedSweep} {
		cursor, _, runs := sweepOf(&freeze, sweep)
		if !runs {
			continue
		}
		if cursor.Stage == sweepDone {
			if sweep == mainSweep && freeze.CarriedCursor != nil {
				continue
			}
			if failed, err := k.sortFailures(ctx, worker, sweep); err != nil {
				return 0, false, err
			} else if failed {
				continue
			}
		}
		penalty, err := k.hasPendingPenalty(ctx, worker)
		return sweep, !penalty, err
	}
	return 0, false, nil
}

func (k Keeper) sortFailures(ctx context.Context, worker types.AddrKey, sweep freezeSweep) (bool, error) {
	return v1AnyRow(ctx, k.Freeze.SortFailed, collections.NewSuperPrefixedTripleRange[types.AddrKey, uint32, types.Hash32Key](worker, uint32(sweep)))
}

// sweepFrozenOrders sorts orders and carries out what reviews decided, limit orders in one
// block. The Workers take turns, each with a quarter of the limit at most.
func (k Keeper) sweepFrozenOrders(ctx context.Context, height uint64, limit int) error {
	if limit == 0 {
		return nil
	}
	last, err := k.Freeze.LastSwept.Get(ctx)
	if err != nil && !errIsNotFound(err) {
		return err
	}
	workers, err := k.workersToSweep(ctx, last, limit)
	if err != nil {
		return err
	}
	share := max(limit/4, 1)
	for _, worker := range workers {
		if limit <= 0 {
			break
		}
		limit -= k.sweepWorker(ctx, worker, height, min(share, limit))
		if err := k.Freeze.LastSwept.Set(ctx, worker); err != nil {
			return err
		}
	}
	return nil
}

// workersToSweep lists Workers with work, in the order of the addresses after the last
// one, and around.
func (k Keeper) workersToSweep(ctx context.Context, last types.AddrKey, limit int) ([]types.AddrKey, error) {
	var out []types.AddrKey
	ranges := []*collections.Range[types.AddrKey]{new(collections.Range[types.AddrKey])}
	if len(last) != 0 {
		ranges = []*collections.Range[types.AddrKey]{
			new(collections.Range[types.AddrKey]).StartExclusive(last), new(collections.Range[types.AddrKey]).EndInclusive(last),
		}
	}
	for _, part := range ranges {
		iter, err := k.Freeze.SweepWork.Iterate(ctx, part)
		if err != nil {
			return nil, err
		}
		for ; iter.Valid() && len(out) < limit; iter.Next() {
			key, err := iter.Key()
			if err != nil {
				_ = iter.Close()
				return nil, err
			}
			out = append(out, bytes.Clone(key))
		}
		if err := iter.Close(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// sweepWorker does up to limit units of work for one Worker and returns how many it did,
// at least one.
func (k Keeper) sweepWorker(ctx context.Context, worker types.AddrKey, height uint64, limit int) int {
	used := 0
	for used < limit {
		did := 0
		if cause := blockstep.Run(ctx, func(ctx context.Context) (err error) {
			if did, err = k.sweepReviews(ctx, worker, height, limit-used); err != nil || did != 0 {
				return err
			}
			if did, err = k.forfeitStep(ctx, worker, height, limit-used); err != nil || did != 0 {
				return err
			}
			sweep, runs, err := k.nextSweep(ctx, worker)
			if err != nil || !runs {
				return err
			}
			did, err = k.sweepStep(ctx, worker, sweep, height, limit-used)
			return err
		}); cause != nil {
			sdk.UnwrapSDKContext(ctx).Logger().Error("the orders of a frozen Worker could not be handled", "error", cause.Error())
			return max(used, 1)
		}
		if did == 0 {
			break
		}
		used += did
	}
	if err := k.noteSweepWork(ctx, worker); err != nil {
		sdk.UnwrapSDKContext(ctx).Logger().Error("the work left for a frozen Worker cannot be told", "error", err.Error())
	}
	return max(used, 1)
}

// sweepStep sorts the next orders of a sweep, or finishes it. An order that fails is
// tried again later and holds up none of the others.
func (k Keeper) sweepStep(ctx context.Context, worker types.AddrKey, sweep freezeSweep, height uint64, limit int) (int, error) {
	freeze, err := k.Freeze.Row.Get(ctx, worker)
	if err != nil {
		return 0, err
	}
	at, _, _ := sweepOf(&freeze, sweep)
	cursor, read := *at, 0
	takes, err := k.sweepTakes(ctx, worker, freeze, sweep)
	if err != nil {
		return 0, err
	}
	var tasks []types.TaskKey
	switch cursor.Stage {
	case sweepBatches:
		batch, period, found, err := k.nextBatchToSort(ctx, worker, freeze, sweep, cursor.Period)
		if err != nil {
			return 0, err
		}
		// The periods are in the order of time: after the first batch that is too young
		// all are.
		if !found || !takes(*batch.Created) {
			cursor = types.SettlementSweepCursorV1{Stage: sweepHeldPay}
			break
		}
		if tasks, cursor, err = k.batchPage(ctx, worker, cursor, period, limit); err != nil {
			return 0, err
		}
		read = len(tasks)
		k.sortOrders(ctx, worker, tasks, sweep)
		if cursor.Period != period {
			key := collections.Join(worker, period)
			if batch, err = k.WorkerBatch.Get(ctx, key); err != nil {
				return 0, err
			}
			batch.SortedFreezeId = freeze.FreezeId
			if err := k.WriteWorkerBatch(ctx, key, batch); err != nil {
				return 0, err
			}
		}
	case sweepHeldPay:
		rows, err := k.heldPayAfter(ctx, worker, cursor.TaskId, limit)
		if err != nil {
			return 0, err
		}
		read = len(rows)
		for _, row := range rows {
			if takes(row.Created) {
				tasks = append(tasks, types.NewTaskKey(row.TaskId))
			}
		}
		if len(rows) == limit {
			cursor.TaskId = rows[len(rows)-1].TaskId
		} else {
			cursor = types.SettlementSweepCursorV1{Stage: sweepDone}
		}
		k.sortOrders(ctx, worker, tasks, sweep)
	case sweepDone:
		return 1, k.finishSorting(ctx, worker, sweep, height)
	default:
		return 0, errorsmod.Wrap(types.ErrInvariantBroken, "the sweep of a freeze is in no stage")
	}
	// The orders have changed the row.
	if freeze, err = k.Freeze.Row.Get(ctx, worker); err != nil {
		return 0, err
	}
	at, _, _ = sweepOf(&freeze, sweep)
	*at = cursor
	return max(read, 1), k.Freeze.Row.Set(ctx, worker, freeze)
}

func (k Keeper) sortOrders(ctx context.Context, worker types.AddrKey, tasks []types.TaskKey, sweep freezeSweep) {
	for _, taskKey := range tasks {
		cause := blockstep.Run(ctx, func(ctx context.Context) error { return k.sortOrder(ctx, worker, taskKey, sweep) })
		if cause == nil {
			continue
		}
		sdk.UnwrapSDKContext(ctx).Logger().Error("an order of a frozen or penalized Worker could not be handled and is tried again",
			"task_id", hex.EncodeToString(taskKey), "error", cause.Error())
		if err := k.Freeze.SortFailed.Set(ctx, collections.Join3(worker, uint32(sweep), types.Hash32Key(taskKey))); err != nil {
			panic(err) // the store
		}
	}
}

// batchPage lists the next orders of a batch and moves the cursor behind them.
func (k Keeper) batchPage(ctx context.Context, worker types.AddrKey, cursor types.SettlementSweepCursorV1, period uint64, limit int) ([]types.TaskKey, types.SettlementSweepCursorV1, error) {
	if period != cursor.Period {
		cursor.Period, cursor.TaskId = period, nil
	}
	tasks, err := k.batchTasksAfter(ctx, worker, period, cursor.TaskId, limit)
	if err != nil {
		return nil, cursor, err
	}
	if len(tasks) == limit {
		cursor.TaskId = v1CloneBytes(tasks[len(tasks)-1])
	} else {
		cursor.Period, cursor.TaskId = period+1, nil
	}
	return tasks, cursor, nil
}

func (k Keeper) batchTasksAfter(ctx context.Context, worker types.AddrKey, period uint64, after []byte, limit int) ([]types.TaskKey, error) {
	iter, err := k.WorkerBatchTaskIndex.Iterate(ctx, collections.NewSuperPrefixedTripleRange[types.AddrKey, uint64, types.TaskKey](worker, period))
	if len(after) != 0 && err == nil {
		_ = iter.Close()
		iter, err = k.WorkerBatchTaskIndex.Iterate(ctx, new(collections.Range[collections.Triple[types.AddrKey, uint64, types.TaskKey]]).
			StartExclusive(collections.Join3(worker, period, types.NewTaskKey(after))))
	}
	if err != nil {
		return nil, err
	}
	defer iter.Close()
	var out []types.TaskKey
	for ; iter.Valid() && len(out) < limit; iter.Next() {
		key, err := iter.Key()
		if err != nil {
			return nil, err
		}
		if !bytes.Equal(key.K1(), worker) || key.K2() != period {
			break
		}
		out = append(out, bytes.Clone(key.K3()))
	}
	return out, nil
}

func (k Keeper) heldPayAfter(ctx context.Context, worker types.AddrKey, after []byte, limit int) ([]types.HeldOrderPayState, error) {
	part := collections.NewPrefixedPairRange[types.AddrKey, types.Hash32Key](worker)
	if len(after) != 0 {
		part = part.StartExclusive(types.Hash32Key(after))
	}
	iter, err := k.Freeze.HeldPayByWorker.Iterate(ctx, part)
	if err != nil {
		return nil, err
	}
	defer iter.Close()
	var out []types.HeldOrderPayState
	for ; iter.Valid() && len(out) < limit; iter.Next() {
		key, err := iter.Key()
		if err != nil {
			return nil, err
		}
		row, err := k.Freeze.HeldPay.Get(ctx, types.NewTaskKey(key.K2()))
		if err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, nil
}

// retrySorting tries the orders again that could not be sorted.
func (k Keeper) retrySorting(ctx context.Context, height uint64, limit int) error {
	return sweepDueRows(ctx, k, k.Freeze.SortFailed, func(collections.Triple[types.AddrKey, uint32, types.Hash32Key]) bool { return true }, height, limit,
		func(ctx context.Context, row collections.Triple[types.AddrKey, uint32, types.Hash32Key]) error {
			worker := bytes.Clone(row.K1())
			if penalty, err := k.hasPendingPenalty(ctx, worker); err != nil {
				return err
			} else if penalty && freezeSweep(row.K2()) != forfeitSweep {
				return errorsmod.Wrap(types.ErrInvariantBroken, "a pending penalty goes before the sorting of an order")
			}
			if err := k.sortOrder(ctx, worker, types.NewTaskKey(row.K3()), freezeSweep(row.K2())); err != nil {
				return err
			}
			if err := k.Freeze.SortFailed.Remove(ctx, row); err != nil {
				return err
			}
			return k.noteSweepWork(ctx, worker)
		}, nil)
}

// finishSorting ends a sweep whose orders are all sorted: the review case of it opens,
// and with the main sweep the freeze ends.
func (k Keeper) finishSorting(ctx context.Context, worker types.AddrKey, sweep freezeSweep, height uint64) error {
	freeze, err := k.Freeze.Row.Get(ctx, worker)
	if err != nil {
		return err
	}
	event := types.EventFreezeExpired{Worker: freeze.Worker, FreezeId: freeze.FreezeId, Height: height}
	if sweep == carriedSweep {
		event.CarriedOnly, event.ReviewCaseId = true, freeze.CarriedReviewCaseId
		event.Paid, event.Refunded, event.Reviewed = *freeze.CarriedSortedPaid, *freeze.CarriedSortedRefunded, *freeze.CarriedSortedReviewed
		freeze.CarriedCursor, freeze.CarriedReviewCaseId, freeze.CarriedExpiredHeight = nil, 0, 0
		freeze.CarriedSortedPaid, freeze.CarriedSortedRefunded, freeze.CarriedSortedReviewed = nil, nil, nil
		if err := k.Freeze.Row.Set(ctx, worker, freeze); err != nil {
			return err
		}
		if err := emitTypedEvent(ctx, &event); err != nil {
			return err
		}
		if err := k.openReview(ctx, worker, event.ReviewCaseId, height); err != nil {
			return err
		}
		return k.reviewFreeze(ctx, worker, freeze, height)
	}
	event.ReviewCaseId, event.Paid, event.Refunded, event.Reviewed = freeze.ReviewCaseId, *freeze.SortedPaid, *freeze.SortedRefunded, *freeze.SortedReviewed
	next := types.WorkerFreezeState{
		Worker: freeze.Worker, Causes: freeze.NextCauses, CausesOverflowed: freeze.NextCausesOverflowed, HadClearedCause: freeze.NextHadClearedCause,
	}
	freeze.NextCauses = nil
	if _, err := k.dropFreezeCauses(ctx, &freeze, func(types.FreezeCauseV1) bool { return true }, freezeCauseClose{end: freezeExpired}, height); err != nil {
		return err
	}
	clock, err := k.freezeClock(ctx)
	if err != nil {
		return err
	}
	if err := k.removeFreeze(ctx, worker, freeze, clock, freezeClockSpan(freeze.Started, clock, freeze.Terms.OutageCreditMaxSeconds)); err != nil {
		return err
	}
	if err := emitTypedEvent(ctx, &event); err != nil {
		return err
	}
	if err := k.openReview(ctx, worker, event.ReviewCaseId, height); err != nil {
		return err
	}
	if len(next.Causes) != 0 || next.CausesOverflowed || next.HadClearedCause {
		return k.beginFreeze(ctx, worker, next, height)
	}
	return k.enterPayQueue(ctx, worker)
}
