package keeper

import (
	"context"

	errorsmod "cosmossdk.io/errors"
	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

func (m msgServer) RegisterModelProfile(ctx context.Context, req *types.MsgRegisterModelProfile) (*types.MsgRegisterModelProfileResponse, error) {
	if req == nil {
		return nil, errorsmod.Wrap(types.ErrInvalidModel, "nil request")
	}
	proposerBytes, proposer, err := m.k.requireCanonicalAddress("proposer_address", req.ProposerAddress)
	if err != nil {
		return nil, err
	}
	if err := m.k.requireNotIsolatedOwner(ctx, proposerBytes, "model proposer"); err != nil {
		return nil, errorsmod.Wrap(types.ErrInvalidModel, err.Error())
	}
	if len(req.Profile.ModelId) != shared.Hash32KeySize {
		return nil, errorsmod.Wrap(types.ErrInvalidModel, "raw model_id is required")
	}
	params, err := m.k.Params.Get(ctx)
	if err != nil {
		return nil, err
	}
	minStake, err := modelRegistrationCoinAmount("min_stake", req.Profile.MinStake, params.Phase0.BusinessDenom)
	if err != nil {
		return nil, err
	}
	if minStake == 0 {
		return nil, errorsmod.Wrap(types.ErrInvalidModel, "min_stake amount must be positive")
	}
	fee, err := modelRegistrationCoinAmount("registration_fee", req.Profile.RegistrationFee, params.Phase0.BusinessDenom)
	if err != nil {
		return nil, err
	}
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	digest, _, err := types.ModelRegistrationDigest(sdkCtx.ChainID(), proposer, req.Profile)
	if err != nil {
		return nil, errorsmod.Wrap(types.ErrInvalidModel, err.Error())
	}
	// The min_stake-vs-service_bond_min_initial clamp deliberately lives inside
	// RegisterModelProfileState (past its receipt lookup), not here. Running it up
	// front makes the outcome of a replay depend on the *current* governance floor:
	// once service_bond_min_initial is raised above an already-accepted profile's
	// min_stake, resubmitting the identical Msg errors instead of returning the
	// receipt it was accepted with, so a rebroadcast becomes a hard failure and the
	// receipt stops being reachable. Idempotency has to be decided before any
	// current-parameter check; genuinely new registrations still hit the same clamp
	// one call deeper.
	cacheCtx, commit := sdkCtx.CacheContext()
	cache := sdk.WrapSDKContext(cacheCtx)
	_, profile, _, replay, err := m.k.RegisterModelProfileState(cache, proposer, req.Profile, digest, minStake, fee, sdkContextHeight(cacheCtx))
	if err != nil {
		return nil, errorsmod.Wrap(types.ErrInvalidModel, err.Error())
	}
	if replay {
		response := registrationResponse(profile, digest, true)
		// The deposit the first version paid; the row keeps it after a refund.
		if _, enabled, err := m.k.economicsParams(cache); err != nil {
			return nil, err
		} else if enabled {
			response.RegistrationDepositPaid = shared.NewAmount(0)
			if profile.ProfileVersion == 1 {
				model, err := m.k.GetModel(cache, profile.ModelId)
				if err != nil {
					return nil, err
				}
				if model.RegistrationDeposit.AtomicUnits != "" {
					response.RegistrationDepositPaid = model.RegistrationDeposit
				}
			}
		}
		return response, nil
	}
	// Checked after the replay answer, like the stake clamp: an accepted
	// registration stays reachable whatever the parameters are today.
	if err := m.k.requireAnchorTwoStepReady(cache, req.Profile.VerificationProfile.EvidenceSchema, sdkContextHeight(cacheCtx)); err != nil {
		return nil, errorsmod.Wrap(types.ErrInvalidModel, err.Error())
	}
	if err := m.requireV1MediaFreeProfile(cache, req.Profile.ModelId, req.Profile.TaskTypes); err != nil {
		return nil, errorsmod.Wrap(types.ErrInvalidModel, err.Error())
	}
	// A free registration moves nothing and is no treasury inflow.
	if fee != 0 {
		coins := sdk.NewCoins(sdk.NewCoin(params.Phase0.BusinessDenom, sdkmath.NewIntFromUint64(fee)))
		if err := m.k.bankKeeper.SendCoinsFromAccountToModule(cache, sdk.AccAddress(proposerBytes), types.TreasuryModuleName, coins); err != nil {
			return nil, errorsmod.Wrap(types.ErrInvalidModel, err.Error())
		}
		epochLength, err := m.k.epochLengthBlocks(cache)
		if err != nil {
			return nil, err
		}
		if err := m.k.addTreasuryInflow(cache, epochForHeight(profile.CreatedHeight, epochLength), fee, profile.CreatedHeight); err != nil {
			return nil, err
		}
	}
	// Below schema version 4 the response leaves the deposit out: its bytes are
	// part of the block results.
	response := registrationResponse(profile, digest, false)
	if _, enabled, err := m.k.economicsParams(cache); err != nil {
		return nil, err
	} else if enabled {
		var deposit uint64
		if profile.ProfileVersion == 1 {
			if deposit, err = m.k.takeModelRegistrationDeposit(cache, profile.ModelId, proposerBytes); err != nil {
				return nil, errorsmod.Wrap(types.ErrInvalidModel, err.Error())
			}
		}
		response.RegistrationDepositPaid = shared.NewAmount(deposit)
	}
	mustEmitHubEvent(cache, &types.EventModelProfileRegistered{
		ModelId: profile.ModelId, ProfileVersion: profile.ProfileVersion,
		ManifestHash: append([]byte(nil), profile.ManifestHash...), Proposer: proposer,
		RegistrationFeeAmount: shared.NewAmount(fee),
	})
	commit()
	return response, nil
}

func modelRegistrationCoinAmount(name string, coin sdk.Coin, businessDenom string) (uint64, error) {
	if !coin.IsValid() || coin.Denom != businessDenom || !coin.Amount.IsUint64() {
		return 0, errorsmod.Wrapf(types.ErrInvalidModel, "%s must be a valid business-denom Coin with a u64 amount", name)
	}
	return coin.Amount.Uint64(), nil
}

func registrationResponse(profile types.ProfileState, digest []byte, replay bool) *types.MsgRegisterModelProfileResponse {
	return &types.MsgRegisterModelProfileResponse{
		ModelId: profile.ModelId, ProfileVersion: profile.ProfileVersion,
		RegistrationDigest: append([]byte(nil), digest...),
		IdempotentReplay:   replay, RegisteredHeight: profile.CreatedHeight,
		RegistrationFeePaid: shared.NewAmount(profile.RegistrationFeePaid),
	}
}
