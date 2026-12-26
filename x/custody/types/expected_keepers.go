package types

import (
	"context"

	sdk "github.com/cosmos/cosmos-sdk/types"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
)

// BankKeeper is what custody needs from x/bank.
type BankKeeper interface {
	SendCoins(ctx context.Context, fromAddr, toAddr sdk.AccAddress, amt sdk.Coins) error
	GetBalance(ctx context.Context, addr sdk.AccAddress, denom string) sdk.Coin
	BlockedAddr(addr sdk.AccAddress) bool
}

// HubKeeper is what custody reads from x/hub.
type HubKeeper interface {
	GetHubParams(ctx sdk.Context) hubtypes.HubParamsSnapshot
}

// EmissionKeeper lets a custody account act on a vesting grant it holds.
type EmissionKeeper interface {
	ClaimVestedFor(ctx context.Context, beneficiary sdk.AccAddress, grantID uint64) (uint64, error)
	ProposeBeneficiaryFor(ctx context.Context, beneficiary sdk.AccAddress, grantID uint64, next sdk.AccAddress) error
	AcceptBeneficiaryFor(ctx context.Context, next sdk.AccAddress, grantID uint64) error
}

// StakebookKeeper lets a custody account act as the bootstrap operator. role
// is a stakebook StakeRole.
type StakebookKeeper interface {
	AllocateBootstrapFor(ctx context.Context, operator, holder sdk.AccAddress, role uint32, amount, expiryDay uint64) error
	RecallBootstrapFor(ctx context.Context, operator, holder sdk.AccAddress, role uint32, amount uint64) error
}
