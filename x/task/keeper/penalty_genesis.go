package keeper

import (
	"context"
	"fmt"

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
	for _, row := range rows.MaterialPauses {
		worker, err := k.sessionAddressToStore("material pause worker_address", row.WorkerAddress)
		if err != nil {
			return err
		}
		if has, err := k.Penalty.MaterialPauses.Has(ctx, types.AddrKey(worker)); err != nil || has {
			return fmt.Errorf("duplicate material pause of %s: %w", row.WorkerAddress, err)
		}
		if err := k.setMaterialPause(ctx, types.AddrKey(worker), row); err != nil {
			return err
		}
	}
	return nil
}

func (k Keeper) initFaultPauses(ctx context.Context, rows *types.FaultPauseGenesisState) error {
	for _, row := range rows.GetPauses() {
		operator, err := k.sessionAddressToStore("fault pause operator_address", row.OperatorAddress)
		if err != nil {
			return err
		}
		if err := k.setFaultPause(ctx, collections.Join(types.AddrKey(operator), uint32(row.Kind)), types.FaultPauseState{}, row); err != nil {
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
	if rows.MaterialPauses, err = collectMapValues(ctx, k.Penalty.MaterialPauses); err != nil {
		return err
	}
	pauses, err := collectMapValues(ctx, k.Penalty.FaultPauses)
	if err != nil {
		return err
	}
	if len(pauses) != 0 {
		genesis.FaultPauses = &types.FaultPauseGenesisState{Pauses: pauses}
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
