package keeper

import (
	"bytes"
	"context"

	"cosmossdk.io/collections"
	errorsmod "cosmossdk.io/errors"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/TrueOpen/node/x/task/types"

	shared "github.com/TrueOpen/node/x/shared/types"
)

// How long a pending effect that is not executed keeps the bond of its Worker.
//
// An effect waits when an account holds it, when the brake of its model froze it, or
// when its execution failed. From then on withdraw_hold_max_blocks run:
//
//   - a hold nobody decided on ends with the effect withdrawn, counted for the account
//     that set it. Governance can extend it once;
//   - the other two keep only the amount of the penalty and let go of the rest. A
//     penalty of the whole bond keeps all of it, for penalty_lock_max_blocks, which
//     governance can extend once; then it holds nothing and waits for governance.
//
// Under freeze_rule 1 a penalty takes part of the bond only when it is executed, so it
// keeps all of it until then. One that is not held has penalty_lock_max_blocks, which
// nobody can extend, and is withdrawn after that (endPenaltyWait).
//
// The Worker gets no new orders meanwhile. Without the parameters an effect waits as
// long as it takes and is computed when it is executed.

// penaltyRetryBlocks is a day at 2.5 blocks a second.
const penaltyRetryBlocks = uint64(216_000)

func penaltyWaitLimited(v types.VerificationParamsV1) bool { return v.WithdrawHoldMaxBlocks != 0 }

// v1WholeBond reports an effect that takes the whole bond.
func v1WholeBond(effect types.PendingCheatEffectState) bool {
	return effect.Tombstone || effect.SlashBps >= types.BasisPointsMaximum
}

// v1WaitEnd is the height a wait has its consequence at, or zero when the effect does
// not wait or has had it. A wait that began under the limits keeps them when they are
// taken away later.
func v1WaitEnd(effect types.PendingCheatEffectState, v types.VerificationParamsV1) uint64 {
	if v.FreezeOn() {
		// Nothing lets go of a part: the whole time, and once more for a hold only.
		return penaltyWaitEnd(v, effect.WaitingSinceHeight, effect.ManualHold, true, effect.ManualHold && effect.Extended)
	}
	if effect.LockReduced || effect.LockReleased {
		return 0
	}
	return penaltyWaitEnd(v, effect.WaitingSinceHeight, effect.ManualHold, v1WholeBond(effect), effect.Extended)
}

func penaltyWaitEnd(v types.VerificationParamsV1, since uint64, held, wholeBond, extended bool) uint64 {
	if since == 0 {
		return 0
	}
	blocks := v.WithdrawHoldMaxBlocks
	if blocks == 0 {
		blocks = types.RecommendedWithdrawHoldMaxBlocks
	}
	if !held && wholeBond {
		if blocks = v.PenaltyLockMaxBlocks; blocks == 0 {
			blocks = types.RecommendedPenaltyLockMaxBlocks
		}
	}
	if extended {
		blocks *= 2
	}
	end, overflow := checkedHeightAdd(since, blocks)
	if overflow {
		return ^uint64(0)
	}
	return end
}

// v1FixPenalty stores the slash of an effect at its confirmation. Part of the bond may
// leave before the effect is executed, and that must not make it smaller.
func (k Keeper) v1FixPenalty(ctx context.Context, effect *types.PendingCheatEffectState) error {
	if effect.FixedAmount != nil {
		return nil
	}
	amount, err := k.v1SlashOf(ctx, effect.Worker, effect.SlashBps)
	if err != nil {
		return err
	}
	fixed := shared.NewAmount(amount)
	effect.FixedAmount = &fixed
	return nil
}

// v1SlashOf is a slash computed on the bond of now.
func (k Keeper) v1SlashOf(ctx context.Context, operator string, bps uint32) (uint64, error) {
	hub, ok := k.v1C2Hub()
	if !ok {
		return 0, errorsmod.Wrap(types.ErrInvariantBroken, "the Hub keeper does not support V1 penalties")
	}
	base, err := hub.V1BondSlashBase(ctx, operator)
	if err != nil {
		return 0, err
	}
	amount, ok := mulDivFloorRound(base, uint64(bps), uint64(types.BasisPointsMaximum))
	if !ok {
		return 0, errorsmod.Wrap(types.ErrInvariantBroken, "V1 slash overflows")
	}
	return amount, nil
}

// v1BeginWait starts the wait of an effect that has none yet, and stores the effect.
func (k Keeper) v1BeginWait(ctx context.Context, v types.VerificationParamsV1, effect *types.PendingCheatEffectState, height uint64) error {
	if penaltyWaitLimited(v) && effect.WaitingSinceHeight == 0 {
		effect.WaitingSinceHeight = height
		if err := k.Penalty.WaitDue.Set(ctx, collections.Join(v1WaitEnd(*effect, v), effect.EffectId)); err != nil {
			return err
		}
	}
	return k.V1C2.PendingEffect.Set(ctx, effect.EffectId, *effect)
}

// endPenaltyWaits runs the consequence of the waits that are over. A row whose effect
// is gone, or was extended meanwhile, is only taken out or moved.
func (k Keeper) endPenaltyWaits(ctx context.Context, params types.TaskParamsV1, height uint64, limit int) error {
	return sweepDueRows(ctx, k, k.Penalty.WaitDue, dueBy(pairHeight[uint64], height), height, limit, func(ctx context.Context, key collections.Pair[uint64, uint64]) error {
		if err := k.Penalty.WaitDue.Remove(ctx, key); err != nil {
			return err
		}
		effect, err := k.V1C2.PendingEffect.Get(ctx, key.K2())
		if errIsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		end := v1WaitEnd(effect, params.Verification)
		switch {
		case end == 0:
			return nil
		case end > height:
			return k.Penalty.WaitDue.Set(ctx, collections.Join(end, effect.EffectId))
		case params.Verification.FreezeOn():
			return k.endPenaltyWait(ctx, effect, height)
		case effect.ManualHold:
			return k.v1HoldExpired(ctx, effect, height)
		}
		locked := uint64(0)
		if v1WholeBond(effect) {
			effect.LockReleased = true
		} else {
			// Confirmed before the limits were set. They may be gone again.
			if err := k.v1FixPenalty(ctx, &effect); err != nil {
				return err
			}
			effect.LockReduced = true
			if locked, err = k.v1EffectLock(ctx, effect, nil); err != nil {
				return err
			}
		}
		if err := k.V1C2.PendingEffect.Set(ctx, effect.EffectId, effect); err != nil {
			return err
		}
		return emitTypedEvent(ctx, &types.EventPenaltyLockReleased{
			EffectId: effect.EffectId, OperatorAddress: effect.Worker, LockedAmount: shared.NewAmount(locked),
		})
	}, nil)
}

func (k Keeper) v1HoldExpired(ctx context.Context, effect types.PendingCheatEffectState, height uint64) error {
	if effect.ManualHold {
		if err := k.countExpiredHold(ctx, effect.HeldByAddress); err != nil {
			return err
		}
	}
	if err := k.v1CancelEffect(ctx, effect, height); err != nil {
		return err
	}
	return emitTypedEvent(ctx, &types.EventPenaltyHoldExpired{
		EffectId: effect.EffectId, OperatorAddress: effect.Worker, HeldByAddress: effect.HeldByAddress,
	})
}

func (k Keeper) countExpiredHold(ctx context.Context, authority string) error {
	expired, err := k.Penalty.ExpiredHolds.Get(ctx, authority)
	if err != nil && !errIsNotFound(err) {
		return err
	}
	return k.Penalty.ExpiredHolds.Set(ctx, authority, expired+1)
}

// v1OwnPenalty refuses to let an account decide on a penalty of its own.
func (k Keeper) v1OwnPenalty(v types.VerificationParamsV1, authority []byte, penalized string) error {
	if !penaltyWaitLimited(v) {
		return nil
	}
	own, err := k.addressCodec.StringToBytes(penalized)
	if err != nil {
		return err
	}
	if bytes.Equal(authority, own) {
		return status.Error(codes.PermissionDenied, "the signer is the one that is penalized")
	}
	return nil
}

// v1HoldEffect sets a manual hold. Under the limits an effect that waits already gets
// no second wait.
func (k Keeper) v1HoldEffect(ctx context.Context, v types.VerificationParamsV1, effect types.PendingCheatEffectState, authority string, height uint64) error {
	if penaltyWaitLimited(v) {
		if effect.HoldUsed || effect.WaitingSinceHeight != 0 {
			return errorsmod.Wrapf(types.ErrInvalidPendingCheatAct, "effect %d waits for a decision already", effect.EffectId)
		}
		effect.HeldByAddress, effect.HoldUsed = authority, true
	}
	effect.ManualHold = true
	return k.v1BeginWait(ctx, v, &effect, height)
}

// v1ExtendWait gives a hold, or the lock of a penalty of the whole bond, its time once
// more.
func (k Keeper) v1ExtendWait(ctx context.Context, v types.VerificationParamsV1, effect types.PendingCheatEffectState) error {
	if v1WaitEnd(effect, v) == 0 || effect.Extended || !effect.ManualHold && (v.FreezeOn() || !v1WholeBond(effect)) {
		return errorsmod.Wrapf(types.ErrInvalidPendingCheatAct, "effect %d has no wait to extend", effect.EffectId)
	}
	effect.Extended = true
	return k.V1C2.PendingEffect.Set(ctx, effect.EffectId, effect)
}

// v1EffectLock is what an effect can still take from the bond: its slash and a paid
// trigger batch. Several effects take the same batch back once; seen carries the
// periods counted before.
func (k Keeper) v1EffectLock(ctx context.Context, effect types.PendingCheatEffectState, seen map[uint64]bool) (uint64, error) {
	locked := uint64(0)
	if effect.FixedAmount != nil {
		var err error
		if locked, err = shared.ParseAmount(*effect.FixedAmount); err != nil {
			return 0, err
		}
	}
	if effect.KeepBatch || seen[effect.TriggerPeriod] {
		return locked, nil
	}
	if seen != nil {
		seen[effect.TriggerPeriod] = true
	}
	worker, err := k.v1WorkerKey(effect.Worker)
	if err != nil {
		return 0, err
	}
	batch, err := k.WorkerBatch.Get(ctx, collections.Join(worker, effect.TriggerPeriod))
	if errIsNotFound(err) || err == nil && batch.Status != batchSettled {
		return locked, nil
	}
	if err != nil {
		return 0, err
	}
	paid, err := shared.ParseAmount(types.V1Amount(batch.PaidAmount))
	if err != nil {
		return 0, err
	}
	taken, err := shared.ParseAmount(types.V1Amount(batch.ClawbackAmount))
	if err != nil {
		return 0, err
	}
	return saturatingAdd(locked, paid-min(paid, taken)), nil
}

func saturatingAdd(a, b uint64) uint64 {
	if sum, overflow := checkedAddUint64(a, b); !overflow {
		return sum
	}
	return ^uint64(0)
}

// v1BatchLetGo reports an unpaid batch that waits for nothing but pending effects whose
// wait has let go of the bond. What it owes the Worker stays in it, so no bond has to
// answer for it. A batch that a decision can still hold is not one of them.
func (k Keeper) v1BatchLetGo(ctx context.Context, worker types.AddrKey, batch types.WorkerBatchState) (bool, error) {
	if batch.Status != batchClosing || batch.OpenTaskCount != 0 || len(batch.ForfeitingTaskId) != 0 || batch.PendingCheatHoldCount == 0 {
		return false, nil
	}
	letGo := uint32(0)
	err := k.V1C2.WorkerPendingIdx.Walk(ctx, collections.NewPrefixedPairRange[types.AddrKey, uint64](worker), func(at collections.Pair[types.AddrKey, uint64]) (bool, error) {
		effect, err := k.V1C2.PendingEffect.Get(ctx, at.K2())
		if err == nil && effect.BatchHoldApplied && effect.TriggerPeriod == batch.Period && (effect.LockReduced || effect.LockReleased) {
			letGo++
		}
		return false, err
	})
	return err == nil && letGo == batch.PendingCheatHoldCount, err
}

// WorkerWithdrawalLock is what the penalties of an operator keep of its own bond, or
// blocked when something else, or a penalty that is still to be decided in time, keeps
// all of it.
func (k Keeper) WorkerWithdrawalLock(ctx context.Context, operator string) (locked uint64, blocked bool, err error) {
	params, err := k.Params.Get(withoutGas(ctx))
	if err != nil {
		return 0, false, err
	}
	if !penaltyWaitLimited(params.Verification) {
		blocked, err = k.WorkerHasOpenObligations(ctx, operator)
		return 0, blocked, err
	}
	worker, err := k.sessionAddressToStore("worker obligations", operator)
	if err != nil {
		return 0, false, err
	}
	limit, err := withdrawalLimitNow(ctx, params)
	if err != nil {
		return 0, false, err
	}
	key := types.AddrKey(worker)
	letGo := func(batch types.WorkerBatchState) (bool, error) { return k.v1BatchLetGo(ctx, key, batch) }
	for _, open := range []func() (bool, error){
		func() (bool, error) { return k.workerHasOpenBaseObligations(ctx, key, letGo) },
		func() (bool, error) { return k.v1WorkerOpenObligations(ctx, key, limit) },
		func() (bool, error) { return k.v1VerifierHasSeats(ctx, key) },
	} {
		if blocked, err = open(); err != nil || blocked {
			return 0, blocked, err
		}
	}
	periods := map[uint64]bool{}
	err = k.V1C2.WorkerPendingIdx.Walk(ctx, collections.NewPrefixedPairRange[types.AddrKey, uint64](key), func(at collections.Pair[types.AddrKey, uint64]) (bool, error) {
		effect, err := k.V1C2.PendingEffect.Get(ctx, at.K2())
		if err != nil || effect.LockReleased {
			return false, err
		}
		if !effect.LockReduced {
			blocked = true
			return true, nil
		}
		amount, err := k.v1EffectLock(ctx, effect, periods)
		locked = saturatingAdd(locked, amount)
		return false, err
	})
	if err != nil || blocked {
		return 0, blocked, err
	}
	verifier, blocked, err := k.v1VerifierPenaltyLock(ctx, key, operator)
	return saturatingAdd(locked, verifier), blocked, err
}

// withdrawalLimit is how long an additional audit or a gray review keeps a bond that
// is to be withdrawn. The zero value sets no limit.
type withdrawalLimit struct{ height, blocks uint64 }

func withdrawalLimitNow(ctx context.Context, params types.TaskParamsV1) (withdrawalLimit, error) {
	height, err := currentBlockHeight(ctx)
	return withdrawalLimit{height: height, blocks: params.Verification.WithdrawHoldMaxBlocks}, err
}

func (l withdrawalLimit) over(since uint64) bool {
	return l.blocks != 0 && since != 0 && l.height-min(l.height, since) >= l.blocks
}
