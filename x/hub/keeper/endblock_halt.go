package keeper

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/hub/types"
)

// A Hub EndBlock step that fails in every block halts the chain in the end: a
// chain that goes on without it for good is worse than one that stops. With
// max_end_block_step_failure_seconds set, the limit is the time the step has been
// failing; without it, MaxConsecutiveHubEndBlockStepFailures blocks.
//
// The time is the sum of the block times between the failing blocks, each counted
// as at most maxStepFailureGapSeconds. A halt of the whole network for another
// reason therefore uses up almost nothing of the limit.
//
// Neither table is in genesis: a chain started from an export counts from zero.

const maxStepFailureGapSeconds = uint64(60)

// EventTypeHubEndBlockStepHaltWarning is emitted once, when a step has been
// failing for half the time that halts the chain.
const EventTypeHubEndBlockStepHaltWarning = "hub_endblock_step_halt_warning"

func (k Keeper) clearEndBlockStepFailure(ctx context.Context, step string) error {
	has, err := k.EndBlockStepFailures.Has(ctx, step)
	if err != nil || !has {
		return err
	}
	if err := k.EndBlockStepFailingTime.Remove(ctx, step); err != nil {
		return err
	}
	return k.EndBlockStepFailures.Remove(ctx, step)
}

func (k Keeper) recordEndBlockStepFailure(ctx context.Context, params types.HubParamsV2, step string, height uint64, stepErr error) error {
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	prev, err := k.GetEndBlockStepConsecutiveFailures(ctx, step)
	if err != nil {
		return err
	}
	failures := prev + 1
	if err := k.EndBlockStepFailures.Set(ctx, step, failures); err != nil {
		return err
	}
	sdkCtx.Logger().Error("hub endblock sweep failed; recording step failure",
		"step", step, "consecutive_failures", failures, "height", height, "err", stepErr)
	sdkCtx.EventManager().EmitEvent(sdk.NewEvent(
		EventTypeHubEndBlockStepError,
		sdk.NewAttribute("step", step),
		sdk.NewAttribute("consecutive_failures", strconv.FormatUint(failures, 10)),
		sdk.NewAttribute("height", strconv.FormatUint(height, 10)),
		sdk.NewAttribute("error", stepErr.Error()),
	))
	limit := params.MaxEndBlockStepFailureSeconds
	if limit == 0 {
		if failures >= MaxConsecutiveHubEndBlockStepFailures {
			return fmt.Errorf("hub endblock step %s failed for %d consecutive blocks at height %d: %w", step, failures, height, stepErr)
		}
		return nil
	}
	before, failing, err := k.addStepFailingTime(ctx, step)
	if err != nil {
		return err
	}
	if failing >= limit {
		return fmt.Errorf("hub endblock step %s has been failing for %d seconds (limit %d) at height %d: %w", step, failing, limit, height, stepErr)
	}
	if half := (limit + 1) / 2; before < half && failing >= half {
		sdkCtx.Logger().Error("A HUB ENDBLOCK STEP KEEPS FAILING AND WILL HALT THE CHAIN",
			"step", step, "failing_seconds", failing, "limit_seconds", limit, "height", height, "err", stepErr)
		sdkCtx.EventManager().EmitEvent(sdk.NewEvent(
			EventTypeHubEndBlockStepHaltWarning,
			sdk.NewAttribute("step", step),
			sdk.NewAttribute("failing_seconds", strconv.FormatUint(failing, 10)),
			sdk.NewAttribute("limit_seconds", strconv.FormatUint(limit, 10)),
			sdk.NewAttribute("height", strconv.FormatUint(height, 10)),
			sdk.NewAttribute("error", stepErr.Error()),
		))
	}
	return nil
}

// addStepFailingTime returns the seconds step had been failing before this block
// and with it. The first failing block counts as zero.
func (k Keeper) addStepFailingTime(ctx context.Context, step string) (before, failing uint64, err error) {
	now := uint64(max(sdk.UnwrapSDKContext(ctx).BlockTime().Unix(), 0))
	last := now
	row, err := k.EndBlockStepFailingTime.Get(ctx, step)
	if err == nil {
		before, last = row.K1(), row.K2()
	} else if !errors.Is(err, collections.ErrNotFound) {
		return 0, 0, err
	}
	failing = before
	if now > last {
		failing += min(now-last, maxStepFailureGapSeconds)
	}
	return before, failing, k.EndBlockStepFailingTime.Set(ctx, step, collections.Join(failing, now))
}
