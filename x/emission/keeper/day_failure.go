package keeper

import (
	"context"
	"errors"
	"math"
	"strings"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/emission/types"
)

const maxFailureReasonBytes = 256

// isolated runs a part of a step whose failure must not touch the rest: nothing
// it wrote stays when it fails or panics.
func isolated(ctx context.Context, run func(context.Context) error) (err error) {
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	cacheCtx, write := sdkCtx.CacheContext()
	defer func() {
		if recovered := recover(); recovered != nil {
			// The reason goes into the state, so it may not depend on the node.
			sdkCtx.Logger().Error("panic in the daily ledger", "module", types.ModuleName, "panic", recovered)
			err = errors.New("panic")
		}
	}()
	if err := run(cacheCtx); err != nil {
		return err
	}
	write()
	return nil
}

func failureReason(err error) string {
	reason := strings.ToValidUTF8(err.Error(), "?")
	if strings.HasPrefix(reason, "panic") {
		return "panic"
	}
	if len(reason) > maxFailureReasonBytes {
		reason = strings.ToValidUTF8(reason[:maxFailureReasonBytes], "")
	}
	return reason
}

// announceFailure logs a failure and emits the event operators alarm on.
func (k Keeper) announceFailure(ctx context.Context, day uint64, attempts uint32, reason string) {
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	sdkCtx.Logger().Error("daily ledger failure", "module", types.ModuleName, "day", day, "attempts", attempts, "reason", reason)
	if err := sdkCtx.EventManager().EmitTypedEvent(&types.EventDaySettlementFailed{Day: day, FailedAttempts: attempts, Reason: reason}); err != nil {
		sdkCtx.Logger().Error("a failure event could not be emitted", "module", types.ModuleName, "err", err)
	}
}

// countFailure records the failure of a part of the ledger in the record of the
// day it concerns and announces it. It never fails itself.
func (k Keeper) countFailure(ctx context.Context, day uint64, part string, failure error) {
	reason, attempts := failureReason(failure), uint32(0)
	if part != "" {
		reason = failureReason(errors.New(part + ": " + reason))
	}
	if err := isolated(ctx, func(ctx context.Context) error {
		record, err := k.DayRecords.Get(ctx, day)
		if errors.Is(err, collections.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if record.FailedAttempts != math.MaxUint32 {
			record.FailedAttempts++
		}
		attempts, record.LastFailureReason = record.FailedAttempts, reason
		return k.DayRecords.Set(ctx, day, record)
	}); err != nil {
		sdk.UnwrapSDKContext(ctx).Logger().Error("a failure could not be counted", "module", types.ModuleName, "day", day, "err", err)
	}
	k.announceFailure(ctx, day, attempts, reason)
}

// onFailedStep counts a failed step for the day it was working on.
func (k Keeper) onFailedStep(ctx context.Context, step string, failure error) {
	var day uint64
	if err := isolated(ctx, func(ctx context.Context) (err error) {
		day, err = k.stepDay(ctx, step)
		return err
	}); err != nil {
		sdk.UnwrapSDKContext(ctx).Logger().Error("the day of a failed step is unknown", "module", types.ModuleName, "step", step, "err", err)
	}
	k.countFailure(ctx, day, step, failure)
}

func (k Keeper) stepDay(ctx context.Context, step string) (uint64, error) {
	switch step {
	case stepRemainder:
		cursor, err := optional(ctx, k.RemainderCursor)
		if err != nil || cursor == nil {
			return 0, err
		}
		return cursor.Day, nil
	case stepMature:
		state, err := k.sweepState(ctx, maturitySweep)
		return state.Day, err
	case stepExpire:
		state, err := k.sweepState(ctx, expirySweep)
		return state.Day, err
	}
	latest, found, err := k.latestDay(ctx)
	if err != nil || found {
		return latest.Day, err
	}
	bucket, err := k.Bucket.Get(ctx)
	return bucket.Day + 1, err
}
