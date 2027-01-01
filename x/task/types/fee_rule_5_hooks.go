package types

import (
	"context"

	sdk "github.com/cosmos/cosmos-sdk/types"
)

// The interfaces below are what fee rule 5 needs from the other economic
// modules. x/task does not import them; the app binds adapters after injection
// with Keeper.SetEconHooks. A task never waits for one of them: see
// Keeper.runEconHook for what a failure does.

// ChannelQuotaKeeper is the channel quota of x/stakebook. Amounts are atomic
// units and day is the UTC day number, floor(unix seconds / 86400).
type ChannelQuotaKeeper interface {
	// ChannelFeeRates returns the total protocol fee rates inside and beyond the quota.
	ChannelFeeRates(ctx context.Context) (inQuotaBps, overQuotaBps uint32, err error)
	// ReserveQuota holds up to amount of the payer's channel quota of the day. It
	// returns an empty channel and zero for a payer without a channel.
	ReserveQuota(ctx context.Context, payer sdk.AccAddress, day, amount uint64) (channel string, reserved uint64, err error)
	// SettleOrderQuota replaces the reservation of an order by what it used. payer
	// and taskID are for the event only.
	SettleOrderQuota(ctx context.Context, payer string, taskID []byte, channel string, day, reserved, used uint64) error
	// ReleaseQuota gives a reservation back whole.
	ReleaseQuota(ctx context.Context, channel string, day, reserved uint64) error
}

// OrderCheckerFee is what one Checker was paid for auditing an order.
type OrderCheckerFee struct {
	Checker sdk.AccAddress
	Amount  uint64
}

// OrderFlow is what an order counts for in the day ledger of x/emission.
type OrderFlow struct {
	TaskID []byte
	// Day is the UTC day of the current block.
	Day uint64
	// RecordDay is the UTC day the order was recorded for dispatch.
	RecordDay      uint64
	ModelID        []byte
	ProfileVersion uint32
	Payer          sdk.AccAddress
	Gateway        sdk.AccAddress
	Worker         sdk.AccAddress
	// ComputeAmount is the part of the net compute amount that may earn emission,
	// and InferenceFee the Worker's part of it.
	ComputeAmount uint64
	InferenceFee  uint64
	CheckerFees   []OrderCheckerFee
	Basis         DispatchBasisKindV1
	// GatewayUnpaid is set when the gateway share of the order went to the
	// security fund: the gateway earns no emission with it either.
	GatewayUnpaid bool
}

// OrderLedgerKeeper is the day ledger of x/emission.
type OrderLedgerKeeper interface {
	// OnOrderFinal records a final order that paid its Worker or a Checker.
	OnOrderFinal(ctx context.Context, flow OrderFlow) error
	// RevokeOrderFlow takes back what OnOrderFinal recorded for the Worker and the
	// gateway of an order: flow has the day, the parties and the amounts of that
	// call, no CheckerFees, and the basis DRAWN. What was minted already is taken
	// from later rewards, and only from those of atFault, the party of flow that
	// was found to have cheated; the other party owes nothing. The caller revokes an order once; on an error
	// nothing may have been written and the caller tries again, except after an
	// error that wraps ErrFlowNotRevocable.
	RevokeOrderFlow(ctx context.Context, flow OrderFlow, atFault sdk.AccAddress) error
	// ForfeitDayReward takes the whole reward of one role that payee earned on day,
	// after payee was slashed for cheating: as a Checker, or else as a Worker. What is
	// minted already becomes a debt that the next rewards of payee pay.
	ForfeitDayReward(ctx context.Context, day uint64, payee sdk.AccAddress, checker bool) error
	// CreditValidatorCash books coins that already arrived in the
	// validator_cash_pool module account.
	CreditValidatorCash(ctx context.Context, amount uint64) error
}

// EmissionPolicyKeeper answers which orders may earn emission.
type EmissionPolicyKeeper interface {
	// WhitelistedSpec reports whether orders of the model profile may earn emission
	// today, and the standard_spec_hash of its entry. An order earns emission only
	// if the execution snapshot hash it was admitted with equals it.
	WhitelistedSpec(ctx context.Context, modelID []byte, profileVersion uint32) (standardSpecHash []byte, listed bool, err error)
	IsSubsidyPayer(ctx context.Context, payer sdk.AccAddress) (bool, error)
}

// OrderEmissionLimiter may be implemented by the EmissionPolicyKeeper. It
// returns the part of an order's compute amount that is within the per-order
// limit of its model. Without it no order is cut. It is called once for an order
// that earns emission otherwise, and may count the order as a sample for the
// limits of later days.
type OrderEmissionLimiter interface {
	LimitOrderAmount(ctx context.Context, payer sdk.AccAddress, modelID []byte, profileVersion uint32, priceBid, units, amount uint64) (counted uint64, err error)
}

// ReviewAuthorityKeeper refuses an address that must not hold the power to cancel or
// hold penalties, or to decide about frozen orders. The chain decides which addresses
// those are.
type ReviewAuthorityKeeper interface {
	CheckReviewAuthority(ctx context.Context, address string) error
	CheckSettlementReviewAuthority(ctx context.Context, address string) error
}

// GatewayStakeKeeper tells whether a gateway may record orders.
type GatewayStakeKeeper interface {
	GatewayMayDispatch(ctx context.Context, gateway sdk.AccAddress) (bool, error)
}
