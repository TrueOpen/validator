package app

import (
	"context"
	"errors"
	"fmt"

	"cosmossdk.io/core/address"
	sdk "github.com/cosmos/cosmos-sdk/types"

	custodykeeper "github.com/TrueOpen/node/x/custody/keeper"
	custodytypes "github.com/TrueOpen/node/x/custody/types"
	emissionkeeper "github.com/TrueOpen/node/x/emission/keeper"
	emissiontypes "github.com/TrueOpen/node/x/emission/types"
	shieldtypes "github.com/TrueOpen/node/x/shield/types"
	stakebookkeeper "github.com/TrueOpen/node/x/stakebook/keeper"
	taskkeeper "github.com/TrueOpen/node/x/task/keeper"
	tasktypes "github.com/TrueOpen/node/x/task/types"
)

// x/task and the economic modules do not import each other. The types below give
// fee rule 5 the stakebook and the emission ledger in the terms of x/task.

var _ tasktypes.GatewayStakeKeeper = stakebookkeeper.Keeper{}

// The account x/task pays the validators' part of a fee into has to be the one
// x/emission pays out of. With different names the key false appears twice, which
// does not compile.
var _ = map[bool]struct{}{false: {}, tasktypes.ValidatorCashPoolModuleName == emissiontypes.ValidatorCashModuleName: {}}

func (app *App) taskEconHooks() taskkeeper.EconHooks {
	codec := app.AuthKeeper.AddressCodec()
	return taskkeeper.EconHooks{
		Quota:   taskQuota{Keeper: app.StakebookKeeper, addresses: codec},
		Ledger:  taskLedger{app.EmissionKeeper},
		Policy:  taskEmissionPolicy{emission: app.EmissionKeeper, addresses: codec},
		Gateway: app.StakebookKeeper,
		Review:  reviewAuthority{app.CustodyKeeper},

		KeepsV1On:              shieldtypes.RequiresMainnetSafeguards,
		AllowsMaterialLockRule: allowsMaterialLockRule,
	}
}

// allowsMaterialLockRule applies the rule of a mainnet genesis to later changes too.
func allowsMaterialLockRule(chainID string, rule uint32) bool {
	return !shieldtypes.RequiresMainnetSafeguards(chainID) || materialLockReady && rule == tasktypes.MaterialLockRuleWorker
}

// reviewAuthority keeps the review of penalties with several people on a chain with
// real value, also after governance changes who holds it.
type reviewAuthority struct{ custody custodykeeper.Keeper }

var _ tasktypes.ReviewAuthorityKeeper = reviewAuthority{}

func (r reviewAuthority) CheckReviewAuthority(ctx context.Context, address string) error {
	return r.custody.CheckSeat(ctx, address, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_REVIEW_PENALTIES)
}

// taskQuota is the channel quota of x/stakebook.
type taskQuota struct {
	stakebookkeeper.Keeper
	addresses address.Codec
}

var _ tasktypes.ChannelQuotaKeeper = taskQuota{}

func (q taskQuota) ReserveQuota(ctx context.Context, payer sdk.AccAddress, day, amount uint64) (string, uint64, error) {
	text, err := q.addresses.BytesToString(payer)
	if err != nil {
		return "", 0, err
	}
	return q.Keeper.ReserveQuota(ctx, text, day, amount)
}

// taskLedger is the day ledger of x/emission.
type taskLedger struct{ emission emissionkeeper.Keeper }

var _ tasktypes.OrderLedgerKeeper = taskLedger{}

func (l taskLedger) CreditValidatorCash(ctx context.Context, amount uint64) error {
	return l.emission.CreditValidatorCash(ctx, amount)
}

func (l taskLedger) OnOrderFinal(ctx context.Context, flow tasktypes.OrderFlow) error {
	return l.emission.OnOrderFinal(ctx, emissionOrderFlow(flow))
}

// RevokeOrderFlow marks the errors that a later attempt cannot mend: the day has
// no record or its rewards expired, or the flow is not what was recorded.
func (l taskLedger) RevokeOrderFlow(ctx context.Context, flow tasktypes.OrderFlow, atFault sdk.AccAddress) error {
	err := l.emission.RevokeOrderFlow(ctx, emissionOrderFlow(flow), atFault)
	if errors.Is(err, emissiontypes.ErrDayNotFound) || errors.Is(err, emissiontypes.ErrInvalidRequest) {
		return fmt.Errorf("%w: %w", tasktypes.ErrFlowNotRevocable, err)
	}
	return err
}

func (l taskLedger) ForfeitDayReward(ctx context.Context, day uint64, payee sdk.AccAddress, checker bool) error {
	role := emissiontypes.RewardRole_REWARD_ROLE_INFERENCE
	if checker {
		role = emissiontypes.RewardRole_REWARD_ROLE_CHECKER
	}
	_, err := l.emission.ForfeitDayReward(ctx, day, payee, role)
	if errors.Is(err, emissiontypes.ErrDayMatured) {
		return nil
	}
	return err
}

func emissionOrderFlow(flow tasktypes.OrderFlow) emissiontypes.OrderFlow {
	converted := emissiontypes.OrderFlow{
		Day: flow.Day, RecordDay: flow.RecordDay, ModelID: flow.ModelID, ProfileVersion: flow.ProfileVersion,
		Payer: flow.Payer, Gateway: flow.Gateway, Worker: flow.Worker,
		ComputeAmount: flow.ComputeAmount, InferenceFee: flow.InferenceFee,
		// Both sides number the kinds alike; x/emission refuses an unknown one.
		Basis:         emissiontypes.DispatchBasis(flow.Basis),
		GatewayUnpaid: flow.GatewayUnpaid,
	}
	for _, fee := range flow.CheckerFees {
		converted.CheckerFees = append(converted.CheckerFees, emissiontypes.CheckerFee{Checker: fee.Checker, Amount: fee.Amount})
	}
	return converted
}

// taskEmissionPolicy answers from the lists and the order samples of x/emission.
type taskEmissionPolicy struct {
	emission  emissionkeeper.Keeper
	addresses address.Codec
}

// The second interface is optional for x/task: without this line a changed
// signature would switch the limit per order off.
var (
	_ tasktypes.EmissionPolicyKeeper = taskEmissionPolicy{}
	_ tasktypes.OrderEmissionLimiter = taskEmissionPolicy{}
)

func (p taskEmissionPolicy) LimitOrderAmount(ctx context.Context, payer sdk.AccAddress, modelID []byte, profileVersion uint32, priceBid, units, amount uint64) (uint64, error) {
	return p.emission.LimitOrder(ctx, emissiontypes.OrderSize{
		ModelID: modelID, ProfileVersion: profileVersion, Payer: payer, UnitPrice: priceBid, Units: units, Amount: amount,
	})
}

func (p taskEmissionPolicy) WhitelistedSpec(ctx context.Context, modelID []byte, profileVersion uint32) ([]byte, bool, error) {
	entry, found, err := p.emission.WhitelistEntryInForce(ctx, modelID, profileVersion)
	if err != nil || !found || entry.Status != emissiontypes.WhitelistStatus_WHITELIST_STATUS_ACTIVE {
		return nil, false, err
	}
	return entry.StandardSpecHash, true, nil
}

func (p taskEmissionPolicy) IsSubsidyPayer(ctx context.Context, payer sdk.AccAddress) (bool, error) {
	text, err := p.addresses.BytesToString(payer)
	if err != nil {
		return false, err
	}
	return p.emission.IsSubsidyPayer(ctx, text)
}
