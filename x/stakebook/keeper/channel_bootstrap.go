package keeper

import (
	"context"

	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/stakebook/types"
)

// ReplaceBootstrapByDeposit gives bootstrap funds back to the pool for a deposit
// of the holder's own coins and returns how much, at most deposited. It changes
// the bootstrap book only (slot, pool, history, event); the caller books the
// deposit and lowers the bootstrap field of its own stake row by the result.
//
// The bootstrap change brings the real method with this signature. Remove this
// file when the two are merged.
func (k Keeper) ReplaceBootstrapByDeposit(context.Context, sdk.AccAddress, uint32, uint64) (uint64, error) {
	return 0, types.ErrNotImplemented
}
