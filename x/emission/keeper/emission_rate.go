package keeper

import (
	"context"
	"errors"

	"cosmossdk.io/collections"

	"github.com/TrueOpen/node/x/emission/types"
	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// setModelRate records the utilization and the emission rate of a model on a day that
// is being closed. flow is what the limits left of the day's flow. Without tiers the row
// stays as it is and the rate of the parameters applies.
//
// The larger of the day and the average of the last days counts: a busy day lowers the
// rate at once, and one quiet day does not raise it.
func (k Keeper) setModelRate(ctx context.Context, params types.EmissionParamsV1, row *types.DayModelFlow, flow uint64) error {
	if len(params.EmissionRateTiers) == 0 {
		return nil
	}
	key := modelKey(row.ModelId, row.ProfileVersion)
	// A model without a sample has no stake: its utilization is the largest one.
	sample, found, err := k.modelGateSample(ctx, row.Day, key)
	if err != nil {
		return err
	}
	stake := uint64(0)
	if found {
		if stake, err = shared.ParseAmount(sample.LowestPoolStake); err != nil {
			return err
		}
	}
	quotaBps, err := k.dayQuotaBps(ctx, row.Day)
	if err != nil {
		return err
	}
	row.UtilizationBps = types.UtilizationBps(flow, hubtypes.WorkerPeriodQuota(stake, quotaBps))

	previous, sum := uint32(0), uint64(row.UtilizationBps)
	days := max(1, uint64(params.EmissionRateAverageDays))
	// The day before is read for the rate even when the average does not need it.
	for back := uint64(1); back < max(days, 2) && back <= row.Day; back++ {
		before, err := k.DayModelFlows.Get(ctx, collections.Join(row.Day-back, key))
		if errors.Is(err, collections.ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		if previous == 0 {
			previous = before.EmissionRatePpm
		}
		if back < days {
			sum += uint64(before.UtilizationBps)
		}
	}
	average := uint32((sum + days - 1) / days)
	row.EmissionRatePpm = params.ModelEmissionRate(max(row.UtilizationBps, average), sample.LowestEntityCount, previous)
	return nil
}

// flowAtBaseRate is the flow that earns at the rate of the parameters what counted earns
// at the rate of its model.
func flowAtBaseRate(params types.EmissionParamsV1, row types.DayModelFlow, counted uint64) (uint64, error) {
	if row.EmissionRatePpm == 0 {
		return counted, nil
	}
	return types.ShareOf(counted, uint64(row.EmissionRatePpm), uint64(params.EmissionRatePpm))
}
