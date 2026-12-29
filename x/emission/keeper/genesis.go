package keeper

import (
	"context"
	"errors"

	"cosmossdk.io/collections"

	"github.com/TrueOpen/node/x/emission/types"
)

func (k Keeper) InitGenesis(ctx context.Context, gs types.GenesisState) error {
	if err := gs.Validate(); err != nil {
		return err
	}
	if err := k.Params.Set(ctx, gs.Params); err != nil {
		return err
	}
	if err := k.ParamsMeta.Set(ctx, gs.ParamsMeta); err != nil {
		return err
	}
	if gs.NextParams != nil {
		if err := k.NextParams.Set(ctx, *gs.NextParams); err != nil {
			return err
		}
		if err := k.NextParamsMeta.Set(ctx, *gs.NextParamsMeta); err != nil {
			return err
		}
	}
	if gs.NextValidatorFloor != nil {
		if err := k.NextValidatorFloor.Set(ctx, *gs.NextValidatorFloor); err != nil {
			return err
		}
	}
	if err := k.MintLedger.Set(ctx, gs.MintLedger); err != nil {
		return err
	}
	if err := k.importDays(ctx, gs); err != nil {
		return err
	}
	if err := k.importRewards(ctx, gs); err != nil {
		return err
	}
	if err := k.importVesting(ctx, gs); err != nil {
		return err
	}
	if err := k.importEligibility(ctx, gs); err != nil {
		return err
	}
	if err := k.importRecordDays(ctx, gs); err != nil {
		return err
	}
	return k.importWhitelist(ctx, gs)
}

func (k Keeper) ExportGenesis(ctx context.Context) (*types.GenesisState, error) {
	gs := &types.GenesisState{}
	var err error
	if gs.Params, err = k.Params.Get(ctx); err != nil {
		return nil, err
	}
	if gs.ParamsMeta, err = k.ParamsMeta.Get(ctx); err != nil {
		return nil, err
	}
	if gs.NextParams, err = optional(ctx, k.NextParams); err != nil {
		return nil, err
	}
	if gs.NextParamsMeta, err = optional(ctx, k.NextParamsMeta); err != nil {
		return nil, err
	}
	if gs.NextValidatorFloor, err = optional(ctx, k.NextValidatorFloor); err != nil {
		return nil, err
	}
	if gs.MintLedger, err = k.MintLedger.Get(ctx); err != nil {
		return nil, err
	}
	if err := k.exportDays(ctx, gs); err != nil {
		return nil, err
	}
	if err := k.exportRewards(ctx, gs); err != nil {
		return nil, err
	}
	if err := k.exportVesting(ctx, gs); err != nil {
		return nil, err
	}
	if err := k.exportEligibility(ctx, gs); err != nil {
		return nil, err
	}
	if err := k.exportRecordDays(ctx, gs); err != nil {
		return nil, err
	}
	if err := k.exportWhitelist(ctx, gs); err != nil {
		return nil, err
	}
	return gs, nil
}

// optional reads an item that may be absent.
func optional[V any](ctx context.Context, item collections.Item[V]) (*V, error) {
	value, err := item.Get(ctx)
	if errors.Is(err, collections.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &value, nil
}
