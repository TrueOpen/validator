package keeper

import (
	"bytes"
	"context"
	"slices"

	"cosmossdk.io/collections"
	errorsmod "cosmossdk.io/errors"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// The pay freeze of a Worker (freeze_rule 1). While one cause of it is open nothing is
// paid to the Worker, whatever batch it is in (worker_pay.go). It takes two rows at
// most to freeze and to let go: the batches are never visited.
//
//	first cause ─► frozen ─(every cause closed; freeze_min_seconds if one was looked into)─► paid on
//
// A freeze that reaches freeze_max_seconds with a cause open sorts its orders and ends
// (freeze_expiry.go), unless a penalty is pending: that goes first.

const (
	freezeHardReject   = types.FreezeCauseKindV1_FREEZE_CAUSE_KIND_V1_HARD_REJECT
	freezeEquivocation = types.FreezeCauseKindV1_FREEZE_CAUSE_KIND_V1_OUTPUT_EQUIVOCATION
	freezeDispatch     = types.FreezeCauseKindV1_FREEZE_CAUSE_KIND_V1_DISPATCH_CONTRADICTION
	freezeMaterial     = types.FreezeCauseKindV1_FREEZE_CAUSE_KIND_V1_MATERIAL
	freezePenalty      = types.FreezeCauseKindV1_FREEZE_CAUSE_KIND_V1_PENDING_PENALTY

	freezeCleared          = types.FreezeCauseEndV1_FREEZE_CAUSE_END_V1_CLEARED
	freezeWithdrawn        = types.FreezeCauseEndV1_FREEZE_CAUSE_END_V1_WITHDRAWN
	freezeBecameHardReject = types.FreezeCauseEndV1_FREEZE_CAUSE_END_V1_BECAME_HARD_REJECT
	freezeExpired          = types.FreezeCauseEndV1_FREEZE_CAUSE_END_V1_EXPIRED

	freezeHolding  = types.FreezePhaseV1_FREEZE_PHASE_V1_HELD
	freezeExpiring = types.FreezePhaseV1_FREEZE_PHASE_V1_EXPIRING
)

func nextNumber(ctx context.Context, item collections.Item[uint64]) (uint64, error) {
	number, err := item.Get(ctx)
	if errIsNotFound(err) {
		number, err = 1, nil
	}
	if err != nil {
		return 0, err
	}
	return number, item.Set(ctx, number+1)
}

func (k Keeper) workerFreeze(ctx context.Context, worker types.AddrKey) (types.WorkerFreezeState, bool, error) {
	freeze, err := k.Freeze.Row.Get(ctx, worker)
	if errIsNotFound(err) {
		return freeze, false, nil
	}
	return freeze, err == nil, err
}

// allFreezeCauses are the open causes of a freeze and those that wait for the next one.
func allFreezeCauses(freeze types.WorkerFreezeState) []types.FreezeCauseV1 {
	return slices.Concat(freeze.Causes, freeze.NextCauses)
}

// addFreezeCause holds the pay of a Worker for one more reason. A source counts once
// per kind. While a freeze sorts its orders, a new cause waits for the next freeze.
func (k Keeper) addFreezeCause(ctx context.Context, address string, cause types.FreezeCauseV1, height uint64) error {
	worker, err := k.v1WorkerKey(address)
	if err != nil {
		return err
	}
	cause.StartedHeight = height
	freeze, frozen, err := k.workerFreeze(ctx, worker)
	if err != nil {
		return err
	}
	if !frozen {
		return k.startFreeze(ctx, worker, address, cause, height)
	}
	for _, open := range allFreezeCauses(freeze) {
		if open.Kind == cause.Kind && open.EffectId == cause.EffectId && bytes.Equal(open.TaskId, cause.TaskId) {
			return nil
		}
	}
	causes, marked := &freeze.Causes, &freeze.CausesOverflowed
	if freeze.Phase == freezeExpiring {
		causes, marked = &freeze.NextCauses, &freeze.NextCausesOverflowed
	}
	overflowed := len(*causes) >= types.FreezeCausesMax
	if overflowed {
		*marked = true
	} else {
		*causes = append(*causes, cause)
	}
	if cause.Kind == freezePenalty {
		// It holds what the freeze released as well.
		if err := k.leavePayQueue(ctx, worker); err != nil {
			return err
		}
	}
	if err := emitTypedEvent(ctx, &types.EventFreezeCauseAdded{
		Worker: address, FreezeId: freeze.FreezeId, Height: height, Cause: cause, Overflowed: overflowed,
	}); err != nil {
		return err
	}
	return k.reviewFreeze(ctx, worker, freeze, height)
}

func (k Keeper) startFreeze(ctx context.Context, worker types.AddrKey, address string, cause types.FreezeCauseV1, height uint64) error {
	return k.beginFreeze(ctx, worker, types.WorkerFreezeState{Worker: address, Causes: []types.FreezeCauseV1{cause}}, height)
}

// beginFreeze starts a freeze with the causes in the row. An order that an earlier
// freeze released is paid all the same.
func (k Keeper) beginFreeze(ctx context.Context, worker types.AddrKey, freeze types.WorkerFreezeState, height uint64) error {
	params, err := k.Params.Get(ctx)
	if err != nil {
		return err
	}
	id, err := nextNumber(ctx, k.Freeze.NextID)
	if err != nil {
		return err
	}
	clock, err := k.freezeClock(ctx)
	if err != nil {
		return err
	}
	if err := k.leavePayQueue(ctx, worker); err != nil {
		return err
	}
	freeze.FreezeId, freeze.Started, freeze.StartedHeight = id, clock, height
	freeze.Terms, freeze.Phase = params.Verification.FreezeTerms(), freezeHolding
	started := types.EventWorkerFrozen{Worker: freeze.Worker, FreezeId: id, Height: height}
	for i, cause := range freeze.Causes {
		if i == 0 {
			started.Cause = cause
			err = emitTypedEvent(ctx, &started)
		} else {
			err = emitTypedEvent(ctx, &types.EventFreezeCauseAdded{Worker: freeze.Worker, FreezeId: id, Height: height, Cause: cause})
		}
		if err != nil {
			return err
		}
	}
	if len(freeze.Causes) == 0 {
		if err := emitTypedEvent(ctx, &started); err != nil {
			return err
		}
	}
	if err := k.reviewFreeze(ctx, worker, freeze, height); err != nil {
		return err
	}
	return k.enterPayQueue(ctx, worker)
}

// freezeCauseClose says who closes a cause and why, for the event.
type freezeCauseClose struct {
	end               types.FreezeCauseEndV1
	authority, reason string
}

// closeFreezeCauses closes the causes of a Worker that match and lets the Worker go
// when nothing holds it any more. It returns how many it closed.
func (k Keeper) closeFreezeCauses(ctx context.Context, worker types.AddrKey, match func(types.FreezeCauseV1) bool, how freezeCauseClose, height uint64) (int, error) {
	freeze, frozen, err := k.workerFreeze(ctx, worker)
	if err != nil || !frozen {
		return 0, err
	}
	closed, err := k.dropFreezeCauses(ctx, &freeze, match, how, height)
	if err != nil || closed == 0 {
		return 0, err
	}
	return closed, k.reviewFreeze(ctx, worker, freeze, height)
}

// penaltyWithdrawn closes the cause of a penalty that is gone. The freeze is looked at
// even if the penalty was not on its list: it can have waited for nothing else.
func (k Keeper) penaltyWithdrawn(ctx context.Context, worker types.AddrKey, effectID, height uint64) error {
	freeze, frozen, err := k.workerFreeze(ctx, worker)
	if err != nil {
		return err
	}
	if frozen {
		if _, err := k.dropFreezeCauses(ctx, &freeze, func(cause types.FreezeCauseV1) bool {
			return cause.Kind == freezePenalty && cause.EffectId == effectID
		}, freezeCauseClose{end: freezeWithdrawn}, height); err != nil {
			return err
		}
		if err := k.reviewFreeze(ctx, worker, freeze, height); err != nil {
			return err
		}
	}
	return k.enterPayQueue(ctx, worker)
}

func (k Keeper) dropFreezeCauses(ctx context.Context, freeze *types.WorkerFreezeState, match func(types.FreezeCauseV1) bool, how freezeCauseClose, height uint64) (int, error) {
	closed := 0
	for _, list := range []struct {
		causes  *[]types.FreezeCauseV1
		cleared *bool
	}{{&freeze.Causes, &freeze.HadClearedCause}, {&freeze.NextCauses, &freeze.NextHadClearedCause}} {
		kept := (*list.causes)[:0:0]
		for _, cause := range *list.causes {
			if !match(cause) {
				kept = append(kept, cause)
				continue
			}
			closed++
			*list.cleared = *list.cleared || how.end == freezeCleared
			if err := emitTypedEvent(ctx, &types.EventFreezeCauseClosed{
				Worker: freeze.Worker, FreezeId: freeze.FreezeId, Height: height, Cause: cause, End: how.end, Authority: how.authority, Reason: how.reason,
			}); err != nil {
				return 0, err
			}
		}
		*list.causes = kept
	}
	return closed, nil
}

// reviewFreeze does what the time a freeze has lasted asks for and stores it, or ends
// it. The next look is entered in the wake index. A freeze that sorts orders ends when
// that is done (finishSorting), whatever becomes of its causes.
func (k Keeper) reviewFreeze(ctx context.Context, worker types.AddrKey, freeze types.WorkerFreezeState, height uint64) error {
	if freeze.Phase == freezeExpiring {
		if err := k.Freeze.Row.Set(ctx, worker, freeze); err != nil {
			return err
		}
		return k.noteSweepWork(ctx, worker)
	}
	clock, err := k.freezeClock(ctx)
	if err != nil {
		return err
	}
	lasted := freezeClockSpan(freeze.Started, clock, freeze.Terms.OutageCreditMaxSeconds)
	minimum := freeze.Terms.MinSeconds * freezeMillisecondsPerSecond
	if lasted >= minimum {
		if _, err := k.dropFreezeCauses(ctx, &freeze, func(cause types.FreezeCauseV1) bool { return cause.Kind == freezeDispatch },
			freezeCauseClose{end: freezeCleared}, height); err != nil {
			return err
		}
	}
	open, sorting := len(freeze.Causes) != 0 || freeze.CausesOverflowed, freeze.CarriedCursor != nil
	if !open && !sorting && (!freeze.HadClearedCause || lasted >= minimum) {
		return k.endFreeze(ctx, worker, freeze, clock, lasted, height)
	}
	penalty, err := k.hasPendingPenalty(ctx, worker)
	if err != nil {
		return err
	}
	limit := freeze.Terms.MaxSeconds * freezeMillisecondsPerSecond
	if !freeze.DispatchStopped && lasted >= freezeStopDispatchAt(freeze.Terms) {
		if err := k.setDispatchPause(ctx, freeze.Worker, hubtypes.WorkerPauseReasonFreezeEnding, true); err != nil {
			return err
		}
		freeze.DispatchStopped = true
	}
	if open && !penalty && lasted >= limit {
		return k.expireFreeze(ctx, worker, freeze, height)
	}
	points := []uint64{minimum, freezeStopDispatchAt(freeze.Terms), limit}
	if !penalty && !sorting {
		held, found, err := k.longestHeld(ctx, worker, freeze, lasted)
		if err != nil {
			return err
		}
		switch {
		case found && held >= limit:
			freeze.CarriedCursor, freeze.CarriedExpiredHeight = &types.SettlementSweepCursorV1{Stage: sweepBatches}, height
			freeze.CarriedSortedPaid, freeze.CarriedSortedRefunded, freeze.CarriedSortedReviewed = noOrders(), noOrders(), noOrders()
		case found:
			points = append(points, lasted+limit-held)
		}
	}
	if err := k.Freeze.Row.Set(ctx, worker, freeze); err != nil {
		return err
	}
	if err := k.setFreezeWake(ctx, worker, freezeNextWake(points, clock, lasted)); err != nil {
		return err
	}
	return k.noteSweepWork(ctx, worker)
}

func freezeStopDispatchAt(terms types.FreezeTermsV1) uint64 {
	return (terms.MaxSeconds - min(terms.MaxSeconds, terms.StopDispatchLeadSeconds)) * freezeMillisecondsPerSecond
}

// freezeNextWake is the reading of the clock at which a freeze has to be looked at
// again: the first of the points, which count from its start, or zero. An outage moves the
// point further away; the look then finds that it is too early.
func freezeNextWake(points []uint64, clock types.FreezeClockReadingV1, lasted uint64) uint64 {
	next := uint64(0)
	for _, at := range points {
		if at > lasted && (next == 0 || at < next) {
			next = at
		}
	}
	if next == 0 {
		return 0
	}
	return clock.RunMs + next - lasted
}

func (k Keeper) setFreezeWake(ctx context.Context, worker types.AddrKey, at uint64) error {
	current, err := k.Freeze.WakeAt.Get(ctx, worker)
	if err != nil && !errIsNotFound(err) {
		return err
	}
	if err == nil {
		if current == at {
			return nil
		}
		if err := k.Freeze.Wake.Remove(ctx, collections.Join(current, worker)); err != nil {
			return err
		}
	}
	if at == 0 {
		return k.Freeze.WakeAt.Remove(ctx, worker)
	}
	if err := k.Freeze.WakeAt.Set(ctx, worker, at); err != nil {
		return err
	}
	return k.Freeze.Wake.Set(ctx, collections.Join(at, worker))
}

// wakeFreezes looks at the freezes whose next point in time has come.
func (k Keeper) wakeFreezes(ctx context.Context, height uint64, limit int) error {
	clock, err := k.freezeClock(ctx)
	if err != nil {
		return err
	}
	return sweepDueRows(ctx, k, k.Freeze.Wake, dueBy(pairHeight[types.AddrKey], clock.RunMs), height, limit,
		func(ctx context.Context, due collections.Pair[uint64, types.AddrKey]) error {
			worker := append(types.AddrKey(nil), due.K2()...)
			freeze, frozen, err := k.workerFreeze(ctx, worker)
			if err != nil {
				return err
			}
			if !frozen {
				return errorsmod.Wrap(types.ErrInvariantBroken, "the wake index names a Worker without a freeze")
			}
			return k.reviewFreeze(ctx, worker, freeze, height)
		}, nil)
}

// endFreeze lets the pay of a Worker go on. The other reasons that stop its dispatch
// stay as they are.
func (k Keeper) endFreeze(ctx context.Context, worker types.AddrKey, freeze types.WorkerFreezeState, clock types.FreezeClockReadingV1, lasted, height uint64) error {
	if err := k.removeFreeze(ctx, worker, freeze, clock, lasted); err != nil {
		return err
	}
	if err := emitTypedEvent(ctx, &types.EventWorkerUnfrozen{Worker: freeze.Worker, FreezeId: freeze.FreezeId, Height: height, FrozenMs: lasted}); err != nil {
		return err
	}
	return k.enterPayQueue(ctx, worker)
}

func (k Keeper) removeFreeze(ctx context.Context, worker types.AddrKey, freeze types.WorkerFreezeState, clock types.FreezeClockReadingV1, lasted uint64) error {
	if err := k.Freeze.Row.Remove(ctx, worker); err != nil {
		return err
	}
	if err := k.setFreezeWake(ctx, worker, 0); err != nil {
		return err
	}
	if freeze.DispatchStopped {
		if err := k.setDispatchPause(ctx, freeze.Worker, hubtypes.WorkerPauseReasonFreezeEnding, false); err != nil {
			return err
		}
	}
	if err := k.carryFreeze(ctx, worker, freeze.Worker, clock, lasted); err != nil {
		return err
	}
	return k.noteSweepWork(ctx, worker)
}

// carryFreeze remembers how long the unpaid orders of a Worker were held, so that a
// later freeze does not hold them from the start again.
func (k Keeper) carryFreeze(ctx context.Context, worker types.AddrKey, address string, clock types.FreezeClockReadingV1, lasted uint64) error {
	carry, err := k.Freeze.Carry.Get(ctx, worker)
	if err != nil && !errIsNotFound(err) {
		return err
	}
	if err == nil {
		older, err := k.hasUnpaidFrom(ctx, worker, carry.Ended.RunMs)
		if err != nil {
			return err
		}
		if older {
			lasted += carry.FrozenMs
		}
	}
	unpaid, err := k.hasUnpaidFrom(ctx, worker, clock.RunMs)
	if err != nil {
		return err
	}
	if !unpaid {
		return k.Freeze.Carry.Remove(ctx, worker)
	}
	return k.Freeze.Carry.Set(ctx, worker, types.WorkerFreezeCarryState{Worker: address, FrozenMs: lasted, Ended: clock})
}

// hasUnpaidFrom reports whether the Worker has money that a freeze would hold in a batch,
// or in a row of its own, created at runMs or before. What a review holds, or has let go
// of, is none. The periods are in the order of time.
func (k Keeper) hasUnpaidFrom(ctx context.Context, worker types.AddrKey, runMs uint64) (bool, error) {
	batches, err := k.Freeze.FundsBatch.Iterate(ctx, collections.NewPrefixedPairRange[types.AddrKey, uint64](worker))
	if err != nil {
		return false, err
	}
	defer batches.Close()
	for ; batches.Valid(); batches.Next() {
		key, err := batches.Key()
		if err != nil {
			return false, err
		}
		batch, err := k.WorkerBatch.Get(ctx, key)
		if err != nil {
			return false, err
		}
		if batch.Created == nil {
			continue
		}
		if batch.Created.RunMs > runMs {
			break
		}
		held, err := k.batchCanBeSorted(ctx, key, batch)
		if err != nil {
			return false, err
		}
		if held && batch.OpenTaskCount == 0 && !workerBatchEnded(batch.Status) {
			// It goes on, and a sweep can have taken out all that it had.
			if held, err = k.batchHoldsPay(ctx, key, batch); err != nil {
				return false, err
			}
		}
		if held {
			return true, nil
		}
	}
	oldest, found, err := k.oldestSinglePay(ctx, worker)
	return found && oldest <= runMs, err
}

// batchHoldsPay reports whether a batch without an open order has pay that a freeze holds.
func (k Keeper) batchHoldsPay(ctx context.Context, key collections.Pair[types.AddrKey, uint64], batch types.WorkerBatchState) (bool, error) {
	due, err := shared.ParseAmount(batch.WorkerDue)
	if err != nil || due != 0 || batch.RecheckHeldCount != 0 {
		return true, err
	}
	return k.batchHasDetached(ctx, key)
}

// settleCarry forgets the earlier freezes of a Worker once nothing they held is left.
func (k Keeper) settleCarry(ctx context.Context, worker types.AddrKey) error {
	carry, err := k.Freeze.Carry.Get(ctx, worker)
	if errIsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if older, err := k.hasUnpaidFrom(ctx, worker, carry.Ended.RunMs); err != nil || older {
		return err
	}
	return k.Freeze.Carry.Remove(ctx, worker)
}
