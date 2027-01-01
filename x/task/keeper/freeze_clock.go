package keeper

import (
	"context"

	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/task/types"
)

const freezeMillisecondsPerSecond = uint64(1_000)

func blockTimeMs(ctx context.Context) uint64 {
	return uint64(max(sdk.UnwrapSDKContext(ctx).BlockTime().UnixMilli(), 0))
}

// freezeClock returns the clock; before its first tick it stands at zero.
func (k Keeper) freezeClock(ctx context.Context) (types.FreezeClockReadingV1, error) {
	clock, err := k.Freeze.Clock.Get(ctx)
	if errIsNotFound(err) {
		return types.FreezeClockReadingV1{}, nil
	}
	return clock.Reading, err
}

// tickFreezeClock moves the clock by the time since the last block. A longer gap than
// freeze_block_gap_max_seconds is a halt and does not count at all. It runs after the
// outage clock of the block, whose state says whether the time is one of an outage.
func (k Keeper) tickFreezeClock(ctx context.Context) error {
	params, err := k.Params.Get(ctx)
	if err != nil || !params.Verification.FreezeOn() {
		return err
	}
	now := blockTimeMs(ctx)
	clock, err := k.Freeze.Clock.Get(ctx)
	if errIsNotFound(err) {
		return k.Freeze.Clock.Set(ctx, types.FreezeClockState{LastBlockTimeMs: now})
	}
	if err != nil {
		return err
	}
	if now > clock.LastBlockTimeMs {
		passed := now - clock.LastBlockTimeMs
		if passed <= params.Verification.FreezeBlockGapMaxSeconds*freezeMillisecondsPerSecond {
			clock.Reading.RunMs += passed
			if outage, found, err := k.v1Clock(ctx); err != nil {
				return err
			} else if found && v1ClockPaused(outage) {
				clock.Reading.OutageMs += passed
			}
		}
	}
	clock.LastBlockTimeMs = now
	return k.Freeze.Clock.Set(ctx, clock)
}

// freezeClockSpan is the time between two readings, less the outage in it, of which at
// most creditSeconds count.
func freezeClockSpan(from, to types.FreezeClockReadingV1, creditSeconds uint64) uint64 {
	run := to.RunMs - min(to.RunMs, from.RunMs)
	outage := to.OutageMs - min(to.OutageMs, from.OutageMs)
	return run - min(run, outage, creditSeconds*freezeMillisecondsPerSecond)
}
