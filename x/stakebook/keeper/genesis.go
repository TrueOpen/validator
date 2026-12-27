package keeper

import (
	"context"

	"github.com/TrueOpen/node/x/stakebook/types"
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
	if err := k.NextUnbondingID.Set(ctx, gs.NextUnbondingId); err != nil {
		return err
	}
	if err := k.importChannels(ctx, gs); err != nil {
		return err
	}
	if err := k.importBootstrap(ctx, gs); err != nil {
		return err
	}
	if err := k.importOperators(ctx, gs); err != nil {
		return err
	}
	return k.importVoting(ctx, gs)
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
	if gs.NextUnbondingId, err = k.NextUnbondingID.Get(ctx); err != nil {
		return nil, err
	}
	if err := k.exportChannels(ctx, gs); err != nil {
		return nil, err
	}
	if err := k.exportBootstrap(ctx, gs); err != nil {
		return nil, err
	}
	if err := k.exportOperators(ctx, gs); err != nil {
		return nil, err
	}
	if err := k.exportVoting(ctx, gs); err != nil {
		return nil, err
	}
	return gs, nil
}
