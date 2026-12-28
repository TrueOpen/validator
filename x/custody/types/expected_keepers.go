package types

import (
	"context"

	sdk "github.com/cosmos/cosmos-sdk/types"

	emissiontypes "github.com/TrueOpen/node/x/emission/types"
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

// EmissionKeeper lets a custody account act on a vesting grant it holds.
type EmissionKeeper interface {
	ClaimVestedFor(ctx context.Context, beneficiary sdk.AccAddress, grantID uint64) (uint64, error)
	ProposeBeneficiaryFor(ctx context.Context, beneficiary sdk.AccAddress, grantID uint64, next sdk.AccAddress) error
	AcceptBeneficiaryFor(ctx context.Context, next sdk.AccAddress, grantID uint64) error
}

// StakebookKeeper lets a custody account act as the bootstrap operator. role
// is a stakebook StakeRole.
type StakebookKeeper interface {
	AllocateBootstrapFor(ctx context.Context, operator, holder sdk.AccAddress, role uint32, amount, expiryDay uint64, verifiedCards uint32) error
	RecallBootstrapFor(ctx context.Context, operator, holder sdk.AccAddress, role uint32, amount uint64) error
}

// BootstrapReader is the part of x/stakebook that tells how much a slot holds. A
// recall may succeed and still leave the funds where open work needs them, so
// only the difference says what came back.
type BootstrapReader interface {
	BootstrapOf(ctx context.Context, holder sdk.AccAddress, role uint32) (uint64, error)
}

// BuilderPayeeKeeper lets a custody account act on the daily builder emission it
// is paid.
type BuilderPayeeKeeper interface {
	ProposeBuilderPayeeFor(ctx context.Context, payee sdk.AccAddress, category emissiontypes.BuilderCategory, next sdk.AccAddress) error
	AcceptBuilderPayeeFor(ctx context.Context, next sdk.AccAddress, category emissiontypes.BuilderCategory) error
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
