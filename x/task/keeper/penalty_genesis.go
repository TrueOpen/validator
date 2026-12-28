package keeper

import (
	"context"

	"cosmossdk.io/collections"

	"github.com/TrueOpen/node/x/task/types"
)

// initPenaltyGenesis imports the rows of the penalty rules; types.GenesisState has
// checked them.
func (k Keeper) initPenaltyGenesis(ctx context.Context, rows *types.PenaltyRulesGenesisState) error {
	if rows == nil {
		return nil
	}
	for _, row := range rows.DayStartHeights {
		if err := setUnique(ctx, k.Penalty.DayStart, row.Day, row.Height, "day start height"); err != nil {
			return err
		}
	}
	for _, row := range rows.InferTimeoutPauses {
		worker, err := k.sessionAddressToStore("infer timeout worker_address", row.WorkerAddress)
		if err != nil {
			return err
		}
		if err := setUnique(ctx, k.Penalty.InferTimeouts, types.AddrKey(worker), row, "infer timeout pause"); err != nil {
			return err
		}
		if row.PausedUntilHeight != 0 {
			if err := k.Penalty.InferPauseDue.Set(ctx, collections.Join(row.PausedUntilHeight, types.AddrKey(worker))); err != nil {
				return err
			}
		}
	}
	for _, row := range rows.PenaltyHoldCounts {
		if err := setUnique(ctx, k.Penalty.ExpiredHolds, row.AuthorityAddress, row.ExpiredTotal, "expired penalty holds"); err != nil {
			return err
		}
	}
	return nil
}

func (k Keeper) exportPenaltyGenesis(ctx context.Context, genesis *types.GenesisState) error {
	var rows types.PenaltyRulesGenesisState
	if err := k.Penalty.DayStart.Walk(ctx, nil, func(day, height uint64) (bool, error) {
		rows.DayStartHeights = append(rows.DayStartHeights, types.DayStartHeightState{Day: day, Height: height})
		return false, nil
	}); err != nil {
		return err
	}
	var err error
	if rows.InferTimeoutPauses, err = collectMapValues(ctx, k.Penalty.InferTimeouts); err != nil {
		return err
	}
	if err := k.Penalty.ExpiredHolds.Walk(ctx, nil, func(authority string, total uint64) (bool, error) {
		rows.PenaltyHoldCounts = append(rows.PenaltyHoldCounts, types.PenaltyHoldCountState{AuthorityAddress: authority, ExpiredTotal: total})
		return false, nil
	}); err != nil {
		return err
	}
	if !rows.IsEmpty() {
		genesis.PenaltyRules = &rows
	}
	return nil
}
