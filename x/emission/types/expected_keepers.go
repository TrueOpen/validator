package types

import (
	"context"

	sdk "github.com/cosmos/cosmos-sdk/types"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
)

// AuthKeeper is what emission needs from x/auth.
type AuthKeeper interface {
	GetModuleAddress(moduleName string) sdk.AccAddress
}

// BankKeeper is the narrow issuer the application hands to emission. It has no
// general MintCoins: IssueNative can only create uto1 in the emission account.
type BankKeeper interface {
	IssueNative(ctx context.Context, amount uint64) error
	NativeSupply(ctx context.Context) (uint64, error)
	SendCoinsFromModuleToModule(ctx context.Context, senderModule, recipientModule string, amt sdk.Coins) error
	SendCoinsFromModuleToAccount(ctx context.Context, senderModule string, recipientAddr sdk.AccAddress, amt sdk.Coins) error
}

// HubKeeper is what emission reads from x/hub.
type HubKeeper interface {
	GetHubParams(ctx sdk.Context) hubtypes.HubParamsSnapshot
}

// StakebookKeeper is what emission needs from x/stakebook.
type StakebookKeeper interface {
	// ReplaceBootstrap turns up to amount of holder's matured reward, held by
	// sourceModule, into the holder's own stake while bootstrap funds are left,
	// and returns the part it used. day is the UTC day the reward was earned.
	// role is a stakebook StakeRole.
	ReplaceBootstrap(ctx context.Context, day uint64, sourceModule string, holder sdk.AccAddress, role uint32, amount uint64) (uint64, error)
}
