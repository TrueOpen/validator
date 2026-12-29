package types

import (
	"context"

	sdk "github.com/cosmos/cosmos-sdk/types"
)

// BootstrapRoleGPU is stakebook.v1.StakeRole GPU: the role under which the
// bootstrap funds of a service bond are booked. Hub cannot import the stakebook
// types, which import these.
const BootstrapRoleGPU = uint32(1)

// BootstrapFunds is the stakebook side of a service bond: the bootstrap funds
// the protocol put behind a node. They never enter ServiceBondState.
type BootstrapFunds interface {
	// BootstrapOf is the amount a slash can reach and accepted work counts on.
	BootstrapOf(ctx context.Context, holder sdk.AccAddress, role uint32) (uint64, error)
	// UsableBootstrapOf is the amount that may back new work.
	UsableBootstrapOf(ctx context.Context, holder sdk.AccAddress, role uint32) (uint64, error)
	// UsableBootstrapEnd is the first UNIX second of block time at which
	// UsableBootstrapOf is 0 because the slot has run out; 0 when it is 0 already.
	UsableBootstrapEnd(ctx context.Context, holder sdk.AccAddress, role uint32) (uint64, error)
	// SlashBootstrap freezes up to amount in the bootstrap pool and returns the
	// frozen part. blacklist bars the holder and takes every slot back.
	SlashBootstrap(ctx context.Context, holder sdk.AccAddress, role uint32, amount uint64, blacklist bool) (uint64, error)
	// ReplaceBootstrapByDeposit returns bootstrap funds to the pool for a deposit of
	// the holder's own coins, one for one, and returns how much.
	ReplaceBootstrapByDeposit(ctx context.Context, holder sdk.AccAddress, role uint32, deposited uint64) (uint64, error)
}

// ServiceBondObserver is told the active real bond of an operator after every
// change of it. Voting power follows it, so bootstrap funds are never included.
type ServiceBondObserver interface {
	OnServiceBondChanged(ctx context.Context, operator sdk.AccAddress, activeBond uint64) error
}

// GenesisDayReader returns the UTC day (UNIX seconds / 86400) of genesis, from
// which treasury spend years are counted.
type GenesisDayReader interface {
	GenesisDay(ctx context.Context) (uint64, error)
}
