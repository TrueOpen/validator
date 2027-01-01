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

// The execution of a penalty under freeze_rule 1.
//
//	due ─► ORDERS: the unpaid orders, block by block ─► BOND: the slash ─► over
//
// One transaction starts it, however many orders the Worker has: the Worker is out from
// then on, and every order dispatched up to the confirmation is covered. A covered order
// never pays the Worker again. What it would have paid goes back to the audit pool for the
// audits it paid in the periods of the offence, oldest first, and then to the security
// fund. An order that is not settled, or whose audit is running, is covered when it ends.
//
// The slash comes last, and pays what the pool is still owed. The penalty is pending until
// then, so nothing leaves the bond. A Worker has one penalty executed at a time.

const (
	forfeitOrders = types.ForfeitPhaseV1_FORFEIT_PHASE_V1_ORDERS
	forfeitBond   = types.ForfeitPhaseV1_FORFEIT_PHASE_V1_BOND

	freezePenaltyExecuted = types.FreezeCauseEndV1_FREEZE_CAUSE_END_V1_PENALTY_EXECUTED

	// forfeitSweep goes with the sweeps of a freeze in SortFailed.
	forfeitSweep freezeSweep = 3
)

// ---- which orders are covered ---------------------------------------------------------------

// forfeitedRange returns what the executed penalties of a Worker say about an order that
// was dispatched at a height, or false when none covers it. An order without a height is
// older than anything that is kept. The read is free.
func (k Keeper) forfeitedRange(ctx context.Context, worker types.AddrKey, recordHeight uint64) (types.WorkerForfeitedRangeV1, bool, error) {
	row, err := k.Freeze.ForfeitedThrough.Get(withoutGas(ctx), worker)
	if errIsNotFound(err) {
		return types.WorkerForfeitedRangeV1{}, false, nil
	}
	if err != nil {
		return types.WorkerForfeitedRangeV1{}, false, err
	}
	for _, covered := range row.Ranges {
		if recordHeight <= covered.ThroughHeight {
			return covered, true, nil
		}
	}
	return types.WorkerForfeitedRangeV1{}, false, nil
}

func (k Keeper) auditedOrderForfeited(ctx context.Context, meta types.TaskAuditMetaState) (bool, error) {
	if meta.Worker == "" {
		return false, nil
	}
	worker, err := k.v1WorkerKey(meta.Worker)
	if err != nil {
		return false, err
	}
	_, covered, err := k.forfeitedRange(ctx, worker, meta.RecordHeight)
	return covered, err
}

func (k Keeper) orderMoneyRecordHeight(ctx context.Context, money orderMoney) (uint64, error) {
	if money.held != nil {
		return money.held.RecordHeight, nil
	}
	return k.auditRecordHeight(ctx, money.taskKey)
}

func (k Keeper) auditRecordHeight(ctx context.Context, taskKey types.TaskKey) (uint64, error) {
	meta, err := k.V1.AuditMeta.Get(ctx, taskKey)
	if errIsNotFound(err) {
		return 0, nil
	}
	return meta.RecordHeight, err
}

// ---- what the audit pool advanced -------------------------------------------------------------

// openAdvances lists the periods of a range for whose audits the pool is still owed.
func (k Keeper) openAdvances(ctx context.Context, worker types.AddrKey, first, last uint64) ([]types.WorkerPeriodAuditSubsidyState, uint64, error) {
	return k.openAdvancesUpTo(ctx, worker, first, last, ^uint64(0))
}

// openAdvancesUpTo stops at the period with which amount is reached.
func (k Keeper) openAdvancesUpTo(ctx context.Context, worker types.AddrKey, first, last, amount uint64) ([]types.WorkerPeriodAuditSubsidyState, uint64, error) {
	var rows []types.WorkerPeriodAuditSubsidyState
	owed := uint64(0)
	if first > last {
		return nil, 0, nil
	}
	err := k.V1C2.AuditSubsidy.Walk(ctx, collections.NewPrefixedPairRange[types.AddrKey, uint64](worker).StartInclusive(first).EndInclusive(last),
		func(_ collections.Pair[types.AddrKey, uint64], row types.WorkerPeriodAuditSubsidyState) (bool, error) {
			open, err := openAdvance(row)
			if err != nil || open == 0 {
				return false, err
			}
			rows, owed = append(rows, row), saturatingAdd(owed, open)
			return owed > amount, nil
		})
	return rows, owed, err
}

func openAdvance(row types.WorkerPeriodAuditSubsidyState) (uint64, error) {
	paid, err := shared.ParseAmount(row.PoolSubsidyPaid)
	if err != nil {
		return 0, err
	}
	repaid, err := shared.ParseAmount(row.PoolSubsidyReimbursed)
	return paid - min(paid, repaid), err
}

// repayAdvances books up to amount as repaid, the oldest period first. It returns what it
// booked and the first period that is not repaid in full. The caller moves the coins.
func (k Keeper) repayAdvances(ctx context.Context, worker types.AddrKey, first, last, amount uint64) (booked, next uint64, err error) {
	rows, _, err := k.openAdvancesUpTo(ctx, worker, first, last, amount)
	if err != nil {
		return 0, 0, err
	}
	for _, row := range rows {
		open, err := openAdvance(row)
		if err != nil {
			return 0, 0, err
		}
		back := min(open, amount-booked)
		if back == 0 {
			return booked, row.Period, nil
		}
		repaid, err := shared.ParseAmount(row.PoolSubsidyReimbursed)
		if err != nil {
			return 0, 0, err
		}
		row.PoolSubsidyReimbursed = shared.NewAmount(repaid + back)
		if err := k.V1C2.AuditSubsidy.Set(ctx, collections.Join(worker, row.Period), row); err != nil {
			return 0, 0, err
		}
		if booked += back; back < open {
			return booked, row.Period, nil
		}
	}
	return booked, last + 1, nil
}

// reopenAdvance has the execution of a penalty look at a period again that it found repaid:
// an audit of it has ended meanwhile.
func (k Keeper) reopenAdvance(ctx context.Context, worker types.AddrKey, period uint64) error {
	row, err := k.Freeze.Forfeit.Get(withoutGas(ctx), worker)
	if errIsNotFound(err) || (err == nil && period >= row.NextSubsidyPeriod) {
		return nil
	}
	if err != nil {
		return err
	}
	covered, found, err := k.forfeitedRange(ctx, worker, row.ThroughHeight)
	if err != nil || !found || period < covered.FirstSubsidyPeriod {
		return err
	}
	row.NextSubsidyPeriod = period
	return k.Freeze.Forfeit.Set(ctx, worker, row)
}

// forfeitNet takes the net of an order from the Worker. The coins are in the account of the
// batches. An order that no penalty covers, and that a review forfeits, repays the audits
// of its own period.
func (k Keeper) forfeitNet(ctx context.Context, worker types.AddrKey, period, recordHeight, amount uint64) error {
	covered, found, err := k.forfeitedRange(ctx, worker, recordHeight)
	if err != nil {
		return err
	}
	if !found {
		covered = types.WorkerForfeitedRangeV1{FirstSubsidyPeriod: period, LastSubsidyPeriod: period}
	}
	row, err := k.Freeze.Forfeit.Get(ctx, worker)
	if err != nil && !errIsNotFound(err) {
		return err
	}
	running := err == nil && found
	if running {
		own, _, err := k.forfeitedRange(ctx, worker, row.ThroughHeight)
		if err != nil {
			return err
		}
		running = covered.ThroughHeight == own.ThroughHeight
	}
	first := covered.FirstSubsidyPeriod
	if running {
		first = row.NextSubsidyPeriod
	}
	back, next, err := k.repayAdvances(ctx, worker, first, covered.LastSubsidyPeriod, amount)
	if err != nil {
		return err
	}
	if back != 0 {
		if err := k.moveHeldBatchFunds(ctx, types.AuditPoolModuleName, back); err != nil {
			return err
		}
		if err := k.v1PoolCredit(ctx, back); err != nil {
			return err
		}
	}
	if back != amount {
		if err := k.v1ForfeitToSecurityFund(ctx, amount-back); err != nil {
			return err
		}
	}
	if !running {
		return nil
	}
	row.NextSubsidyPeriod = next
	for _, sum := range []struct {
		total *shared.Amount
		delta uint64
	}{{&row.ForfeitedAmount, amount}, {&row.RepaidAmount, back}} {
		value, err := shared.ParseAmount(*sum.total)
		if err != nil {
			return err
		}
		*sum.total = shared.NewAmount(saturatingAdd(value, sum.delta))
	}
	return k.Freeze.Forfeit.Set(ctx, worker, row)
}

// ---- the start --------------------------------------------------------------------------------

// penaltyDueAt is the place of a penalty in PendingEffectDue.
func penaltyDueAt(effect types.PendingCheatEffectState) uint64 {
	if effect.NextAttemptHeight != 0 {
		return effect.NextAttemptHeight
	}
	return effect.ExecuteAtHeight
}

// duePenalty is v1DueEffect under freeze_rule 1. It has left the due index.
func (k Keeper) duePenalty(ctx context.Context, effect types.PendingCheatEffectState, params types.TaskParamsV1, height uint64) error {
	worker, err := k.v1WorkerKey(effect.Worker)
	if err != nil {
		return err
	}
	row, err := k.Freeze.Forfeit.Get(ctx, worker)
	switch {
	case err == nil && row.EffectId == effect.EffectId && row.Phase == forfeitBond:
		return k.slashForPenalty(ctx, worker, effect, row, height)
	case err == nil:
		// Its orders are not done, or those of another one: the end of that brings it back
		// (forfeitStep, finishPenalty).
		return nil
	case !errIsNotFound(err):
		return err
	}
	frozen, err := k.v1EffectFrozen(ctx, effect)
	if err != nil {
		return err
	}
	if frozen {
		return k.v1BeginWait(ctx, params.Verification, &effect, height)
	}
	return k.startPenalty(ctx, worker, effect, params, height)
}

func (k Keeper) startPenalty(ctx context.Context, worker types.AddrKey, effect types.PendingCheatEffectState, params types.TaskParamsV1, height uint64) error {
	first, last, err := k.offencePeriods(ctx, worker, effect, params, height)
	if err != nil {
		return err
	}
	// penalty_lock_max_blocks from now on, whatever it has waited for before.
	effect.Executing, effect.NextAttemptHeight, effect.ExecutionFailures = true, 0, 0
	effect.ManualHold, effect.HeldByAddress, effect.Extended, effect.WaitingSinceHeight = false, "", false, height
	if err := k.Penalty.WaitDue.Set(ctx, collections.Join(v1WaitEnd(effect, params.Verification), effect.EffectId)); err != nil {
		return err
	}
	if err := k.V1C2.PendingEffect.Set(ctx, effect.EffectId, effect); err != nil {
		return err
	}
	if first, last, err = k.coverOrders(ctx, worker, effect, first, last); err != nil {
		return err
	}
	if err := k.Freeze.Forfeit.Set(ctx, worker, types.WorkerForfeitState{
		Worker: effect.Worker, EffectId: effect.EffectId, ThroughHeight: effect.ConfirmedHeight, Phase: forfeitOrders,
		Cursor: types.SettlementSweepCursorV1{Stage: sweepBatches}, SlashBps: effect.SlashBps, StartedHeight: height,
		NextSubsidyPeriod: first, LastSubsidyPeriod: last, ForfeitedAmount: shared.NewAmount(0), RepaidAmount: shared.NewAmount(0),
	}); err != nil {
		return err
	}
	if err := emitTypedEvent(ctx, &types.EventWorkerForfeitStarted{
		Worker: effect.Worker, EffectId: effect.EffectId, Height: height, ThroughHeight: effect.ConfirmedHeight, Tombstoned: effect.Tombstone,
	}); err != nil {
		return err
	}
	if err := k.stopPenalized(ctx, worker, effect, height); err != nil {
		return err
	}
	if err := k.stopRechecks(ctx, worker, height); err != nil {
		return err
	}
	if err := k.takeOverReviews(ctx, worker, effect, height); err != nil {
		return err
	}
	if err := k.endFreezeForPenalty(ctx, worker, effect, height); err != nil {
		return err
	}
	return k.noteSweepWork(ctx, worker)
}

// offencePeriods is the range of settlement periods from the first act the penalty is for
// to the present one.
func (k Keeper) offencePeriods(ctx context.Context, worker types.AddrKey, effect types.PendingCheatEffectState, params types.TaskParamsV1, height uint64) (first, last uint64, err error) {
	first = effect.TriggerPeriod
	if len(effect.IncidentIds) != 0 {
		hits, err := k.V1C2.SporadicHits.Get(ctx, worker)
		if err != nil && !errIsNotFound(err) {
			return 0, 0, err
		}
		counted := make(map[uint64]bool, len(effect.IncidentIds))
		for _, id := range effect.IncidentIds {
			counted[id] = true
		}
		for _, hit := range hits.Hits {
			if !counted[hit.IncidentId] {
				continue
			}
			period, err := k.hitPeriod(ctx, hit, params)
			if err != nil {
				return 0, 0, err
			}
			first = min(first, period)
		}
	}
	// A second hard reject convicts together with the one that is looked into.
	if escalation, active, err := k.v1Escalation(ctx, worker); err != nil {
		return 0, 0, err
	} else if active && escalation.StartedHeight <= effect.ConfirmedHeight {
		first = min(first, escalation.TriggerPeriod)
	}
	last, _, err = k.periodOf(ctx, height, params)
	return first, max(first, last), err
}

// coverOrders enters the orders up to the confirmation as forfeited. A penalty that covers
// no more than an earlier one adds its periods to that entry.
func (k Keeper) coverOrders(ctx context.Context, worker types.AddrKey, effect types.PendingCheatEffectState, first, last uint64) (uint64, uint64, error) {
	row, err := k.Freeze.ForfeitedThrough.Get(ctx, worker)
	if err != nil && !errIsNotFound(err) {
		return 0, 0, err
	}
	row.Worker = effect.Worker
	at := 0
	for at < len(row.Ranges) && row.Ranges[at].ThroughHeight < effect.ConfirmedHeight {
		at++
	}
	covered := types.WorkerForfeitedRangeV1{ThroughHeight: effect.ConfirmedHeight, FirstSubsidyPeriod: first, LastSubsidyPeriod: last}
	ranges := append([]types.WorkerForfeitedRangeV1(nil), row.Ranges[:at]...)
	rest := row.Ranges[at:]
	if len(rest) != 0 && rest[0].ThroughHeight == covered.ThroughHeight {
		covered, rest = joinRanges(rest[0], covered), rest[1:]
	}
	ranges = append(append(ranges, covered), rest...)
	for len(ranges) > types.ForfeitedRangesMax {
		ranges = append([]types.WorkerForfeitedRangeV1{joinRanges(ranges[0], ranges[1])}, ranges[2:]...)
	}
	row.Ranges = ranges
	if err := k.Freeze.ForfeitedThrough.Set(ctx, worker, row); err != nil {
		return 0, 0, err
	}
	covered, _, err = k.forfeitedRange(ctx, worker, effect.ConfirmedHeight)
	return covered.FirstSubsidyPeriod, covered.LastSubsidyPeriod, err
}

func joinRanges(a, b types.WorkerForfeitedRangeV1) types.WorkerForfeitedRangeV1 {
	return types.WorkerForfeitedRangeV1{
		ThroughHeight:      max(a.ThroughHeight, b.ThroughHeight),
		FirstSubsidyPeriod: min(a.FirstSubsidyPeriod, b.FirstSubsidyPeriod),
		LastSubsidyPeriod:  max(a.LastSubsidyPeriod, b.LastSubsidyPeriod),
	}
}

// stopPenalized takes the Worker out of service, for good or for a time, and takes the
// reward of the day.
func (k Keeper) stopPenalized(ctx context.Context, worker types.AddrKey, effect types.PendingCheatEffectState, height uint64) error {
	k.forfeitPenaltyDay(ctx, effect)
	if err := k.endEscalation(ctx, worker); err != nil {
		return err
	}
	if !effect.Tombstone {
		if effect.JailBlocks == 0 {
			return nil
		}
		until, overflow := checkedHeightAdd(effect.ConfirmedHeight, effect.JailBlocks)
		if overflow {
			return errorsmod.Wrap(types.ErrInvariantBroken, "V1 stop overflows")
		}
		if until <= height {
			return nil
		}
		return k.v1ExtendJail(ctx, worker, until)
	}
	hub, ok := k.v1C2Hub()
	if !ok {
		return errorsmod.Wrap(types.ErrInvariantBroken, "the Hub keeper does not support V1 penalties")
	}
	if err := hub.SetV1Tombstone(ctx, effect.Worker, height); err != nil {
		return err
	}
	return k.closeInquiries(ctx, worker, height)
}

func (k Keeper) endEscalation(ctx context.Context, worker types.AddrKey) error {
	escalation, active, err := k.v1Escalation(ctx, worker)
	if err != nil || !active {
		return err
	}
	if err := k.v1ClearEscalation(ctx, worker); err != nil {
		return err
	}
	return emitTypedEvent(ctx, &types.EventMinerEscalationClosed{
		Worker: escalation.Worker, EscalationId: escalation.EscalationId, CheatConfirmed: true, ResolvedOrders: escalation.ResolvedOrders,
	})
}

// closeInquiries ends the gray reviews and watches, and the conviction cases, of a Worker
// that is out for good.
func (k Keeper) closeInquiries(ctx context.Context, worker types.AddrKey, height uint64) error {
	prefix := collections.NewPrefixedPairRange[types.AddrKey, types.Hash32Key](worker)
	var reviews []types.MinerGrayReviewState
	if err := k.V1C2.GrayReview.Walk(ctx, prefix, func(_ collections.Pair[types.AddrKey, types.Hash32Key], review types.MinerGrayReviewState) (bool, error) {
		reviews = append(reviews, review)
		return false, nil
	}); err != nil {
		return err
	}
	for _, review := range reviews {
		if err := k.v1RemoveGrayReview(ctx, worker, review); err != nil {
			return err
		}
	}
	var watches []types.MinerGrayWatchState
	if err := k.V1C2.GrayWatch.Walk(ctx, prefix, func(_ collections.Pair[types.AddrKey, types.Hash32Key], watch types.MinerGrayWatchState) (bool, error) {
		watches = append(watches, watch)
		return false, nil
	}); err != nil {
		return err
	}
	for _, watch := range watches {
		if err := k.v1CloseGrayWatch(ctx, worker, watch); err != nil {
			return err
		}
	}
	if err := k.V1C2.GrayWindow.Clear(ctx, prefix); err != nil {
		return err
	}
	return k.dismissConvictions(ctx, worker, height)
}

// stopRechecks has every recheck of the Worker let go of the orders it has not begun to
// audit. An audit that runs goes on: the order can be bad for itself.
func (k Keeper) stopRechecks(ctx context.Context, worker types.AddrKey, height uint64) error {
	var tasks []types.TaskKey
	if err := k.V1RC.WorkerTrigger.Walk(ctx, collections.NewPrefixedPairRange[types.AddrKey, types.Hash32Key](worker),
		func(key collections.Pair[types.AddrKey, types.Hash32Key]) (bool, error) {
			tasks = append(tasks, types.NewTaskKey(v1CloneBytes(key.K2())))
			return false, nil
		}); err != nil {
		return err
	}
	for _, taskKey := range tasks {
		if err := k.stopRecheck(ctx, taskKey, height); err != nil {
			return err
		}
	}
	return nil
}

// takeOverReviews has the penalty decide about the orders of the settlement cases of its
// Worker: what they have not carried out is forfeited, but where the case refunds.
func (k Keeper) takeOverReviews(ctx context.Context, worker types.AddrKey, effect types.PendingCheatEffectState, height uint64) error {
	ids, err := k.openReviewsOf(ctx, worker)
	if err != nil {
		return err
	}
	for _, id := range ids {
		review, err := k.Freeze.Review.Get(ctx, id)
		if err != nil {
			return err
		}
		if review.Kind != settlementReview || review.PenaltyEffectId != 0 {
			continue
		}
		if review.Status == reviewBuilding {
			if err := k.openReview(ctx, worker, id, height); err != nil {
				return err
			}
			if review, err = k.Freeze.Review.Get(ctx, id); err != nil {
				return err
			}
			if review.Status == reviewClosed {
				continue
			}
		}
		review.PenaltyEffectId = effect.EffectId
		// A refund or a forfeiture of all that is left is carried out first (sweepRest).
		if review.RestDecision == reviewUndecided || review.RestDecision == reviewPay {
			if err := startPenaltyDecision(ctx, &review, height); err != nil {
				return err
			}
		}
		if err := k.saveReview(ctx, worker, &review, height); err != nil {
			return err
		}
	}
	return nil
}

// startPenaltyDecision has the penalty that took a case over decide what is left of it.
func startPenaltyDecision(ctx context.Context, review *types.SettlementReviewCaseState, height uint64) error {
	startRestDecision(review, reviewForfeit, reviewByPenalty, height)
	return emitTypedEvent(ctx, &types.EventSettlementReviewDecided{
		CaseId: review.CaseId, Worker: review.Worker, Height: height, Decision: reviewForfeit, Source: reviewByPenalty,
		Orders: undecidedOrders(*review) - review.OpenAudits,
	})
}

// endFreezeForPenalty ends the freeze of the Worker, whatever it was doing: the orders it
// held are covered now. The other penalties that are pending hold the pay from here on.
func (k Keeper) endFreezeForPenalty(ctx context.Context, worker types.AddrKey, effect types.PendingCheatEffectState, height uint64) error {
	freeze, frozen, err := k.workerFreeze(ctx, worker)
	if err != nil {
		return err
	}
	if frozen {
		if _, err := k.dropFreezeCauses(ctx, &freeze, func(types.FreezeCauseV1) bool { return true }, freezeCauseClose{end: freezePenaltyExecuted}, height); err != nil {
			return err
		}
		clock, err := k.freezeClock(ctx)
		if err != nil {
			return err
		}
		if err := k.removeFreeze(ctx, worker, freeze, clock, 0); err != nil {
			return err
		}
	}
	if err := k.Freeze.Carry.Remove(ctx, worker); err != nil {
		return err
	}
	for _, sweep := range []freezeSweep{mainSweep, carriedSweep} {
		if err := k.Freeze.SortFailed.Clear(ctx, collections.NewSuperPrefixedTripleRange[types.AddrKey, uint32, types.Hash32Key](worker, uint32(sweep))); err != nil {
			return err
		}
	}
	others, err := k.pendingPenalties(ctx, worker)
	if err != nil {
		return err
	}
	next := types.WorkerFreezeState{Worker: effect.Worker}
	for _, other := range others {
		if other.EffectId == effect.EffectId {
			continue
		}
		if len(next.Causes) == types.FreezeCausesMax {
			next.CausesOverflowed = true
			break
		}
		next.Causes = append(next.Causes, types.FreezeCauseV1{Kind: freezePenalty, EffectId: other.EffectId, StartedHeight: height})
	}
	if len(next.Causes) == 0 {
		return nil
	}
	return k.beginFreeze(ctx, worker, next, height)
}

func (k Keeper) pendingPenalties(ctx context.Context, worker types.AddrKey) ([]types.PendingCheatEffectState, error) {
	var ids []uint64
	if err := k.V1C2.WorkerPendingIdx.Walk(ctx, collections.NewPrefixedPairRange[types.AddrKey, uint64](worker), func(at collections.Pair[types.AddrKey, uint64]) (bool, error) {
		ids = append(ids, at.K2())
		return false, nil
	}); err != nil {
		return nil, err
	}
	out := make([]types.PendingCheatEffectState, 0, len(ids))
	for _, id := range ids {
		effect, err := k.V1C2.PendingEffect.Get(ctx, id)
		if err != nil {
			return nil, err
		}
		out = append(out, effect)
	}
	return out, nil
}

// ---- the orders -------------------------------------------------------------------------------

// hasForfeitWork reports a penalty of the Worker that can go on now. After the orders it
// waits for those that failed, and for the decisions of the review cases that did.
func (k Keeper) hasForfeitWork(ctx context.Context, worker types.AddrKey) (bool, error) {
	row, err := k.Freeze.Forfeit.Get(ctx, worker)
	if errIsNotFound(err) || (err == nil && row.Phase != forfeitOrders) {
		return false, nil
	}
	if err != nil || row.Cursor.Stage != sweepCaseOrders {
		return err == nil, err
	}
	if failed, err := k.sortFailures(ctx, worker, forfeitSweep); err != nil || failed {
		return false, err
	}
	failed, err := v1AnyRow(ctx, k.Freeze.ReviewFailed, collections.NewPrefixedTripleRange[types.AddrKey, uint64, types.Hash32Key](worker))
	return !failed, err
}

// forfeitStep forfeits the next orders of a Worker, up to limit. The orders of its review
// cases are done by the sweep of these, which goes first (sweepReviews).
func (k Keeper) forfeitStep(ctx context.Context, worker types.AddrKey, height uint64, limit int) (int, error) {
	if work, err := k.hasForfeitWork(ctx, worker); err != nil || !work {
		return 0, err
	}
	row, err := k.Freeze.Forfeit.Get(ctx, worker)
	if err != nil {
		return 0, err
	}
	cursor, read := row.Cursor, 0
	var tasks []types.TaskKey
	switch cursor.Stage {
	case sweepBatches:
		_, period, found, err := k.nextBatchToSort(ctx, worker, types.WorkerFreezeState{}, mainSweep, cursor.Period)
		if err != nil {
			return 0, err
		}
		if !found || period > row.LastSubsidyPeriod {
			cursor = types.SettlementSweepCursorV1{Stage: sweepHeldPay}
			break
		}
		if tasks, cursor, err = k.batchPage(ctx, worker, cursor, period, limit); err != nil {
			return 0, err
		}
		read = len(tasks)
	case sweepHeldPay:
		rows, err := k.heldPayAfter(ctx, worker, cursor.TaskId, limit)
		if err != nil {
			return 0, err
		}
		read = len(rows)
		for _, held := range rows {
			tasks = append(tasks, types.NewTaskKey(held.TaskId))
		}
		if len(rows) == limit {
			cursor.TaskId = rows[len(rows)-1].TaskId
		} else {
			cursor = types.SettlementSweepCursorV1{Stage: sweepCaseOrders}
		}
	case sweepCaseOrders:
		row.Phase, row.Cursor = forfeitBond, types.SettlementSweepCursorV1{}
		if err := k.Freeze.Forfeit.Set(ctx, worker, row); err != nil {
			return 0, err
		}
		return 1, k.retryPenaltyAt(ctx, row.EffectId, height)
	default:
		return 0, errorsmod.Wrap(types.ErrInvariantBroken, "the forfeiture of a Worker is in no stage")
	}
	k.sortOrders(ctx, worker, tasks, forfeitSweep)
	// The orders have changed the row.
	if row, err = k.Freeze.Forfeit.Get(ctx, worker); err != nil {
		return 0, err
	}
	row.Cursor = cursor
	return max(read, 1), k.Freeze.Forfeit.Set(ctx, worker, row)
}

// forfeitOrder forfeits one order, if a penalty covers it. Where its money is tells what is
// left to do, so an order can come here more than once.
func (k Keeper) forfeitOrder(ctx context.Context, worker types.AddrKey, taskKey types.TaskKey) error {
	money, found, err := k.orderMoneyOf(ctx, taskKey)
	if err != nil || !found {
		return err
	}
	switch money.status {
	case payBatchDue, payLateDue, payReleased, payRecheckHeld, payOpen:
	default:
		return nil
	}
	recorded, err := k.orderMoneyRecordHeight(ctx, money)
	if err != nil {
		return err
	}
	if _, covered, err := k.forfeitedRange(ctx, worker, recorded); err != nil || !covered {
		return err
	}
	to := payForfeited
	switch money.status {
	case payRecheckHeld:
		// One that is audited waits for its result (letGoOfRecheckedOrder). The others lose
		// their row when their rechecks let go of them.
		order, err := k.V1RC.Order.Get(ctx, taskKey)
		if err != nil || order.Status != rcOrderHeld {
			return err
		}
		params, err := k.ParamsForTask(ctx, taskKey)
		if err != nil {
			return err
		}
		// Evidence that two outputs were shown waits for the end of the hold.
		if equivocal, err := k.orderIsEquivocal(ctx, taskKey, order.Worker, params); err != nil {
			return err
		} else if equivocal {
			to = payRefunded
		}
	case payOpen:
		meta, err := k.V1.AuditMeta.Get(ctx, taskKey)
		if errIsNotFound(err) || (err == nil && !meta.SettlementHeldForBilling) {
			return nil // it is covered when it is settled
		}
		if err != nil {
			return err
		}
		// Only the Worker says what it costs: the user gets it back.
		height, err := currentBlockHeight(ctx)
		if err != nil {
			return err
		}
		if err := k.v1ReverseSelfRescueGas(ctx, taskKey); err != nil {
			return err
		}
		return k.v1ReleaseBillingHold(ctx, taskKey, &meta, 0, height)
	}
	return k.moveOrderMoney(ctx, money, to, false, 0)
}

// ---- the bond ---------------------------------------------------------------------------------

func (k Keeper) retryPenaltyAt(ctx context.Context, effectID, at uint64) error {
	effect, err := k.V1C2.PendingEffect.Get(ctx, effectID)
	if err != nil {
		return err
	}
	effect.NextAttemptHeight = at
	if err := k.V1C2.PendingEffectDue.Set(ctx, collections.Join(at, effectID)); err != nil {
		return err
	}
	return k.V1C2.PendingEffect.Set(ctx, effectID, effect)
}

// slashForPenalty takes the bond part of a penalty once the orders are done, and ends it.
// The gateway of the trigger order and then the audit pool get what they are owed; the
// rest is for the security fund.
func (k Keeper) slashForPenalty(ctx context.Context, worker types.AddrKey, effect types.PendingCheatEffectState, row types.WorkerForfeitState, height uint64) error {
	hub, ok := k.v1C2Hub()
	if !ok {
		return errorsmod.Wrap(types.ErrInvariantBroken, "the Hub keeper does not support V1 penalties")
	}
	base, err := hub.V1BondSlashBase(ctx, effect.Worker)
	if err != nil {
		return err
	}
	target, err := k.v1SlashOf(ctx, effect.Worker, row.SlashBps)
	if err != nil {
		return err
	}
	result, routed := hubtypes.V1WorkerPenaltyResult{}, uint64(0)
	if target != 0 {
		if result, routed, err = k.slashBond(ctx, hub, worker, effect, row, target, height); err != nil {
			return err
		}
	}
	if err := k.v1OffencePaid(ctx, worker, effect, target); err != nil {
		return err
	}
	jailUntil := uint64(0)
	if !effect.Tombstone && effect.JailBlocks != 0 {
		jailUntil = saturatingAdd(effect.ConfirmedHeight, effect.JailBlocks)
	}
	if err := emitTypedEvent(ctx, &types.EventPendingCheatExecuted{
		EffectId: effect.EffectId, Worker: effect.Worker, SlashBase: shared.NewAmount(base),
		SlashRequested: shared.NewAmount(target), SlashApplied: shared.NewAmount(result.Applied),
		BatchForfeited: row.ForfeitedAmount, BatchClawedBack: shared.NewAmount(0),
		PaidToRoutingAndGas: shared.NewAmount(routed), PaidToAuditPool: shared.NewAmount(result.ToAuditPool),
		PaidToSecurityFund: shared.NewAmount(result.ToSecurityFund), Tombstoned: effect.Tombstone, JailUntilHeight: jailUntil,
	}); err != nil {
		return err
	}
	return k.finishPenalty(ctx, worker, effect, row, result.Applied, false, height)
}

func (k Keeper) slashBond(ctx context.Context, hub V1ConsequenceHubKeeper, worker types.AddrKey, effect types.PendingCheatEffectState, row types.WorkerForfeitState, target, height uint64) (hubtypes.V1WorkerPenaltyResult, uint64, error) {
	none := hubtypes.V1WorkerPenaltyResult{}
	covered, _, err := k.forfeitedRange(ctx, worker, row.ThroughHeight)
	if err != nil {
		return none, 0, err
	}
	_, owed, err := k.openAdvances(ctx, worker, covered.FirstSubsidyPeriod, covered.LastSubsidyPeriod)
	if err != nil {
		return none, 0, err
	}
	routing, err := shared.ParseAmount(effect.UnpaidRoutingFee)
	if err != nil {
		return none, 0, err
	}
	var payouts []hubtypes.V1PenaltyPayout
	routes := routing != 0 && effect.RoutingFeePayee != ""
	if routes {
		payouts = append(payouts, hubtypes.V1PenaltyPayout{Beneficiary: effect.RoutingFeePayee, Amount: routing})
	}
	if owed != 0 {
		payouts = append(payouts, hubtypes.V1PenaltyPayout{ToAuditPool: true, Amount: owed})
	}
	chainID, triggerTask := sdkChainID(ctx), effect.TriggerTaskId
	if len(triggerTask) != types.Hash32Len {
		triggerTask = v1PenaltySourceID(chainID, effect.EffectId, 0)
	}
	result, err := k.v1ApplyPenalty(ctx, hub, hubtypes.V1WorkerPenaltyRequest{
		OperatorAddress: effect.Worker, TaskID: triggerTask, SourceID: v1PenaltySourceID(chainID, effect.EffectId, 2),
		Requested: target, Height: height, Destination: hubtypes.SlashDestination_SLASH_DESTINATION_V1_CHEAT_WATERFALL, Payouts: payouts,
		KeepEarnings: true,
	})
	if err != nil {
		return none, 0, err
	}
	if err := k.v1PoolCredit(ctx, result.ToAuditPool); err != nil {
		return none, 0, err
	}
	if _, _, err := k.repayAdvances(ctx, worker, covered.FirstSubsidyPeriod, covered.LastSubsidyPeriod, result.ToAuditPool); err != nil {
		return none, 0, err
	}
	routed := uint64(0)
	if routes && len(result.PayoutsPaid) != 0 {
		routed = result.PayoutsPaid[0]
	}
	return result, routed, nil
}

// finishPenalty removes an executed penalty. The others of the Worker that were due
// meanwhile get their turn.
func (k Keeper) finishPenalty(ctx context.Context, worker types.AddrKey, effect types.PendingCheatEffectState, row types.WorkerForfeitState, slashed uint64, abandoned bool, height uint64) error {
	if err := k.Freeze.Forfeit.Remove(ctx, worker); err != nil {
		return err
	}
	if err := k.v1RemovePendingEffect(ctx, effect, height); err != nil {
		return err
	}
	if err := k.v1RefreshPendingCheatPause(ctx, effect.Worker, worker, height); err != nil {
		return err
	}
	if err := emitTypedEvent(ctx, &types.EventWorkerForfeitFinished{
		Worker: effect.Worker, EffectId: effect.EffectId, Height: height, ForfeitedAmount: row.ForfeitedAmount, RepaidAmount: row.RepaidAmount,
		SlashedAmount: shared.NewAmount(slashed), SlashAbandoned: abandoned,
	}); err != nil {
		return err
	}
	others, err := k.pendingPenalties(ctx, worker)
	if err != nil {
		return err
	}
	for _, other := range others {
		if err := k.V1C2.PendingEffectDue.Set(ctx, collections.Join(penaltyDueAt(other), other.EffectId)); err != nil {
			return err
		}
	}
	return k.penaltyGone(ctx, worker, effect.EffectId, height)
}

// penaltyGone has what stood still for a penalty go on.
func (k Keeper) penaltyGone(ctx context.Context, worker types.AddrKey, effectID, height uint64) error {
	params, err := k.Params.Get(withoutGas(ctx))
	if err != nil {
		return err
	}
	if err := k.resumeEscalation(ctx, params, worker, height); err != nil {
		return err
	}
	return k.penaltyWithdrawn(ctx, worker, effectID, height)
}

// penaltyFailed has a penalty that could not be started, or whose slash failed, tried again
// after a while. One that has not started waits from its first failure on.
func (k Keeper) penaltyFailed(ctx context.Context, v types.VerificationParamsV1, effect types.PendingCheatEffectState, height uint64) error {
	if effect.ExecutionFailures < ^uint32(0) {
		effect.ExecutionFailures++
	}
	next, overflow := checkedHeightAdd(height, types.V1QuarantineBackoff(effect.ExecutionFailures))
	if overflow {
		return errorsmod.Wrap(types.ErrInvariantBroken, "retry height overflows")
	}
	effect.NextAttemptHeight = next
	if err := k.V1C2.PendingEffectDue.Set(ctx, collections.Join(next, effect.EffectId)); err != nil {
		return err
	}
	if err := k.v1BeginWait(ctx, v, &effect, height); err != nil {
		return err
	}
	return emitTypedEvent(ctx, &types.EventPendingCheatExecutionFailed{EffectId: effect.EffectId, Worker: effect.Worker, Height: height})
}

// ---- the time limits ----------------------------------------------------------------------------

// endPenaltyWait does what follows when a penalty was not executed in time:
//
//	held by an account     withdrawn, counted for the account
//	braked, or failing     withdrawn
//	started                the bond is slashed now or let go of; what was forfeited stays
//	                       forfeited
func (k Keeper) endPenaltyWait(ctx context.Context, effect types.PendingCheatEffectState, height uint64) error {
	worker, err := k.v1WorkerKey(effect.Worker)
	if err != nil {
		return err
	}
	row, err := k.Freeze.Forfeit.Get(ctx, worker)
	if err != nil && !errIsNotFound(err) {
		return err
	}
	running := err == nil
	if running && effect.Executing {
		// Orders that keep failing stay covered, and are tried again without the penalty.
		if row.Phase == forfeitBond || row.Cursor.Stage == sweepCaseOrders {
			cause := blockstep.Run(ctx, func(ctx context.Context) error { return k.slashForPenalty(ctx, worker, effect, row, height) })
			if cause == nil {
				return nil
			}
			sdk.UnwrapSDKContext(ctx).Logger().Error("the bond of a penalized Worker could not be slashed in time and is let go of",
				"effect_id", effect.EffectId, "error", cause.Error())
			return k.finishPenalty(ctx, worker, effect, row, 0, true, height)
		}
	}
	if running && !effect.ManualHold {
		// Its orders are not done, or it waits for another penalty: look again later.
		next, overflow := checkedHeightAdd(height, penaltyRetryBlocks)
		if overflow {
			return errorsmod.Wrap(types.ErrInvariantBroken, "penalty wait overflows")
		}
		return k.Penalty.WaitDue.Set(ctx, collections.Join(next, effect.EffectId))
	}
	return k.v1HoldExpired(ctx, effect, height)
}

// applyPenalty lets go of what keeps a penalty from its execution at the end of the block.
func (k Keeper) applyPenalty(ctx context.Context, effect types.PendingCheatEffectState, height uint64) error {
	stopped, err := k.v1EffectFrozen(ctx, effect)
	if err != nil {
		return err
	}
	if effect.EffectKind == types.PendingCheatEffectKindV1_PENDING_CHEAT_EFFECT_KIND_V1_CHEAT {
		// What becomes of the brake is nothing to it any more.
		if err := k.V1C2.PendingByBrake.Remove(ctx, collections.Join3(types.Hash32Key(effect.ModelId), effect.BrakePeriod, effect.EffectId)); err != nil {
			return err
		}
	}
	effect.ManualHold, effect.HeldByAddress, effect.Extended = false, "", false
	effect.BrakeWithheld, effect.BrakeReleased = false, true
	return k.requeuePenalty(ctx, effect, stopped, height)
}

// requeuePenalty enters a penalty as due again. The time it has waited starts over with the
// next thing that stops it, unless it was not stopped: one that only fails keeps its limit.
func (k Keeper) requeuePenalty(ctx context.Context, effect types.PendingCheatEffectState, stopped bool, height uint64) error {
	if !stopped {
		// The time goes on.
	} else if effect.HoldUsed {
		// It cannot be held twice; the height tells since when it was.
		effect.WaitingSinceHeight = height
	} else {
		effect.WaitingSinceHeight = 0
	}
	if err := k.V1C2.PendingEffectDue.Remove(ctx, collections.Join(penaltyDueAt(effect), effect.EffectId)); err != nil {
		return err
	}
	effect.NextAttemptHeight = 0
	if err := k.V1C2.PendingEffect.Set(ctx, effect.EffectId, effect); err != nil {
		return err
	}
	if effect.WaitingSinceHeight != 0 {
		params, err := k.Params.Get(ctx)
		if err != nil {
			return err
		}
		if err := k.Penalty.WaitDue.Set(ctx, collections.Join(v1WaitEnd(effect, params.Verification), effect.EffectId)); err != nil {
			return err
		}
	}
	return k.V1C2.PendingEffectDue.Set(ctx, collections.Join(effect.ExecuteAtHeight, effect.EffectId))
}
