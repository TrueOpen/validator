package keeper

import (
	"context"
	"fmt"

	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"

	"github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// Registration deposits sit in the Hub module account, apart from the treasury:
// the protocol owes them back and cannot spend them.

// takeModelRegistrationDeposit charges the deposit of a newly registered model
// and returns the amount, zero when none is set.
func (k Keeper) takeModelRegistrationDeposit(ctx context.Context, modelID []byte, proposer sdk.AccAddress) (uint64, error) {
	economics, enabled, err := k.economicsParams(ctx)
	if err != nil || !enabled {
		return 0, err
	}
	amount, err := shared.ParseAmount(economics.ModelRegistrationDeposit)
	if err != nil || amount == 0 {
		return 0, err
	}
	model, err := k.GetModel(ctx, modelID)
	if err != nil {
		return 0, err
	}
	coins, err := k.hubCoins(ctx, amount)
	if err != nil {
		return 0, err
	}
	if err := k.bankKeeper.SendCoinsFromAccountToModule(ctx, proposer, types.ModuleName, coins); err != nil {
		return 0, fmt.Errorf("model registration deposit: %w", err)
	}
	model.RegistrationDeposit = shared.NewAmount(amount)
	model.RegistrationDepositStatus = types.ModelRegistrationDepositStatus_MODEL_REGISTRATION_DEPOSIT_STATUS_HELD
	return amount, k.setModelState(ctx, model)
}

func (m *msgServer) RefundModelRegistrationDeposit(ctx context.Context, req *types.MsgRefundModelRegistrationDeposit) (*types.MsgRefundModelRegistrationDepositResponse, error) {
	economics, proposer, model, err := m.k.loadOwnModel(ctx, req.GetProposerAddress(), req.GetModelId())
	if err != nil {
		return nil, err
	}
	if model.RegistrationDepositStatus != types.ModelRegistrationDepositStatus_MODEL_REGISTRATION_DEPOSIT_STATUS_HELD {
		return nil, types.ErrModelDepositNotRefundable.Wrap("the model has no deposit left to refund")
	}
	if model.Status != types.ModelStatusActive && model.Status != types.ModelStatusDelisted {
		return nil, types.ErrModelDepositNotRefundable.Wrapf("the model is %s, not ACTIVE or DELISTED", model.Status)
	}
	refundable, err := checkedAdd(model.StatusSinceTime, economics.ModelDepositHoldSeconds)
	if err != nil || blockSeconds(ctx) < refundable {
		return nil, types.ErrModelDepositNotRefundable.Wrapf("the deposit is refundable from UNIX time %d", refundable)
	}
	amount, err := shared.ParseAmount(model.RegistrationDeposit)
	if err != nil || amount == 0 {
		return nil, types.ErrInvariantBroken.Wrap("a held registration deposit has no amount")
	}
	cacheCtx, commit := sdk.UnwrapSDKContext(ctx).CacheContext()
	cache := sdk.WrapSDKContext(cacheCtx)
	model.RegistrationDepositStatus = types.ModelRegistrationDepositStatus_MODEL_REGISTRATION_DEPOSIT_STATUS_REFUNDED
	if err := m.k.setModelState(cache, model); err != nil {
		return nil, err
	}
	if err := m.k.sendModuleToAccount(cache, types.ModuleName, proposer, amount); err != nil {
		return nil, err
	}
	mustEmitHubEvent(cache, &types.EventModelRegistrationDepositRefunded{
		ModelId: model.ModelId, ProposerAddress: model.ProposerAddress, Amount: shared.NewAmount(amount),
	})
	commit()
	return &types.MsgRefundModelRegistrationDepositResponse{
		Amount: shared.NewAmount(amount), Status: shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED,
	}, nil
}

// loadOwnModel returns the model when the signer is its proposer.
func (k Keeper) loadOwnModel(ctx context.Context, proposer string, modelID []byte) (types.EconomicsParamsV1, sdk.AccAddress, types.ModelState, error) {
	economics, err := k.requireEconomics(ctx)
	if err != nil {
		return types.EconomicsParamsV1{}, nil, types.ModelState{}, err
	}
	raw, canonical, err := k.requireCanonicalAddress("proposer_address", proposer)
	if err != nil {
		return types.EconomicsParamsV1{}, nil, types.ModelState{}, err
	}
	model, exists, err := k.loadModel(ctx, modelID)
	if err != nil {
		return types.EconomicsParamsV1{}, nil, types.ModelState{}, types.ErrInvalidModel.Wrap(err.Error())
	}
	if !exists {
		return types.EconomicsParamsV1{}, nil, types.ModelState{}, types.ErrModelNotFound
	}
	if model.ProposerAddress != canonical {
		return types.EconomicsParamsV1{}, nil, types.ModelState{}, types.ErrInvalidSigner.Wrap("the signer did not register this model")
	}
	return economics, sdk.AccAddress(raw), model, nil
}

// EnsureModelDepositInvariant checks that the Hub account covers every deposit
// it still owes. A gift to the account is no fault.
func (k Keeper) EnsureModelDepositInvariant(ctx context.Context) error {
	params, err := k.Params.Get(ctx)
	if err != nil || !params.EconomicsEnabled() {
		return err
	}
	iter, err := k.Model.Iterate(ctx, nil)
	if err != nil {
		return err
	}
	defer iter.Close()
	var owed uint64
	for ; iter.Valid(); iter.Next() {
		model, err := iter.Value()
		if err != nil {
			return err
		}
		if model.RegistrationDepositStatus != types.ModelRegistrationDepositStatus_MODEL_REGISTRATION_DEPOSIT_STATUS_HELD {
			continue
		}
		amount, err := shared.ParseAmount(model.RegistrationDeposit)
		if err != nil {
			return err
		}
		if owed, err = checkedAdd(owed, amount); err != nil {
			return err
		}
	}
	balance := k.bankKeeper.GetBalance(ctx, authtypes.NewModuleAddress(types.ModuleName), params.Phase0.BusinessDenom)
	if owed != 0 && (balance.Amount.IsNil() || balance.Amount.IsUint64() && balance.Amount.Uint64() < owed) {
		return fmt.Errorf("hub account holds %s, below the %d owed in model registration deposits", balance.Amount, owed)
	}
	return nil
}
