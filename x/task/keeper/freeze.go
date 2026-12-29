package keeper

import (
	"bytes"
	"context"

	"cosmossdk.io/collections"
	errorsmod "cosmossdk.io/errors"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	"github.com/TrueOpen/node/x/task/types"
)

// The pay freeze of a Worker (freeze_rule 1). While one cause of it is open nothing is
// paid to the Worker, whatever batch it is in (worker_pay.go). It takes two rows at
// most to freeze and to let go: the batches are never visited.
//
//	first cause ─► frozen ─(every cause closed; freeze_min_seconds if one was looked into)─► paid on
//
// A freeze that reaches freeze_max_seconds goes on until its causes are closed: the
// sorting of its orders comes with a later version, and types.validateFreeze keeps the
// rule off every chain until then.

const (
	freezeHardReject   = types.FreezeCauseKindV1_FREEZE_CAUSE_KIND_V1_HARD_REJECT
	freezeEquivocation = types.FreezeCauseKindV1_FREEZE_CAUSE_KIND_V1_OUTPUT_EQUIVOCATION
	freezeDispatch     = types.FreezeCauseKindV1_FREEZE_CAUSE_KIND_V1_DISPATCH_CONTRADICTION
	freezeMaterial     = types.FreezeCauseKindV1_FREEZE_CAUSE_KIND_V1_MATERIAL
	freezePenalty      = types.FreezeCauseKindV1_FREEZE_CAUSE_KIND_V1_PENDING_PENALTY

	freezeCleared          = types.FreezeCauseEndV1_FREEZE_CAUSE_END_V1_CLEARED
	freezeWithdrawn        = types.FreezeCauseEndV1_FREEZE_CAUSE_END_V1_WITHDRAWN
	freezeBecameHardReject = types.FreezeCauseEndV1_FREEZE_CAUSE_END_V1_BECAME_HARD_REJECT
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

// addFreezeCause holds the pay of a Worker for one more reason. A source counts once
// per kind.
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
	for _, open := range freeze.Causes {
		if open.Kind == cause.Kind && open.EffectId == cause.EffectId && bytes.Equal(open.TaskId, cause.TaskId) {
			return nil
		}
	}
	overflowed := len(freeze.Causes) >= types.FreezeCausesMax
	if overflowed {
		freeze.CausesOverflowed = true
	} else {
		freeze.Causes = append(freeze.Causes, cause)
	}
	if err := emitTypedEvent(ctx, &types.EventFreezeCauseAdded{
		Worker: address, FreezeId: freeze.FreezeId, Height: height, Cause: cause, Overflowed: overflowed,
	}); err != nil {
		return err
	}
	return k.reviewFreeze(ctx, worker, freeze, height)
}

func (k Keeper) startFreeze(ctx context.Context, worker types.AddrKey, address string, cause types.FreezeCauseV1, height uint64) error {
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
	if err := emitTypedEvent(ctx, &types.EventWorkerFrozen{Worker: address, FreezeId: id, Height: height, Cause: cause}); err != nil {
		return err
	}
	return k.reviewFreeze(ctx, worker, types.WorkerFreezeState{
		Worker: address, FreezeId: id, Started: clock, StartedHeight: height, Terms: params.Verification.FreezeTerms(),
		Causes: []types.FreezeCauseV1{cause}, Phase: types.FreezePhaseV1_FREEZE_PHASE_V1_HELD,
	}, height)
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

func (k Keeper) dropFreezeCauses(ctx context.Context, freeze *types.WorkerFreezeState, match func(types.FreezeCauseV1) bool, how freezeCauseClose, height uint64) (int, error) {
	kept := freeze.Causes[:0:0]
	for _, cause := range freeze.Causes {
		if !match(cause) {
			kept = append(kept, cause)
			continue
		}
		if how.end == freezeCleared {
			freeze.HadClearedCause = true
		}
		if err := emitTypedEvent(ctx, &types.EventFreezeCauseClosed{
			Worker: freeze.Worker, FreezeId: freeze.FreezeId, Height: height, Cause: cause, End: how.end, Authority: how.authority, Reason: how.reason,
		}); err != nil {
			return 0, err
		}
	}
	closed := len(freeze.Causes) - len(kept)
	freeze.Causes = kept
	return closed, nil
}

// reviewFreeze does what the time a freeze has lasted asks for and stores it, or ends
// it. The next look is entered in the wake index.
func (k Keeper) reviewFreeze(ctx context.Context, worker types.AddrKey, freeze types.WorkerFreezeState, height uint64) error {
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
	if len(freeze.Causes) == 0 && !freeze.CausesOverflowed && (!freeze.HadClearedCause || lasted >= minimum) {
		return k.endFreeze(ctx, worker, freeze, clock, lasted, height)
	}
	if !freeze.DispatchStopped && lasted >= freezeStopDispatchAt(freeze.Terms) {
		if err := k.setDispatchPause(ctx, freeze.Worker, hubtypes.WorkerPauseReasonFreezeEnding, true); err != nil {
			return err
		}
		freeze.DispatchStopped = true
	}
	if err := k.Freeze.Row.Set(ctx, worker, freeze); err != nil {
		return err
	}
	return k.setFreezeWake(ctx, worker, freezeNextWake(freeze, clock, lasted))
}

func freezeStopDispatchAt(terms types.FreezeTermsV1) uint64 {
	return (terms.MaxSeconds - min(terms.MaxSeconds, terms.StopDispatchLeadSeconds)) * freezeMillisecondsPerSecond
}

// freezeNextWake is the reading of the clock at which a freeze has to be looked at
// again, or zero. An outage moves the point further away; the look then finds that it
// is too early.
func freezeNextWake(freeze types.WorkerFreezeState, clock types.FreezeClockReadingV1, lasted uint64) uint64 {
	next := uint64(0)
	for _, at := range []uint64{freeze.Terms.MinSeconds * freezeMillisecondsPerSecond, freezeStopDispatchAt(freeze.Terms)} {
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
	if err := emitTypedEvent(ctx, &types.EventWorkerUnfrozen{Worker: freeze.Worker, FreezeId: freeze.FreezeId, Height: height, FrozenMs: lasted}); err != nil {
		return err
	}
	return k.enterPayQueue(ctx, worker)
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

// hasUnpaidFrom reports whether the Worker has money that is not at its end in a batch,
// or in a row of its own, created at runMs or before. The first batch is the oldest.
func (k Keeper) hasUnpaidFrom(ctx context.Context, worker types.AddrKey, runMs uint64) (bool, error) {
	period, found, err := firstPairSuffix(ctx, k.Freeze.FundsBatch, worker)
	if err != nil {
		return false, err
	}
	if found {
		batch, err := k.WorkerBatch.Get(ctx, collections.Join(worker, period))
		if err != nil {
			return false, err
		}
		if batch.Created != nil && batch.Created.RunMs <= runMs {
			return true, nil
		}
	}
	// The rows of single orders are few and in no order of time: any one counts.
	return v1AnyRow(ctx, k.Freeze.HeldPayByWorker, collections.NewPrefixedPairRange[types.AddrKey, types.Hash32Key](worker))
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

// firstPairSuffix returns the second part of the first key that begins with prefix.
func firstPairSuffix[A, B any](ctx context.Context, set collections.KeySet[collections.Pair[A, B]], prefix A) (B, bool, error) {
	var none B
	iter, err := set.Iterate(ctx, collections.NewPrefixedPairRange[A, B](prefix))
	if err != nil {
		return none, false, err
	}
	defer iter.Close()
	if !iter.Valid() {
		return none, false, nil
	}
	key, err := iter.Key()
	if err != nil {
		return none, false, err
	}
	return key.K2(), true, nil
}
