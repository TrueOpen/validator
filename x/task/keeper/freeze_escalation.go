package keeper

import (
	"context"

	"cosmossdk.io/collections"
	errorsmod "cosmossdk.io/errors"

	"github.com/TrueOpen/node/x/task/types"
)

// The escalation under freeze_rule 1. It releases the pay of the Worker when it
// completes, so nothing but a verdict moves it on:
//
//   - only PASS and GRAY resolve an order; every other end gives its slot back, and the
//     draining phase goes back to a supplement for it;
//   - it never settles for fewer orders. Out of extensions it is incomplete: it asks for
//     no more probes and has no deadline, but still takes and counts orders;
//   - it stands still while a penalty of the Worker is pending, and goes on when the last
//     one is withdrawn.
//
// It keeps the parameters it started with.

const (
	phaseSupplement = types.EscalationPhaseV1_ESCALATION_PHASE_V1_SUPPLEMENT
	phaseDrain      = types.EscalationPhaseV1_ESCALATION_PHASE_V1_DRAIN
)

// freezeRuleEscalation reports an escalation that began under freeze_rule 1.
func freezeRuleEscalation(escalation types.MinerEscalationState) bool {
	return escalation.WindowBlocks != 0
}

// withFreezeTerms gives an escalation the parameters it keeps to its end.
func withFreezeTerms(escalation types.MinerEscalationState, v types.VerificationParamsV1) types.MinerEscalationState {
	escalation.WindowBlocks, escalation.SupplementBlocks = v.EscalationWindowBlocks, v.EscalationSupplementBlocks
	escalation.ExtensionsMax = v.EscalationExtensionsMax
	return escalation
}

// returnFreezeSlot gives the slot of an order back that says nothing about the Worker.
func (k Keeper) returnFreezeSlot(ctx context.Context, worker types.AddrKey, escalation types.MinerEscalationState, height uint64) error {
	if escalation.DrawnOrders > 0 {
		escalation.DrawnOrders--
	}
	return k.moveEscalationOn(ctx, worker, escalation, height)
}

// moveEscalationOn stores an escalation and leaves a draining phase that has orders
// missing again.
func (k Keeper) moveEscalationOn(ctx context.Context, worker types.AddrKey, escalation types.MinerEscalationState, height uint64) error {
	if escalation.Suspended || escalation.Phase != phaseDrain || escalation.DrawnOrders >= escalation.TargetOrders {
		return k.v1SetEscalation(ctx, worker, escalation)
	}
	return k.askForMoreOrders(ctx, worker, escalation, height)
}

// askForMoreOrders begins one more supplement phase, or finds that there is none left.
func (k Keeper) askForMoreOrders(ctx context.Context, worker types.AddrKey, escalation types.MinerEscalationState, height uint64) error {
	if escalation.Incomplete || escalation.Extensions >= escalation.ExtensionsMax {
		escalation.Phase, escalation.PhaseDeadlineHeight, escalation.Incomplete = phaseSupplement, 0, true
		return k.v1SetEscalation(ctx, worker, escalation)
	}
	return k.v1ExtendEscalation(ctx, worker, escalation, escalation.SupplementBlocks, height)
}

// suspendEscalation has the escalation of a Worker stand still for a pending penalty.
func (k Keeper) suspendEscalation(ctx context.Context, worker types.AddrKey, height uint64) error {
	escalation, active, err := k.v1Escalation(ctx, worker)
	if err != nil || !active || escalation.Suspended {
		return err
	}
	if due := escalation.PhaseDeadlineHeight; due != 0 {
		if err := k.V1C2.EscalationDue.Remove(ctx, collections.Join(due, worker)); err != nil {
			return err
		}
		escalation.SuspendedPhaseBlocks = max(due-min(due, height), 1)
	}
	escalation.Suspended, escalation.PhaseDeadlineHeight = true, 0
	return k.v1SetEscalation(ctx, worker, escalation)
}

// resumeEscalation lets it go on once no penalty is pending any more. What its orders
// ended with meanwhile takes effect now.
func (k Keeper) resumeEscalation(ctx context.Context, params types.TaskParamsV1, worker types.AddrKey, height uint64) error {
	escalation, active, err := k.v1Escalation(ctx, worker)
	if err != nil || !active || !escalation.Suspended {
		return err
	}
	if pending, err := k.hasPendingPenalty(ctx, worker); err != nil || pending {
		return err
	}
	if left := escalation.SuspendedPhaseBlocks; left != 0 {
		deadline, overflow := checkedHeightAdd(height, left)
		if overflow {
			return errorsmod.Wrap(types.ErrInvariantBroken, "escalation deadline overflows")
		}
		escalation.PhaseDeadlineHeight = deadline
	}
	escalation.Suspended, escalation.SuspendedPhaseBlocks = false, 0
	if escalation.ResolvedOrders >= escalation.TargetOrders {
		return k.v1CloseEscalationSafely(ctx, worker, escalation, params, height)
	}
	return k.moveEscalationOn(ctx, worker, escalation, height)
}

func (k Keeper) hasPendingPenalty(ctx context.Context, worker types.AddrKey) (bool, error) {
	return v1AnyRow(ctx, k.V1C2.WorkerPendingIdx, collections.NewPrefixedPairRange[types.AddrKey, uint64](worker))
}
