package keeper

import (
	"context"

	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/stakebook/types"
)

// The gateway and validator half of the shared stake messages. The channel
// messages check the switch, the address and the amount before they call in.

// depositOperatorStake takes the coins, books them for a VALIDATOR or GATEWAY
// and emits EventRealStakeDeposited.
func (k Keeper) depositOperatorStake(context.Context, sdk.AccAddress, types.StakeRole, uint64) (*types.MsgDepositRealStakeResponse, error) {
	return nil, types.ErrNotImplemented
}

// requestOperatorUnbond makes one unbonding entry with an id from
// takeUnbondingID. The caller emits EventUnbondRequested.
func (k Keeper) requestOperatorUnbond(context.Context, sdk.AccAddress, types.StakeRole, uint64) (id, matureTime uint64, err error) {
	return 0, 0, types.ErrNotImplemented
}

// withdrawOperatorUnbonded removes the owner's matured gateway, validator and
// delegation entries and returns their sum. It moves no coins and emits no
// event; the caller pays everything in one transfer. Entries that must wait,
// such as those of a gateway with unfinished orders, are left out and are no
// error.
func (k Keeper) withdrawOperatorUnbonded(context.Context, sdk.AccAddress) (amount uint64, entries uint32, err error) {
	return 0, 0, types.ErrNotImplemented
}

// addOperatorPositions appends the address's gateway and validator stakes and
// adds its delegations and their unbonding to the totals.
func (k Keeper) addOperatorPositions(context.Context, string, *types.QueryPositionsResponse) error {
	return nil
}
