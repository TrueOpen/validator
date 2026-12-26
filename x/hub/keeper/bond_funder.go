package keeper

import (
	"context"
	"slices"

	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/hub/types"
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
// become one entity and the model stops. No message calls this yet: hub.v1 has
// none that both accounts sign.
//
// A funder cannot be taken back while the bond lives, or a group could split
// itself at will. It ends when the operator has left.
func (k Keeper) AddBondFunder(ctx context.Context, operator, funder string) error {
	if _, err := k.requireEconomics(ctx); err != nil {
		return err
	}
	_, operator, err := k.requireCanonicalAddress("operator_address", operator)
	if err != nil {
		return err
	}
	raw, funder, err := k.requireCanonicalAddress("funder_address", funder)
	if err != nil {
		return err
	}
	if funder == operator || k.accountKeeperIsModule(ctx, raw) {
		return types.ErrInvalidServiceBond.Wrap("the funder must be another user account")
	}
	bond, exists, err := k.loadServiceBond(ctx, operator)
	if err != nil {
		return err
	}
	if !exists || !types.IsCandidateEligibleBondStatus(bond.Status) {
		return types.ErrServiceBondNotFound.Wrap(operator)
	}
	at, known := slices.BinarySearch(bond.BondFunderAddresses, funder)
	if known {
		return nil
	}
	if len(bond.BondFunderAddresses) >= maxBondFunders {
		return types.ErrLimitExceeded.Wrapf("a bond has at most %d funders", maxBondFunders)
	}
	bond.BondFunderAddresses = slices.Insert(slices.Clone(bond.BondFunderAddresses), at, funder)
	return k.WriteServiceBondValue(ctx, types.NewServiceBondKey(operator), bond)
}

func (k Keeper) accountKeeperIsModule(ctx context.Context, address sdk.AccAddress) bool {
	account := k.authKeeper.GetAccount(ctx, address)
	_, module := account.(sdk.ModuleAccountI)
	return module
}
