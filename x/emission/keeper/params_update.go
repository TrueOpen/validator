package keeper

import (
	"context"

	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/emission/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	shieldtypes "github.com/TrueOpen/node/x/shield/types"
)

const (
	minRewardDelayDays = uint32(7)
	minClaimExpiryDays = uint32(30)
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
	// The delay has to outlast the checks that can still forfeit a reward, and
	// holders need time to claim.
	if req.Params.RewardDelayDays < minRewardDelayDays || req.Params.ClaimExpiryDays < minClaimExpiryDays {
		return nil, types.ErrInvalidParams.Wrapf("reward_delay_days must be at least %d and claim_expiry_days at least %d", minRewardDelayDays, minClaimExpiryDays)
	}
	if err := k.keepsOrderCap(ctx, req.Params); err != nil {
		return nil, err
	}
	if req.ValidatorFloor != nil {
		bucket, err := k.Bucket.Get(ctx)
		if err != nil {
			return nil, err
		}
		quota, err := shared.ParseAmount(bucket.SupplySideStandard)
		if err != nil {
			return nil, err
		}
		floor, err := shared.ParseAmount(*req.ValidatorFloor)
		if err != nil {
			return nil, types.ErrInvalidParams.Wrapf("validator_floor: %v", err)
		}
		// Zero marks "not replaced" in the record of an open day. One uto1
		// turns the floor off just as well. The relief valve does not bound the
		// floor, so more than a day's quota would drain the bucket.
		if floor == 0 || floor > quota {
			return nil, types.ErrInvalidParams.Wrapf("validator_floor must be in [1, %d], the quota of a day", quota)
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
	current, err := k.currentParams(ctx)
	if err != nil {
		return nil, err
	}
	if from := req.Params.MintedDayClawbackFromDay; from != 0 && from != current.MintedDayClawbackFromDay && from <= open.Day {
		return nil, types.ErrInvalidParams.Wrapf("minted_day_clawback_from_day must be after the open day %d", open.Day)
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

// keepsOrderCap refuses, on a chain with real value, an update that takes the limit
// of one order away. Another limit may replace it.
func (k Keeper) keepsOrderCap(ctx context.Context, next types.EmissionParamsV1) error {
	if !shieldtypes.RequiresMainnetSafeguards(sdk.UnwrapSDKContext(ctx).ChainID()) {
		return nil
	}
	params, err := k.Params.Get(ctx)
	if err != nil {
		return err
	}
	now, err := params.OrderCap()
	if err != nil {
		return err
	}
	if most, err := next.OrderCap(); err != nil || now != 0 && most == 0 {
		return types.ErrInvalidParams.Wrap("max_order_amount stays positive on this chain")
	}
	return nil
}
