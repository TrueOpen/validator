package keeper

import (
	"context"
	"slices"

	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// maxBondFunders bounds the funders of one operator, and with it the addresses
// one node adds to the entity grouping.
const maxBondFunders = 4

// AddBondFunder records funder as a payer of the operator's bond. Nodes with a
// common funder count as one entity in the panel draw and in the rule that a
// whitelisted model needs several independent operators.
//
// THE CALLER MUST HOLD THE SIGNATURES OF BOTH ACCOUNTS. Either one alone could
// tie strangers together: an operator could name somebody else's funder, and a
// funder could attach itself to other people's nodes, so that honest nodes
// become one entity and the model stops. MsgRegisterBondFunder has both as
// signers, which the ante handler checks.
//
// A funder cannot be taken back while the bond lives, or a group could split
// itself at will. It ends when the operator has left. added is false, and nothing
// is written, for a funder already recorded.
func (k Keeper) AddBondFunder(ctx context.Context, operator, funder string) (funders []string, added bool, err error) {
	if _, err := k.requireEconomics(ctx); err != nil {
		return nil, false, err
	}
	_, operator, err = k.requireCanonicalAddress("operator_address", operator)
	if err != nil {
		return nil, false, err
	}
	raw, funder, err := k.requireCanonicalAddress("funder_address", funder)
	if err != nil {
		return nil, false, err
	}
	if funder == operator || k.accountKeeperIsModule(ctx, raw) {
		return nil, false, types.ErrInvalidServiceBond.Wrap("the funder must be another user account")
	}
	bond, exists, err := k.loadServiceBond(ctx, operator)
	if err != nil {
		return nil, false, err
	}
	if !exists || !types.IsCandidateEligibleBondStatus(bond.Status) {
		return nil, false, types.ErrServiceBondNotFound.Wrap(operator)
	}
	at, known := slices.BinarySearch(bond.BondFunderAddresses, funder)
	if known {
		return bond.BondFunderAddresses, false, nil
	}
	if len(bond.BondFunderAddresses) >= maxBondFunders {
		return nil, false, types.ErrLimitExceeded.Wrapf("a bond has at most %d funders", maxBondFunders)
	}
	bond.BondFunderAddresses = slices.Insert(slices.Clone(bond.BondFunderAddresses), at, funder)
	return bond.BondFunderAddresses, true, k.WriteServiceBondValue(ctx, types.NewServiceBondKey(operator), bond)
}

func (k Keeper) accountKeeperIsModule(ctx context.Context, address sdk.AccAddress) bool {
	account := k.authKeeper.GetAccount(ctx, address)
	_, module := account.(sdk.ModuleAccountI)
	return module
}

func (m *msgServer) RegisterBondFunder(ctx context.Context, req *types.MsgRegisterBondFunder) (*types.MsgRegisterBondFunderResponse, error) {
	funders, added, err := m.k.AddBondFunder(ctx, req.GetOperatorAddress(), req.GetFunderAddress())
	if err != nil {
		return nil, err
	}
	status := shared.MutationStatusV1_MUTATION_STATUS_V1_NOOP
	if added {
		status = shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED
		mustEmitHubEvent(ctx, &types.EventBondFunderRegistered{OperatorAddress: req.OperatorAddress, FunderAddress: req.FunderAddress})
	}
	return &types.MsgRegisterBondFunderResponse{BondFunderAddresses: funders, Status: status}, nil
}
