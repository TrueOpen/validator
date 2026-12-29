package types

import (
	"context"

	sdk "github.com/cosmos/cosmos-sdk/types"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	timelocktypes "github.com/TrueOpen/node/x/timelock/types"
)

// BankKeeper is what custody needs from x/bank.
type BankKeeper interface {
	SendCoins(ctx context.Context, fromAddr, toAddr sdk.AccAddress, amt sdk.Coins) error
	GetBalance(ctx context.Context, addr sdk.AccAddress, denom string) sdk.Coin
	BlockedAddr(addr sdk.AccAddress) bool
}

// AccountKeeper opens the accounts of new signers in x/auth.
type AccountKeeper interface {
	HasAccount(ctx context.Context, addr sdk.AccAddress) bool
	NewAccountWithAddress(ctx context.Context, addr sdk.AccAddress) sdk.AccountI
	SetAccount(ctx context.Context, acc sdk.AccountI)
}

// HubKeeper is what custody reads from x/hub.
type HubKeeper interface {
	GetHubParams(ctx sdk.Context) hubtypes.HubParamsSnapshot
}

// TimelockKeeper lets a custody account act as the timelock's canceller, which also
// refuses emergency upgrades, take that seat when governance named it, or propose and
// take back an emergency upgrade as the foundation.
type TimelockKeeper interface {
	CancelTimelockedFor(ctx context.Context, canceller string, operationID uint64, reason string) error
	AcceptCancellerFor(ctx context.Context, address string) error
	ProposeEmergencyFor(ctx context.Context, foundation string, content timelocktypes.EmergencyUpgradeContentV1) error
	WithdrawEmergencyFor(ctx context.Context, foundation string, id uint64, reason string) error
	VetoEmergencyFor(ctx context.Context, canceller string, id uint64, reason string) error
	// CheckEmergencyOpen fails unless id is the emergency upgrade that is open.
	CheckEmergencyOpen(ctx context.Context, id uint64) error
}

// PenaltyReviewer lets a custody account act as the cheat review authority of
// x/task, which may withdraw or freeze pending penalties and nothing else.
type PenaltyReviewer interface {
	ReviewPenaltiesFor(ctx context.Context, authority string, review CustodyReviewPenalties) error
}
