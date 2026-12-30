package keeper

import (
	"context"

	"cosmossdk.io/collections"
	errorsmod "cosmossdk.io/errors"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// The time limits of penalty_hold.go for the pending penalties of Verifiers. A
// penalty waits from its hold, or from the first failed try to execute it. Such a
// penalty has manual_hold set as well once its tries are used up; held_by_address tells
// a hold from it.

func v1VerifierWholeBond(penalty types.V1VerifierPendingPenaltyState) bool {
	return penalty.Tombstone || penalty.SlashBps >= types.BasisPointsMaximum
}

func v1VerifierWaitEnd(penalty types.V1VerifierPendingPenaltyState, v types.VerificationParamsV1) uint64 {
	if penalty.LockReduced || penalty.LockReleased {
		return 0
	}
	return penaltyWaitEnd(v, penalty.WaitingSinceHeight, penalty.HeldByAddress != "", v1VerifierWholeBond(penalty), penalty.Extended)
}

// v1BeginVerifierWait starts the wait of a penalty that has none yet. The caller
// stores the penalty.
func (k Keeper) v1BeginVerifierWait(ctx context.Context, v types.VerificationParamsV1, penalty *types.V1VerifierPendingPenaltyState, height uint64) error {
	if !penaltyWaitLimited(v) || penalty.WaitingSinceHeight != 0 {
		return nil
	}
	penalty.WaitingSinceHeight = height
	return k.Penalty.VerifierWaitDue.Set(ctx, collections.Join(v1VerifierWaitEnd(*penalty, v), penalty.PenaltyId))
}

func (k Keeper) v1ExtendVerifierWait(ctx context.Context, v types.VerificationParamsV1, penalty types.V1VerifierPendingPenaltyState) error {
	if v1VerifierWaitEnd(penalty, v) == 0 || penalty.Extended || penalty.HeldByAddress == "" && !v1VerifierWholeBond(penalty) {
		return errorsmod.Wrapf(types.ErrInvalidV1PanelRegistry, "penalty %d has no wait to extend", penalty.PenaltyId)
	}
	penalty.Extended = true
	return k.V1C3.Penalty.Set(ctx, penalty.PenaltyId, penalty)
}

// endVerifierWaits is endPenaltyWaits for Verifiers.
func (k Keeper) endVerifierWaits(ctx context.Context, params types.TaskParamsV1, height uint64, limit int) error {
	return sweepDueRows(ctx, k, k.Penalty.VerifierWaitDue, dueBy(pairHeight[uint64], height), height, limit, func(ctx context.Context, key collections.Pair[uint64, uint64]) error {
		if err := k.Penalty.VerifierWaitDue.Remove(ctx, key); err != nil {
			return err
		}
		penalty, err := k.V1C3.Penalty.Get(ctx, key.K2())
		if errIsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		end := v1VerifierWaitEnd(penalty, params.Verification)
		switch {
		case end == 0:
			return nil
		case end > height:
			return k.Penalty.VerifierWaitDue.Set(ctx, collections.Join(end, penalty.PenaltyId))
		case penalty.HeldByAddress != "":
			if err := k.countExpiredHold(ctx, penalty.HeldByAddress); err != nil {
				return err
			}
			if err := k.v1CancelVerifierPenalty(ctx, penalty, height); err != nil {
				return err
			}
			return emitTypedEvent(ctx, &types.EventPenaltyHoldExpired{
				VerifierPenaltyId: penalty.PenaltyId, OperatorAddress: penalty.Verifier, HeldByAddress: penalty.HeldByAddress,
			})
		}
		locked := shared.NewAmount(0)
		if v1VerifierWholeBond(penalty) {
			penalty.LockReleased = true
		} else {
			if penalty.FixedAmount == nil {
				// Queued before the limits were set.
				amount, err := k.v1SlashOf(ctx, penalty.Verifier, penalty.SlashBps)
				if err != nil {
					return err
				}
				fixed := shared.NewAmount(amount)
				penalty.FixedAmount = &fixed
			}
			penalty.LockReduced, locked = true, *penalty.FixedAmount
		}
		if err := k.V1C3.Penalty.Set(ctx, penalty.PenaltyId, penalty); err != nil {
			return err
		}
		return emitTypedEvent(ctx, &types.EventPenaltyLockReleased{
			VerifierPenaltyId: penalty.PenaltyId, OperatorAddress: penalty.Verifier, LockedAmount: locked,
		})
	}, nil)
}

// v1VerifierPenaltyLock is what the pending penalties of a Verifier keep of its bond,
// or blocked while one of them keeps all of it. Its suspension keeps the bond in as
// well, but not once a wait has let go: it would then outlast the limit.
func (k Keeper) v1VerifierPenaltyLock(ctx context.Context, verifier types.AddrKey, operator string) (locked uint64, blocked bool, err error) {
	letGo := false
	err = k.V1C3.VerifierPenaltyIdx.Walk(ctx, collections.NewPrefixedPairRange[types.AddrKey, uint64](verifier), func(at collections.Pair[types.AddrKey, uint64]) (bool, error) {
		penalty, err := k.V1C3.Penalty.Get(ctx, at.K2())
		letGo = letGo || penalty.LockReduced || penalty.LockReleased
		if err != nil || penalty.LockReleased {
			return false, err
		}
		if !penalty.LockReduced {
			blocked = true
			return true, nil
		}
		amount, err := shared.ParseAmount(*penalty.FixedAmount)
		locked = saturatingAdd(locked, amount)
		return false, err
	})
	if err != nil || blocked || letGo {
		return locked, blocked, err
	}
	blocked, err = k.v1VerifierSuspended(ctx, operator)
	return locked, blocked, err
}
