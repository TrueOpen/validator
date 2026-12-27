package keeper

import (
	"context"
	"errors"
	"fmt"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/emission/types"
	"github.com/TrueOpen/node/x/shared/modulekit"
	shared "github.com/TrueOpen/node/x/shared/types"
)

const (
	secondsPerDay = uint64(86_400)
	// maxDaysOpenedPerBlock bounds the rows written after a long halt.
	maxDaysOpenedPerBlock = 1_000
	stepRemainder         = "sum day remainder"
)

var zeroAmount = shared.NewAmount(0)

// ledgerDay is the UTC day of the block. It is false for a block time before
// 1970, which only a chain without a real clock has.
func ledgerDay(ctx context.Context) (uint64, bool) {
	seconds := sdk.UnwrapSDKContext(ctx).BlockTime().Unix()
	if seconds < 0 {
		return 0, false
	}
	return uint64(seconds) / secondsPerDay, true
}

func dayStart(day uint64) uint64 { return shared.SaturatingMulUint64(day, secondsPerDay) }

// addToAmount adds value to a stored amount.
func addToAmount(amount *shared.Amount, value uint64) error {
	current, err := shared.ParseAmount(*amount)
	if err != nil {
		return err
	}
	sum, overflow := shared.CheckedAddUint64(current, value)
	if overflow {
		return fmt.Errorf("amount %d + %d overflows", current, value)
	}
	*amount = shared.NewAmount(sum)
	return nil
}

// closeDays runs at the start of every block, before anything of the block is
// recorded. The parts are isolated from each other, so a day that cannot be
// closed neither loses signatures nor keeps the current day from opening.
func (k Keeper) closeDays(ctx context.Context) error {
	return k.advanceDays(ctx, k.modelGate())
}

func (k Keeper) advanceDays(ctx context.Context, gate modelGateFunc) error {
	today, ok := ledgerDay(ctx)
	if !ok {
		return nil
	}
	modulekit.RunSteps(ctx, []modulekit.Step{
		{Name: "credit block signers", Run: k.creditBlockSigners},
		{Name: "open day", Run: func(ctx context.Context) error { return k.openDays(ctx, today) }},
		{Name: "open validator rows", Run: k.openValidatorRows},
		{Name: "close day", Run: func(ctx context.Context) error { return k.closeNextDay(ctx, today, gate) }},
		{Name: stepRemainder, Run: k.sumRemainder},
	}, k.onFailedStep)
	return nil
}

// GenesisDay is the UTC day the ledger starts on. It is an error, not zero, when
// the genesis file set none.
func (k Keeper) GenesisDay(ctx context.Context) (uint64, error) {
	bucket, err := k.Bucket.Get(ctx)
	if err != nil {
		return 0, err
	}
	if bucket.GenesisDay == 0 {
		return 0, types.ErrDayNotOpen.Wrap("the bucket has no genesis_day")
	}
	return bucket.GenesisDay, nil
}

// latestDay returns the record of the newest day, which is the only open one
// unless closing is behind.
func (k Keeper) latestDay(ctx context.Context) (record types.DayRecord, found bool, err error) {
	err = k.DayRecords.Walk(ctx, new(collections.Range[uint64]).Descending(), func(_ uint64, value types.DayRecord) (bool, error) {
		record, found = value, true
		return true, nil
	})
	return record, found, err
}

// openDay returns the record of the current day, which takes the flow.
func (k Keeper) openDay(ctx context.Context) (types.DayRecord, error) {
	today, ok := ledgerDay(ctx)
	if !ok {
		return types.DayRecord{}, types.ErrDayNotOpen
	}
	record, err := k.DayRecords.Get(ctx, today)
	if errors.Is(err, collections.ErrNotFound) {
		return record, types.ErrDayNotOpen.Wrapf("day %d", today)
	}
	if err != nil {
		return record, err
	}
	if record.Status != types.DayStatus_DAY_STATUS_OPEN {
		return record, types.ErrDayNotOpen.Wrapf("day %d", today)
	}
	return record, nil
}

// openDays writes the record of today, and of every day without a block since
// the newest one. Those days are then closed like any other, with no flow.
func (k Keeper) openDays(ctx context.Context, today uint64) error {
	if _, err := k.GenesisDay(ctx); err != nil {
		return err
	}
	bucket, err := k.Bucket.Get(ctx)
	if err != nil {
		return err
	}
	latest, found, err := k.latestDay(ctx)
	if err != nil {
		return err
	}
	next := bucket.Day + 1
	if found {
		next = latest.Day + 1
	}
	halted, err := k.blockAfterHalt(ctx)
	if err != nil {
		return err
	}
	if halted && found {
		if err := k.markHalted(ctx, latest.Day); err != nil {
			return err
		}
	}
	for opened := 0; next <= today && opened < maxDaysOpenedPerBlock; opened++ {
		if err := k.writeOpenDay(ctx, next, next == today); err != nil {
			return err
		}
		if next == today {
			if err := k.ValidatorRowsDue.Set(ctx, today); err != nil {
				return err
			}
		}
		next++
	}
	if next != today+1 {
		return nil // before the first day, or still behind
	}
	if halted {
		if err := k.markHalted(ctx, today); err != nil {
			return err
		}
	}
	return k.LastBlockTime.Set(ctx, uint64(sdk.UnwrapSDKContext(ctx).BlockTime().Unix()))
}

// writeOpenDay freezes the parameters of the day, the order quota of the hub included, after an accepted update that
// applies from it has taken over.
func (k Keeper) writeOpenDay(ctx context.Context, day uint64, hasBlock bool) error {
	floor := zeroAmount
	nextMeta, err := optional(ctx, k.NextParamsMeta)
	if err != nil {
		return err
	}
	if nextMeta != nil && nextMeta.EffectiveDay <= day {
		nextParams, err := k.NextParams.Get(ctx)
		if err != nil {
			return err
		}
		if err := k.Params.Set(ctx, nextParams); err != nil {
			return err
		}
		if err := k.ParamsMeta.Set(ctx, *nextMeta); err != nil {
			return err
		}
		nextFloor, err := optional(ctx, k.NextValidatorFloor)
		if err != nil {
			return err
		}
		if nextFloor != nil {
			floor = *nextFloor
		}
		if err := k.NextParams.Remove(ctx); err != nil {
			return err
		}
		if err := k.NextParamsMeta.Remove(ctx); err != nil {
			return err
		}
		if err := k.NextValidatorFloor.Remove(ctx); err != nil {
			return err
		}
	}
	params, err := k.Params.Get(ctx)
	if err != nil {
		return err
	}
	meta, err := k.ParamsMeta.Get(ctx)
	if err != nil {
		return err
	}
	record := types.DayRecord{
		Day: day, Status: types.DayStatus_DAY_STATUS_OPEN, ParamsVersion: meta.ParamsVersion, Params: params,
		SupplySideStandard: zeroAmount, BuilderSideStandard: zeroAmount,
		// A floor that governance replaced from this day on waits here until the
		// day is closed; the bucket still belongs to an earlier day. It is the
		// one amount an open day can hold.
		ValidatorFloor: floor,
		WaterBefore:    zeroAmount, QualifiedFlow: zeroAmount, Pay: zeroAmount,
		GpuAmount: zeroAmount, ValidatorAmount: zeroAmount, GatewayAmount: zeroAmount, ValidatorTopUp: zeroAmount,
		TeamAmount: zeroAmount, InvestorAmount: zeroAmount, FoundationAmount: zeroAmount,
		Overflow: zeroAmount, OverflowBuilderAmount: zeroAmount, WaterAfter: zeroAmount,
		ValidatorCashAmount: zeroAmount, RemainderCarried: zeroAmount,
	}
	if err := k.startClock(ctx, &record, hasBlock); err != nil {
		return err
	}
	if err := k.DayQuotaBps.Set(ctx, day, k.quotaBpsInForce(ctx)); err != nil {
		return err
	}
	return k.DayRecords.Set(ctx, day, record)
}
