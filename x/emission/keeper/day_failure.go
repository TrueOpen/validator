package keeper

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/emission/types"
)

const (
	maxFailureReasonBytes = 256
	stepClose             = "close day"
)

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

// ledgerFailure names what failed: a step, and the row if it was a single one.
type ledgerFailure struct {
	day   uint64
	step  string
	payee string
	role  types.RewardRole
}

// announceFailure logs a failure and emits the event operators alarm on. The
// failure to settle a day has an event of its own.
func (k Keeper) announceFailure(ctx context.Context, what ledgerFailure, attempts uint32, failure error) {
	sdkCtx, reason := sdk.UnwrapSDKContext(ctx), failureReason(failure)
	sdkCtx.Logger().Error("daily ledger failure", "module", types.ModuleName, "day", what.day, "step", what.step, "payee", what.payee, "role", what.role, "attempts", attempts, "reason", reason)
	var err error
	if what.step == stepClose {
		err = sdkCtx.EventManager().EmitTypedEvent(&types.EventDaySettlementFailed{Day: what.day, FailedAttempts: attempts, Reason: reason})
	} else {
		err = sdkCtx.EventManager().EmitTypedEvent(&types.EventLedgerStepFailed{
			Day: what.day, Step: what.step, PayeeAddress: what.payee, Role: what.role, FailedAttempts: attempts, Reason: reason,
		})
	}
	if err != nil {
		sdkCtx.Logger().Error("a failure event could not be emitted", "module", types.ModuleName, "err", err)
	}
}

// countFailure records a failure in the record of the day it concerns and
// announces it. It never fails itself.
func (k Keeper) countFailure(ctx context.Context, what ledgerFailure, failure error) {
	attempts := uint32(0)
	if err := isolated(ctx, func(ctx context.Context) error {
		record, err := k.DayRecords.Get(ctx, what.day)
		if errors.Is(err, collections.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if record.FailedAttempts != math.MaxUint32 {
			record.FailedAttempts++
		}
		attempts, record.LastFailureReason = record.FailedAttempts, failureReason(failure)
		if what.step != stepClose {
			record.LastFailureReason = failureReason(fmt.Errorf("%s: %s", what.step, record.LastFailureReason))
		}
		return k.DayRecords.Set(ctx, what.day, record)
	}); err != nil {
		sdk.UnwrapSDKContext(ctx).Logger().Error("a failure could not be counted", "module", types.ModuleName, "day", what.day, "err", err)
	}
	k.announceFailure(ctx, what, attempts, failure)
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
	k.countFailure(ctx, ledgerFailure{day: day, step: step}, failure)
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
