package keeper

import (
	"context"

	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/emission/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// UpdateEmissionParams accepts an update that applies from the next UTC day. It
// is taken over when that day opens. Only one can wait: the version after the
// current one is taken by it, and dropping an accepted proposal silently would
// be worse than refusing the second.
func (m *msgServer) UpdateEmissionParams(ctx context.Context, req *types.MsgUpdateEmissionParams) (*types.MsgUpdateEmissionParamsResponse, error) {
	k := m.k
	if !k.Enabled(ctx) {
		return nil, types.ErrDisabled
	}
	if err := k.checkLedgerAuthority(req.Authority); err != nil {
		return nil, err
	}
	if err := req.Params.Validate(); err != nil {
		return nil, types.ErrInvalidParams.Wrap(err.Error())
	}
	if req.ValidatorFloor != nil {
		floor, err := shared.ParseAmount(*req.ValidatorFloor)
		if err != nil {
			return nil, types.ErrInvalidParams.Wrapf("validator_floor: %v", err)
		}
		// Zero marks "not replaced" in the record of an open day. One uto1
		// turns the floor off just as well.
		if floor == 0 || floor > types.MaxSupplySideMint {
			return nil, types.ErrInvalidParams.Wrapf("validator_floor must be in [1, %d]", types.MaxSupplySideMint)
		}
	}
	meta, err := k.ParamsMeta.Get(ctx)
	if err != nil {
		return nil, err
	}
	if req.ExpectedVersion != meta.ParamsVersion {
		return nil, types.ErrVersionMismatch.Wrapf("expected %d, current %d", req.ExpectedVersion, meta.ParamsVersion)
	}
	if pending, err := k.NextParams.Has(ctx); err != nil {
		return nil, err
	} else if pending {
		return nil, types.ErrParamsPending
	}
	open, err := k.openDay(ctx)
	if err != nil {
		return nil, err
	}
	next := types.EmissionParamsMetaState{
		ParamsVersion: meta.ParamsVersion + 1, UpdatedHeight: uint64(sdk.UnwrapSDKContext(ctx).BlockHeight()), EffectiveDay: open.Day + 1,
	}
	if err := k.NextParams.Set(ctx, req.Params); err != nil {
		return nil, err
	}
	if err := k.NextParamsMeta.Set(ctx, next); err != nil {
		return nil, err
	}
	if req.ValidatorFloor != nil {
		if err := k.NextValidatorFloor.Set(ctx, *req.ValidatorFloor); err != nil {
			return nil, err
		}
	}
	if err := sdk.UnwrapSDKContext(ctx).EventManager().EmitTypedEvent(&types.EventEmissionParamsUpdated{
		OldVersion: meta.ParamsVersion, NewVersion: next.ParamsVersion, EffectiveDay: next.EffectiveDay,
	}); err != nil {
		return nil, err
	}
	return &types.MsgUpdateEmissionParamsResponse{
		NewVersion: next.ParamsVersion, EffectiveDay: next.EffectiveDay, Status: shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED,
	}, nil
}
