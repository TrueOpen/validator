package keeper

import (
	"context"

	"github.com/TrueOpen/node/x/hub/types"
)

// RefundModelRegistrationDeposit refuses every request: a registration costs a fee,
// which goes to the treasury and is not paid back.
func (m *msgServer) RefundModelRegistrationDeposit(ctx context.Context, _ *types.MsgRefundModelRegistrationDeposit) (*types.MsgRefundModelRegistrationDepositResponse, error) {
	if _, err := m.k.requireEconomics(ctx); err != nil {
		return nil, err
	}
	return nil, types.ErrModelDepositNotRefundable.Wrap("a registration takes no deposit")
}

// loadOwnModel returns the model when the signer is its proposer.
func (k Keeper) loadOwnModel(ctx context.Context, proposer string, modelID []byte) (types.ModelState, error) {
	if _, err := k.requireEconomics(ctx); err != nil {
		return types.ModelState{}, err
	}
	_, canonical, err := k.requireCanonicalAddress("proposer_address", proposer)
	if err != nil {
		return types.ModelState{}, err
	}
	model, exists, err := k.loadModel(ctx, modelID)
	if err != nil {
		return types.ModelState{}, types.ErrInvalidModel.Wrap(err.Error())
	}
	if !exists {
		return types.ModelState{}, types.ErrModelNotFound
	}
	if model.ProposerAddress != canonical {
		return types.ModelState{}, types.ErrInvalidSigner.Wrap("the signer did not register this model")
	}
	return model, nil
}
