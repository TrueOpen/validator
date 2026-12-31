package types

import (
	"context"

	sdk "github.com/cosmos/cosmos-sdk/types"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
)

// BankKeeper is what issuance needs from x/bank.
type BankKeeper interface {
	MintCoins(ctx context.Context, moduleName string, amt sdk.Coins) error
	BurnCoins(ctx context.Context, moduleName string, amt sdk.Coins) error
	SendCoinsFromModuleToAccount(ctx context.Context, senderModule string, recipientAddr sdk.AccAddress, amt sdk.Coins) error
	SendCoinsFromModuleToModule(ctx context.Context, senderModule, recipientModule string, amt sdk.Coins) error
	SendCoinsFromAccountToModule(ctx context.Context, senderAddr sdk.AccAddress, recipientModule string, amt sdk.Coins) error
	GetSupply(ctx context.Context, denom string) sdk.Coin
	BlockedAddr(addr sdk.AccAddress) bool
}

// HubKeeper is what issuance needs from x/hub.
type HubKeeper interface {
	GetHubParams(ctx sdk.Context) hubtypes.HubParamsSnapshot
	// HasBridgeRoute reports whether a bridge creates and destroys the business denom.
	HasBridgeRoute(ctx context.Context) (bool, error)
	// CreditTreasuryMint enters coins minted to the treasury account in the books of it.
	CreditTreasuryMint(ctx context.Context, amount uint64) error
}
