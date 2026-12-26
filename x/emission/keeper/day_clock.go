package keeper

import (
	"context"
	"errors"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/emission/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// haltSeconds is the time between two blocks that counts as a halt.
const haltSeconds = uint64(600)

// blockAfterHalt tells whether the chain stood still before this block. The
// first block after an import counts as one, since the export has no block time.
func (k Keeper) blockAfterHalt(ctx context.Context) (bool, error) {
	last, err := optional(ctx, k.LastBlockTime)
	if err != nil || last == nil {
		return true, err
	}
	now := uint64(sdk.UnwrapSDKContext(ctx).BlockTime().Unix())
	return now > shared.SaturatingAddUint64(*last, haltSeconds), nil
}

// startClock carries the counters over to a new day. They count days the chain
// ran and not calendar days, because a halt must neither use up the time holders
// have to claim nor the days in which a reward can still be forfeited.
// running_days counts the days with a block and times the reward delay.
// full_days counts the days before this one that no halt touched and times the
// claim period, so a halt can only make that longer.
func (k Keeper) startClock(ctx context.Context, record *types.DayRecord, hasBlock bool) error {
	previous, err := k.DayRecords.Get(ctx, record.Day-1)
	switch {
	case errors.Is(err, collections.ErrNotFound):
	case err != nil:
		return err
	default:
		record.RunningDays, record.FullDays = previous.RunningDays, previous.FullDays
		if !previous.Halted {
			record.FullDays++
		}
	}
	if hasBlock {
		record.RunningDays++
	} else {
		record.Halted = true
	}
	return nil
}

func (k Keeper) markHalted(ctx context.Context, day uint64) error {
	record, err := k.DayRecords.Get(ctx, day)
	if err != nil || record.Halted {
		return err
	}
	record.Halted = true
	return k.DayRecords.Set(ctx, day, record)
}

func daysLeft(total uint32, used uint64) uint64 {
	if used >= uint64(total) {
		return 0
	}
	return uint64(total) - used
}

// daysToMature is how many more days the chain has to run until the rewards of
// a closed day are minted.
func (k Keeper) daysToMature(ctx context.Context, record types.DayRecord) (uint64, error) {
	latest, _, err := k.latestDay(ctx)
	return daysLeft(record.Params.RewardDelayDays, latest.RunningDays-min(latest.RunningDays, record.RunningDays)), err
}

// daysToExpire is how many more days a matured reward can be claimed.
func (k Keeper) daysToExpire(ctx context.Context, record types.DayRecord) (uint64, error) {
	latest, _, err := k.latestDay(ctx)
	return daysLeft(record.Params.ClaimExpiryDays, latest.FullDays-min(latest.FullDays, record.MaturedFullDays)), err
}
