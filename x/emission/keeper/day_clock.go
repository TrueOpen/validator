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

// The kinds of DayClock values. A halt must not use up the time holders have to
// claim, nor the days in which a reward can still be forfeited, so both are
// counted in days the chain ran instead of calendar days.
const (
	// clockRunning is the number of days with a block, up to and including the
	// day. The reward delay is counted in them.
	clockRunning = uint32(iota + 1)
	// clockFull is the number of days without a halt before the day. The claim
	// period is counted in them, so a halt can only make it longer.
	clockFull
	// clockMatured is the clockFull value of the day a reward day matured on.
	clockMatured
	// clockHalted marks a day a halt touched.
	clockHalted
	// clockLastBlock is the time of the last block, under day 0.
	clockLastBlock
)

func (k Keeper) clock(ctx context.Context, kind uint32, day uint64) (uint64, error) {
	value, err := k.DayClock.Get(ctx, collections.Join(kind, day))
	if errors.Is(err, collections.ErrNotFound) {
		return 0, nil
	}
	return value, err
}

func (k Keeper) setClock(ctx context.Context, kind uint32, day, value uint64) error {
	return k.DayClock.Set(ctx, collections.Join(kind, day), value)
}

// blockAfterHalt tells whether the chain stood still before this block. The
// first block after an import counts as one, since the export has no block time.
func (k Keeper) blockAfterHalt(ctx context.Context) (bool, error) {
	last, err := k.clock(ctx, clockLastBlock, 0)
	if err != nil {
		return false, err
	}
	now := uint64(sdk.UnwrapSDKContext(ctx).BlockTime().Unix())
	return last == 0 || now > shared.SaturatingAddUint64(last, haltSeconds), nil
}

// startClock carries the counters over to a new day.
func (k Keeper) startClock(ctx context.Context, day uint64, hasBlock bool) error {
	running, err := k.clock(ctx, clockRunning, day-1)
	if err != nil {
		return err
	}
	full, err := k.clock(ctx, clockFull, day-1)
	if err != nil {
		return err
	}
	halted, err := k.clock(ctx, clockHalted, day-1)
	if err != nil {
		return err
	}
	if halted == 0 {
		full++
	}
	if hasBlock {
		running++
	} else if err := k.setClock(ctx, clockHalted, day, 1); err != nil {
		return err
	}
	if err := k.setClock(ctx, clockRunning, day, running); err != nil {
		return err
	}
	return k.setClock(ctx, clockFull, day, full)
}

// clockSince returns how far the counter kind has moved to the newest day since
// the value stored under from for day.
func (k Keeper) clockSince(ctx context.Context, kind, from uint32, day uint64) (uint64, error) {
	latest, found, err := k.latestDay(ctx)
	if err != nil || !found {
		return 0, err
	}
	now, err := k.clock(ctx, kind, latest.Day)
	if err != nil {
		return 0, err
	}
	start, err := k.clock(ctx, from, day)
	if err != nil || start > now {
		return 0, err
	}
	return now - start, nil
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
	used, err := k.clockSince(ctx, clockRunning, clockRunning, record.Day)
	return daysLeft(record.Params.RewardDelayDays, used), err
}

// daysToExpire is how many more days a matured reward can be claimed.
func (k Keeper) daysToExpire(ctx context.Context, record types.DayRecord) (uint64, error) {
	used, err := k.clockSince(ctx, clockFull, clockMatured, record.Day)
	return daysLeft(record.Params.ClaimExpiryDays, used), err
}

func (k Keeper) dropClock(ctx context.Context, day uint64) error {
	for kind := clockRunning; kind <= clockHalted; kind++ {
		if err := k.DayClock.Remove(ctx, collections.Join(kind, day)); err != nil {
			return err
		}
	}
	return nil
}
