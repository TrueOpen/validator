package keeper

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/internal/blockstep"
	"github.com/TrueOpen/node/x/emission/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// A day that cannot be settled must not hold back the rewards of every later day,
// and must not be dropped either: its payees did their work. So the most it can pay
// is reserved, the bucket and the decay go on, and the settlement is tried again
// with the bucket the day found, until it succeeds. The day is then paid like any
// other, and what it did not need goes back into the bucket.
const (
	// closeAttempts is the number of failures after which a day is set aside. Other
	// failures of the day count too, which at worst sets it aside a little earlier.
	closeAttempts = 10
	// setAsideRetryBlocks is how often a day that was set aside is tried again.
	setAsideRetryBlocks = 1_000
)

// awaitsSettlement tells whether the amounts of a day that was set aside are still
// to be computed. Otherwise only their division failed.
func awaitsSettlement(record types.DayRecord) bool {
	return record.Status == types.DayStatus_DAY_STATUS_SET_ASIDE && record.ClosedHeight == 0
}

// setAsideAfterFailures sets the next day to close aside once it failed too often.
func (k Keeper) setAsideAfterFailures(ctx context.Context, day uint64, bucket types.BucketState) {
	if err := blockstep.Run(ctx, func(ctx context.Context) error {
		record, err := k.DayRecords.Get(ctx, day)
		if err != nil || record.FailedAttempts < closeAttempts {
			return err
		}
		if err := k.restartLimits(ctx); err != nil {
			return err
		}
		return k.setAside(ctx, record, bucket)
	}); err != nil {
		k.countFailure(ctx, ledgerFailure{day: day, step: "set the day aside"}, err)
	}
}

func (k Keeper) setAside(ctx context.Context, record types.DayRecord, bucket types.BucketState) error {
	// Both the pay and the floor top-up are largest for the largest flow.
	most, next, err := settle(record, bucket, math.MaxUint64, true)
	if err != nil {
		return err
	}
	found := bucket
	record.Status = types.DayStatus_DAY_STATUS_SET_ASIDE
	record.SetAside = &types.DaySetAside{
		Height: uint64(sdk.UnwrapSDKContext(ctx).BlockHeight()), Bucket: &found,
		Reserved: shared.NewAmount(most.Paid + most.ValidatorTopUp), Returned: zeroAmount,
	}
	// record.ValidatorFloor stays: the settlement reads a replaced floor from it.
	for _, field := range []struct {
		out   *shared.Amount
		value uint64
	}{
		{&record.SupplySideStandard, most.SupplyQuota}, {&record.BuilderSideStandard, most.BuilderQuota},
		{&record.WaterBefore, most.WaterBefore}, {&record.WaterAfter, most.WaterAfter},
		{&record.Overflow, most.Overflow}, {&record.OverflowBuilderAmount, most.OverflowBuilder},
		{&bucket.Water, next.Water}, {&bucket.SupplySideStandard, next.SupplyQuota},
		{&bucket.BuilderSideStandard, next.BuilderQuota}, {&bucket.ValidatorFloor, next.ValidatorFloor},
	} {
		*field.out = shared.NewAmount(field.value)
	}
	bucket.Day = record.Day
	if err := k.Bucket.Set(ctx, bucket); err != nil {
		return err
	}
	return k.storeSetAside(ctx, record)
}

// setAsideUndivided sets a day aside whose pools could not be added up over the
// payees too often. Its amounts left the bucket when it was settled.
func (k Keeper) setAsideUndivided(ctx context.Context) error {
	cursor, err := optional(ctx, k.RemainderCursor)
	if err != nil || cursor == nil {
		return err
	}
	record, err := k.DayRecords.Get(ctx, cursor.Day)
	if err != nil || record.FailedAttempts < closeAttempts {
		return err
	}
	if err := k.RemainderCursor.Remove(ctx); err != nil || record.SetAside != nil {
		return err
	}
	pay, err := shared.ParseAmount(record.Pay)
	if err != nil {
		return err
	}
	topUp, err := shared.ParseAmount(record.ValidatorTopUp)
	if err != nil {
		return err
	}
	record.Status = types.DayStatus_DAY_STATUS_SET_ASIDE
	record.SetAside = &types.DaySetAside{
		Height: uint64(sdk.UnwrapSDKContext(ctx).BlockHeight()), Reserved: shared.NewAmount(pay + topUp), Returned: zeroAmount,
	}
	return k.storeSetAside(ctx, record)
}

func (k Keeper) storeSetAside(ctx context.Context, record types.DayRecord) error {
	if err := k.DayRecords.Set(ctx, record.Day, record); err != nil {
		return err
	}
	if err := k.LateDays.Set(ctx, record.Day, types.RewardSweepState{Kind: maturitySweep, Day: record.Day}); err != nil {
		return err
	}
	sdk.UnwrapSDKContext(ctx).EventManager().EmitEvent(sdk.NewEvent(types.EventTypeDaySetAside,
		sdk.NewAttribute(types.AttributeKeyDay, strconv.FormatUint(record.Day, 10)),
		sdk.NewAttribute(sdk.AttributeKeyAmount, record.SetAside.Reserved.AtomicUnits)))
	return nil
}

// sumRemainderOrSetAside keeps a day whose sum fails from holding back the others.
func (k Keeper) sumRemainderOrSetAside(ctx context.Context) error {
	failure := blockstep.Run(ctx, k.sumRemainder)
	if failure == nil {
		return nil
	}
	k.onFailedStep(ctx, stepRemainder, failure)
	return k.setAsideUndivided(ctx)
}

// retrySetAside tries one day that was set aside again. It only runs in a block
// that has no day to close, since both use the cursors of the limits.
func (k Keeper) retrySetAside(ctx context.Context, gate modelGateFunc) error {
	var waiting []types.DayRecord
	if err := k.LateDays.Walk(ctx, nil, func(day uint64, _ types.RewardSweepState) (bool, error) {
		record, err := k.DayRecords.Get(ctx, day)
		if err == nil && record.Status == types.DayStatus_DAY_STATUS_SET_ASIDE {
			waiting = append(waiting, record)
		}
		return false, err
	}); err != nil || len(waiting) == 0 {
		return err
	}
	limited, started, err := k.limitedDay(ctx)
	if err != nil {
		return err
	}
	// The rows of a large day take several blocks, which follow each other.
	next := -1
	if started {
		next = slices.IndexFunc(waiting, func(record types.DayRecord) bool { return record.Day == limited && awaitsSettlement(record) })
	}
	if height := uint64(sdk.UnwrapSDKContext(ctx).BlockHeight()); next < 0 {
		if height%setAsideRetryBlocks != 0 {
			return nil
		}
		next = int(height / setAsideRetryBlocks % uint64(len(waiting)))
		// Later days were closed since, and what they used of the limits counts now.
		if err := k.restartLimits(ctx); err != nil {
			return err
		}
	}
	record := waiting[next]
	if !awaitsSettlement(record) {
		return k.RemainderCursor.Set(ctx, types.DayPayeeWeight{Day: record.Day})
	}
	if record.SetAside == nil || record.SetAside.Bucket == nil {
		return fmt.Errorf("day %d was set aside without its bucket", record.Day)
	}
	if failure := blockstep.Run(ctx, func(ctx context.Context) error {
		if err := k.limitAndSettle(ctx, record, *record.SetAside.Bucket, gate); err != nil {
			return err
		}
		if settled, err := k.DayRecords.Get(ctx, record.Day); err != nil || awaitsSettlement(settled) {
			return err
		}
		return k.restartLimits(ctx)
	}); failure != nil {
		k.countFailure(ctx, ledgerFailure{day: record.Day, step: stepClose}, failure)
		return k.restartLimits(ctx)
	}
	return nil
}

// returnReserve puts what a day did not need of its reserve into the bucket, as far
// as there is room. The rest is overflow of the day. It returns the bucket. A day whose
// amounts are computed keeps no more than those of its reserve: the rest went back then.
func (k Keeper) returnReserve(ctx context.Context, record *types.DayRecord, result *types.DayResult) (types.BucketState, error) {
	bucket, err := k.Bucket.Get(ctx)
	if err != nil {
		return bucket, err
	}
	var reserved, pay, topUp, before, overflow, waterAfter, water, quota uint64
	for _, field := range []struct {
		amount shared.Amount
		out    *uint64
	}{
		{record.SetAside.Reserved, &reserved}, {record.Pay, &pay}, {record.ValidatorTopUp, &topUp},
		{record.SetAside.Returned, &before}, {record.Overflow, &overflow}, {record.WaterAfter, &waterAfter},
		{bucket.Water, &water}, {bucket.SupplySideStandard, &quota},
	} {
		if *field.out, err = shared.ParseAmount(field.amount); err != nil {
			return bucket, err
		}
	}
	if !awaitsSettlement(*record) {
		reserved = pay + topUp
	}
	used := result.Paid + result.ValidatorTopUp
	if used > reserved {
		return bucket, fmt.Errorf("day %d needs %d of the %d reserved for it", record.Day, used, reserved)
	}
	params := record.Params.DailyParams()
	capacity := shared.SaturatingMulUint64(quota, params.BucketCapDays)
	returned := min(reserved-used, capacity-min(capacity, water))
	result.Overflow = overflow + reserved - used - returned
	result.OverflowBuilder, result.WaterAfter = params.OverflowBuilderPart(result.Overflow), waterAfter
	bucket.Water = shared.NewAmount(water + returned)
	aside := *record.SetAside
	aside.Returned = shared.NewAmount(before + returned)
	record.SetAside = &aside
	return bucket, nil
}

// publishLateDay ends the wait of a day that was set aside. Its rewards wait for as
// long from now on as those of any other day, so that they can still be forfeited.
func (k Keeper) publishLateDay(ctx context.Context, record *types.DayRecord) error {
	latest, _, err := k.latestDay(ctx)
	if err != nil {
		return err
	}
	record.Status, record.RunningDays = types.DayStatus_DAY_STATUS_PUBLISHED, latest.RunningDays
	return nil
}

// bucketOfDay is the bucket a day is settled with.
func (k Keeper) bucketOfDay(ctx context.Context, day uint64) (types.BucketState, error) {
	record, err := k.DayRecords.Get(ctx, day)
	if err != nil && !errors.Is(err, collections.ErrNotFound) {
		return types.BucketState{}, err
	}
	if err == nil && awaitsSettlement(record) && record.SetAside != nil && record.SetAside.Bucket != nil {
		return *record.SetAside.Bucket, nil
	}
	return k.Bucket.Get(ctx)
}

// oldestUnsettledDay is the first day whose settlement still reads its samples.
func (k Keeper) oldestUnsettledDay(ctx context.Context) (uint64, error) {
	bucket, err := k.Bucket.Get(ctx)
	if err != nil {
		return 0, err
	}
	oldest := bucket.Day + 1
	err = k.LateDays.Walk(ctx, nil, func(day uint64, _ types.RewardSweepState) (bool, error) {
		record, err := k.DayRecords.Get(ctx, day)
		if err != nil || !awaitsSettlement(record) {
			return false, err
		}
		oldest = min(oldest, day)
		return true, nil
	})
	return oldest, err
}

// matureLateDays does for the days that were set aside what matureRewards does for
// the others, which passed them by. The day before such a day is minted by then.
func (k Keeper) matureLateDays(ctx context.Context, budget *uint32) error {
	passed, err := k.sweepState(ctx, maturitySweep)
	if err != nil {
		return err
	}
	var states []types.RewardSweepState
	if err := k.LateDays.Walk(ctx, nil, func(day uint64, state types.RewardSweepState) (bool, error) {
		if day >= passed.Day {
			return true, nil
		}
		states = append(states, state)
		return false, nil
	}); err != nil {
		return err
	}
	for _, state := range states {
		if *budget == 0 {
			return nil
		}
		day, before := state.Day, state
		if err := blockstep.Run(ctx, func(ctx context.Context) error {
			record, err := k.DayRecords.Get(ctx, day)
			if err != nil {
				return err
			}
			done, err := k.matureDay(ctx, record, &state, budget)
			switch {
			case err != nil:
				return err
			case done:
				return k.LateDays.Remove(ctx, day)
			case state != before:
				return k.LateDays.Set(ctx, day, state)
			}
			return nil
		}); err != nil {
			k.countFailure(ctx, ledgerFailure{day: day, step: stepMature}, err)
		}
	}
	return nil
}

// rebuildLateDays lists the days that were set aside and are not expired. A day that
// was swept already is swept once more, which changes nothing.
func (s DayStore) rebuildLateDays(ctx context.Context, gs types.GenesisState) error {
	expired := uint64(0)
	for _, sweep := range gs.RewardSweeps {
		if sweep.Kind == expirySweep {
			expired = sweep.Day
		}
	}
	for _, record := range gs.DayRecords {
		if record.SetAside == nil || record.Day < expired {
			continue
		}
		if err := s.LateDays.Set(ctx, record.Day, types.RewardSweepState{Kind: maturitySweep, Day: record.Day}); err != nil {
			return err
		}
	}
	return nil
}
