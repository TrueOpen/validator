package types

import (
	"context"

	sdk "github.com/cosmos/cosmos-sdk/types"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	issuancetypes "github.com/TrueOpen/node/x/issuance/types"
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

// IssuanceKeeper creates coins for the members of the issuer's account. It checks the
// limits, the references and the pause itself; this module checks who asks, collects the
// approvals and waits.
type IssuanceKeeper interface {
	CheckMint(ctx context.Context, recipient string, amount uint64, depositReference string) error
	CheckRemint(ctx context.Context, burnSequence uint64) (amount uint64, err error)
	CheckResume(ctx context.Context) error
	CheckParams(ctx context.Context, expectedVersion uint64, params issuancetypes.IssuanceParamsV1) error
	// RemintWaits reports whether a remint of amount now would go above the limit of the
	// day. CheckMint refuses a mint that would.
	RemintWaits(ctx context.Context, amount uint64) (bool, error)

	MintFor(ctx context.Context, proposalID uint64, recipient string, amount uint64, depositReference string) error
	RemintFor(ctx context.Context, proposalID, burnSequence uint64) (recipient string, amount uint64, err error)
	ResumeFor(ctx context.Context, proposalID uint64, reason string) error
	SetParamsFor(ctx context.Context, proposalID, expectedVersion uint64, params issuancetypes.IssuanceParamsV1) error
	// PauseFor reports whether it changed anything.
	PauseFor(ctx context.Context, member, reason string) (changed bool, err error)
}

// PenaltyReviewer lets a custody account act as the cheat review authority of
// x/task, which may withdraw or freeze pending penalties and nothing else.
type PenaltyReviewer interface {
	ReviewPenaltiesFor(ctx context.Context, authority string, review CustodyReviewPenalties) error
}

// WorkerReviewer lets a custody account decide what becomes of a Worker and of its unpaid
// orders, as the settlement or the cheat review authority of x/task. That module checks
// that the account is the authority.
type WorkerReviewer interface {
	ResolveSettlementReviewFor(ctx context.Context, authority string, review CustodyResolveSettlementReview) error
	ResolveConvictionReviewFor(ctx context.Context, authority string, review CustodyResolveConvictionReview) error
	DismissFreezeCauseFor(ctx context.Context, authority string, cause CustodyDismissFreezeCause) error

	// SettlementCaseWorker and ConvictionCaseWorker return the Worker of a review case, and
	// ErrNotFound when there is no case of that kind.
	SettlementCaseWorker(ctx context.Context, caseID uint64) (worker string, err error)
	ConvictionCaseWorker(ctx context.Context, caseID uint64) (worker string, err error)
	// IsWorkerSigner reports whether address is the operator worker or its service address.
	IsWorkerSigner(ctx context.Context, worker, address string) (bool, error)
}
