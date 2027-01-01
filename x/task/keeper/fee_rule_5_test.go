package keeper

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"time"

	storetypes "cosmossdk.io/store/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// errStoreFault stands for the error the store panics with when it cannot be read.
var errStoreFault = errors.New("store read failed")

// econStub plays x/stakebook and x/emission.
type econStub struct {
	in, over    uint32
	channel     string
	available   uint64
	spec        []byte // standard_spec_hash of the whitelist entry
	notListed   bool
	subsidy     bool
	limit       uint64
	refuseGate  bool
	fail        map[string]string // method -> "error", "panic" or "gas"
	calls       []string
	flows       []types.OrderFlow
	revoked     []types.OrderFlow
	atFault     sdk.AccAddress
	forfeited   []string
	booked      uint64
	used, freed uint64
	payer       sdk.AccAddress
}

func (s *econStub) call(name string) error {
	s.calls = append(s.calls, name)
	switch s.fail[name] {
	case "error":
		return fmt.Errorf("%s failed", name)
	case "panic":
		panic(name + " panicked")
	case "store":
		panic(errStoreFault)
	case "gas":
		panic(storetypes.ErrorOutOfGas{Descriptor: name})
	}
	return nil
}

func (s *econStub) ChannelFeeRates(context.Context) (uint32, uint32, error) {
	return s.in, s.over, s.call("ChannelFeeRates")
}
func (s *econStub) ReserveQuota(_ context.Context, payer sdk.AccAddress, _, amount uint64) (string, uint64, error) {
	s.payer = payer
	if err := s.call("ReserveQuota"); err != nil {
		return s.channel, amount, err
	}
	if s.channel == "" {
		return "", 0, nil
	}
	return s.channel, min(s.available, amount), nil
}
func (s *econStub) SettleOrderQuota(_ context.Context, _ string, _ []byte, _ string, _, _, used uint64) error {
	s.used += used
	return s.call("SettleOrderQuota")
}
func (s *econStub) ReleaseQuota(_ context.Context, _ string, _, reserved uint64) error {
	s.freed += reserved
	return s.call("ReleaseQuota")
}
func (s *econStub) OnOrderFinal(_ context.Context, flow types.OrderFlow) error {
	if err := s.call("OnOrderFinal"); err != nil {
		return err
	}
	s.flows = append(s.flows, flow)
	return nil
}
func (s *econStub) RevokeOrderFlow(_ context.Context, flow types.OrderFlow, atFault sdk.AccAddress) error {
	if s.fail["RevokeOrderFlow"] == "final" {
		return fmt.Errorf("the day is gone: %w", types.ErrFlowNotRevocable)
	}
	if err := s.call("RevokeOrderFlow"); err != nil {
		return err
	}
	s.revoked, s.atFault = append(s.revoked, flow), atFault
	return nil
}
func (s *econStub) ForfeitDayReward(_ context.Context, day uint64, payee sdk.AccAddress, checker bool) error {
	if err := s.call("ForfeitDayReward"); err != nil {
		return err
	}
	s.forfeited = append(s.forfeited, fmt.Sprint(day, " ", payee.String(), " ", checker))
	return nil
}
func (s *econStub) CreditValidatorCash(_ context.Context, amount uint64) error {
	if err := s.call("CreditValidatorCash"); err != nil {
		return err
	}
	s.booked += amount
	return nil
}
func (s *econStub) WhitelistedSpec(context.Context, []byte, uint32) ([]byte, bool, error) {
	return s.spec, !s.notListed, s.call("WhitelistedSpec")
}
func (s *econStub) IsSubsidyPayer(context.Context, sdk.AccAddress) (bool, error) {
	return s.subsidy, s.call("IsSubsidyPayer")
}
func (s *econStub) LimitOrderAmount(_ context.Context, _ sdk.AccAddress, _ []byte, _ uint32, _, _, amount uint64) (uint64, error) {
	if s.limit != 0 {
		return min(s.limit, amount), nil
	}
	return amount, nil
}
func (s *econStub) GatewayMayDispatch(context.Context, sdk.AccAddress) (bool, error) {
	return !s.refuseGate, s.call("GatewayMayDispatch")
}

func newEconStub() *econStub { return &econStub{in: 600, over: 2_100, fail: map[string]string{}} }

func (s *econStub) hooks() EconHooks {
	return EconHooks{Quota: s, Ledger: s, Policy: s, Gateway: s, Review: s, KeepsV1On: func(string) bool { return false }}
}

func (s *econStub) CheckReviewAuthority(_ context.Context, address string) error {
	return s.call("CheckReviewAuthority " + address)
}

func (s *econStub) CheckSettlementReviewAuthority(_ context.Context, address string) error {
	return s.call("CheckSettlementReviewAuthority " + address)
}

const (
	econDaySeconds = int64(86_400)
	econTestDay    = uint64(20_000)
)

func onEconDay(ctx context.Context, day uint64) context.Context {
	return sdk.WrapSDKContext(sdk.UnwrapSDKContext(ctx).WithBlockTime(time.Unix(int64(day)*econDaySeconds+7, 0)))
}

// newFeeRule5Fixture is the V1 fixture with its one task on fee rule 5: ten
// tokens at price per million, of which quota units are inside the channel quota.
func newFeeRule5Fixture(t *testing.T, price, quota uint64) (*v1Fixture, *econStub) {
	t.Helper()
	f := newV1FixtureUndispatched(t, false)
	f.keeper.hubKeeper.(v1HubStub).st.native = true
	stub := newEconStub()
	f.keeper.SetEconHooks(stub.hooks())
	budget, err := f.keeper.TaskBudget.Get(f.ctx, f.taskKey)
	require.NoError(t, err)
	compute, ok := mulDivFloorRound(budget.MaxOutputTokens, price, 1_000_000)
	require.True(t, ok)
	rates := types.FeeRuleV5Rates{InQuotaBps: 600, OverQuotaBps: 2_100, GatewayBps: 25, ValidatorBps: 25, VerifyShareBps: 200}
	charge, err := types.FeeRuleV5MaxCharge(compute, rates)
	require.NoError(t, err)
	verify := compute * 200 / 10_000
	budget.FeeRuleVersion, budget.PriceBid = types.TaskFeeRuleVersionV5, shared.NewAmount(price)
	budget.WorkerMax, budget.VerifyMax, budget.VerifyRatioBpsSnapshot = shared.NewAmount(compute-verify), shared.NewAmount(verify), 200
	budget.MaintenanceRateBpsSnapshot, budget.RoutingFeeBpsSnapshot, budget.ModelRevenueBpsSnapshot = 0, 0, 0
	budget.RoutingFeeMax, budget.ModelRevenueMax, budget.ModelRevenuePayee = shared.NewAmount(0), shared.NewAmount(0), ""
	budget.FeeInQuotaBpsSnapshot, budget.FeeOverQuotaBpsSnapshot, budget.GatewayFeeBpsSnapshot, budget.ValidatorFeeBpsSnapshot = 600, 2_100, 25, 25
	budget.ProtocolFeeMax, budget.QuotaReserved, budget.QuotaDay = shared.NewAmount(charge-compute), shared.NewAmount(quota), econTestDay
	if quota != 0 {
		budget.ChannelAddress = v1TestAddress(0xc1)
	}
	budget.OriginalReservedAmount, budget.ReservedAmount = shared.NewAmount(charge), shared.NewAmount(charge)
	require.NoError(t, types.ValidateTaskBudgetFeeRule(budget))
	require.NoError(t, f.keeper.TaskBudget.Set(f.ctx, f.taskKey, budget))
	require.NoError(t, f.keeper.Econ.DispatchBasis.Set(f.ctx, f.taskKey, types.TaskDispatchBasisState{
		TaskId: f.taskID, Kind: types.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_DRAWN, AnchorTaskIdOrZero32: make([]byte, 32),
	}))
	core, err := f.keeper.TaskCore.Get(f.ctx, f.taskKey)
	require.NoError(t, err)
	stream, err := f.keeper.ReadStream(f.ctx, core.SessionId)
	require.NoError(t, err)
	previous := stream
	stream.Balance, stream.FrozenTotal = shared.NewAmount(charge), shared.NewAmount(charge)
	require.NoError(t, f.keeper.replaceStreamState(f.ctx, previous, stream))
	f.bank.fund(types.EscrowModuleName, int64(charge)-int64(v1Reserved))
	f.total = f.bank.total()
	f.ctx = onEconDay(f.ctx, econTestDay)
	assignment, err := f.keeper.ReadTaskAssignment(f.ctx, f.taskKey)
	require.NoError(t, err)
	require.Len(t, assignment.ProfileExecutionSnapshotHash, types.Hash32Len)
	stub.spec = assignment.ProfileExecutionSnapshotHash
	return f, stub
}

// settleUnselected takes the task through dispatch, receipt and an unselected
// draw, which settles it.
func (f *v1Fixture) settleUnselected(t *testing.T) (types.TaskSettlementState, sdk.Events) {
	t.Helper()
	f.seedPriorReceipt(t, 0, types.RecommendedDefaultFloorTierAmount)
	f.dispatch(t, 5)
	f.verifiedReceipt(t, 10)
	events := f.drawWith(t, 10, types.RecommendedTier3AuditRateBps, false)
	settlement, err := f.keeper.ReadTaskSettlement(f.ctx, f.taskKey)
	require.NoError(t, err)
	return settlement, events
}

func hookFailures(events sdk.Events) []string {
	names := []string{}
	for _, event := range events {
		if event.Type == types.EventTypeEconHookFailed {
			for _, attribute := range event.Attributes {
				if attribute.Key == types.AttributeKeyEconHook {
					names = append(names, attribute.Value)
				}
			}
		}
	}
	return names
}

// The order of 100 of the economic model document pays 106 inside the quota, 115
// with 40 of quota and 121 without, through the real settlement.
func TestFeeRule5SettlesTheDocumentExamples(t *testing.T) {
	const unit = uint64(1_000_000)
	for _, tc := range []struct{ quota, pays, treasury uint64 }{
		{100 * unit, 106 * unit, 5_500_000}, {40 * unit, 115 * unit, 14_500_000}, {0, 121 * unit, 20_500_000},
	} {
		t.Run(fmt.Sprint(tc.pays/unit), func(t *testing.T) {
			f, stub := newFeeRule5Fixture(t, 10*unit*unit, tc.quota)
			before := f.balances()
			settlement, events := f.settleUnselected(t)
			require.Empty(t, hookFailures(events))
			require.NoError(t, types.ValidateTaskSettlementFeeRule(settlement))

			reserved := mustAmount(settlement.OriginalReservedAmount)
			require.Equal(t, tc.pays, reserved-mustAmount(settlement.RefundAmount))
			after := f.balances()
			require.Equal(t, int64(98*unit), after.held-before.held, "the Worker's net waits in its batch")
			require.Equal(t, int64(2*unit), after.pool-before.pool)
			require.Equal(t, int64(tc.treasury), after.treasury-before.treasury)
			require.Equal(t, tc.treasury, f.st.maintenance, "the Treasury ledger has the coins")
			require.Equal(t, int64(250_000), after.rewards-before.rewards)
			require.Equal(t, uint64(250_000), f.st.earnings[settlement.GatewayFeePayee])
			require.Equal(t, int64(250_000), f.bank.module(types.ValidatorCashPoolModuleName))
			require.Equal(t, uint64(250_000), stub.booked)
			require.Equal(t, tc.quota, stub.used)
			f.requireConserved(t)

			require.Len(t, stub.flows, 1)
			flow := stub.flows[0]
			require.Equal(t, 100*unit, flow.ComputeAmount)
			require.Equal(t, 98*unit, flow.InferenceFee)
			require.Equal(t, econTestDay, flow.Day)
			require.Equal(t, econTestDay, flow.RecordDay)
			require.Equal(t, shared.NewAmount(100*unit), settlement.EmissionAmount)

			response, err := (&queryServer{k: f.keeper}).Settlement(f.ctx, &types.QuerySettlementRequest{TaskId: f.taskID})
			require.NoError(t, err, "the plan is rebuilt from the row and matches its hash")
			total := uint64(0)
			for _, item := range response.Items {
				total += mustAmount(item.Amount)
			}
			require.Equal(t, reserved, total)
			breakdown, err := (&queryServer{k: f.keeper}).TaskFeeBreakdown(f.ctx, &types.QueryTaskFeeBreakdownRequest{TaskId: f.taskID})
			require.NoError(t, err)
			require.True(t, breakdown.Settled)
			require.Equal(t, shared.NewAmount(tc.pays-100*unit), breakdown.ProtocolFee)
			require.Equal(t, shared.NewAmount(tc.treasury), breakdown.TreasuryFee)
		})
	}
}

// Every economic hook that fails or panics leaves the payments exactly as they are
// without the failure.
func TestFeeRule5HookFailuresNeverChangeAPayment(t *testing.T) {
	const quota = uint64(70)
	pay := func(t *testing.T, method, how string) (v1Balances, types.TaskSettlementState, *econStub, []string, *v1Fixture) {
		f, stub := newFeeRule5Fixture(t, 10_000_000_000, quota)
		if method != "" {
			stub.fail[method] = how
		}
		settlement, events := f.settleUnselected(t)
		f.requireConserved(t)
		return f.balances(), settlement, stub, hookFailures(events), f
	}
	want, good, _, failures, _ := pay(t, "", "")
	require.Empty(t, failures)
	for _, how := range []string{"error", "panic"} {
		for method, hook := range map[string]string{
			"SettleOrderQuota": "settle_quota", "CreditValidatorCash": "credit_validator_cash",
			"OnOrderFinal": "order_final", "WhitelistedSpec": "order_final", "IsSubsidyPayer": "order_final",
		} {
			t.Run(method+"_"+how, func(t *testing.T) {
				got, settlement, stub, failures, f := pay(t, method, how)
				require.Equal(t, want, got)
				require.Equal(t, []string{hook}, failures)
				require.Equal(t, good.SettlementPlanHash, settlement.SettlementPlanHash)
				if hook == "order_final" {
					require.Equal(t, shared.NewAmount(0), settlement.EmissionAmount)
					require.Empty(t, stub.flows)
				}
				unbooked, err := f.keeper.Econ.UnbookedCash.Get(f.ctx)
				if method != "CreditValidatorCash" {
					require.True(t, errIsNotFound(err))
					return
				}
				require.NoError(t, err)
				require.Equal(t, mustAmount(settlement.ValidatorFee), unbooked)
			})
		}
	}
}

// Cash that could not be booked is booked with the next payment.
func TestFeeRule5UnbookedValidatorCashIsBookedLater(t *testing.T) {
	f, stub := newFeeRule5Fixture(t, 10_000_000_000_000, 0)
	stub.fail["CreditValidatorCash"] = "panic"
	require.NoError(t, f.keeper.payValidatorCash(f.ctx, f.taskID, 30))
	require.NoError(t, f.keeper.payValidatorCash(f.ctx, f.taskID, 12))
	require.Zero(t, stub.booked)
	delete(stub.fail, "CreditValidatorCash")
	require.NoError(t, f.keeper.payValidatorCash(f.ctx, f.taskID, 8))
	require.Equal(t, uint64(50), stub.booked)
	require.Equal(t, int64(50), f.bank.module(types.ValidatorCashPoolModuleName))
	has, err := f.keeper.Econ.UnbookedCash.Has(f.ctx)
	require.NoError(t, err)
	require.False(t, has)
}

// Out of gas belongs to the transaction: it must not be taken for a hook failure,
// or the submitter could choose which hooks run.
func TestEconHookPassesOutOfGasOn(t *testing.T) {
	f, _ := newFeeRule5Fixture(t, v1Price, 0)
	require.Panics(t, func() {
		_ = f.keeper.runEconHook(f.ctx, "x", nil, func(context.Context) error { panic(storetypes.ErrorOutOfGas{Descriptor: "x"}) })
	})
	// What a failed hook wrote is discarded.
	require.Error(t, f.keeper.runEconHook(f.ctx, "x", nil, func(ctx context.Context) error {
		require.NoError(t, f.keeper.Econ.UnbookedCash.Set(ctx, 9))
		return fmt.Errorf("late failure")
	}))
	has, err := f.keeper.Econ.UnbookedCash.Has(f.ctx)
	require.NoError(t, err)
	require.False(t, has)
}

// A failed read of the store is a fault of this node. No hook may take it for a
// failure of its own: the node would go on with a state the others do not have.
func TestEconHooksPassAStoreFaultOn(t *testing.T) {
	for _, method := range []string{"SettleOrderQuota", "CreditValidatorCash", "OnOrderFinal", "WhitelistedSpec", "IsSubsidyPayer"} {
		f, stub := newFeeRule5Fixture(t, 10_000_000_000, 70)
		stub.fail[method] = "store"
		require.PanicsWithValue(t, errStoreFault, func() { f.settleUnselected(t) }, method)
	}
	for _, method := range []string{"ReserveQuota", "GatewayMayDispatch"} {
		f, stub := newFeeRule5DispatchFixture(t)
		stub.fail[method] = "store"
		entry := f.entry(t, f.feeRule5Order(t, 0, 0), f.hub.builders[0])
		require.PanicsWithValue(t, errStoreFault, func() { _, _ = f.recordEntry(entry) }, method)
	}
}

// A task the Worker is not paid for returns everything to the user: no protocol
// fee, the quota is released on the day it was held, and the Checkers are still
// reported.
func TestFeeRule5RefundChargesNothing(t *testing.T) {
	for _, sameDay := range []bool{true, false} {
		f, stub := newFeeRule5Fixture(t, v1Price, 70)
		f.bank.fund(types.AuditPoolModuleName, 1_000)
		require.NoError(t, f.keeper.v1SetPoolLedger(f.ctx, types.AuditPoolLedgerState{}, 1_000, 0))
		f.total = f.bank.total()
		f.dispatch(t, 5)
		f.verifiedReceipt(t, 10)
		f.drawWith(t, 10, types.BasisPointsMaximum, true)
		if !sameDay {
			f.ctx = onEconDay(f.ctx, econTestDay+1)
		}
		before := f.balances()
		require.NoError(t, f.conclude(t, 60, V1AuditOutcome{
			Conclusion: types.AuditConclusionV1_AUDIT_CONCLUSION_V1_HARD_REJECT,
			Fees:       []V1VerifierFee{{Verifier: f.verifiers[0], Beneficiary: f.verifiers[0], Gross: 40}},
		}))
		settlement, err := f.keeper.ReadTaskSettlement(f.ctx, f.taskKey)
		require.NoError(t, err)
		require.Equal(t, settlement.OriginalReservedAmount, settlement.RefundAmount)
		require.Equal(t, shared.NewAmount(0), settlement.ProtocolFee)
		require.Equal(t, types.EmissionExclusionReasonV1_EMISSION_EXCLUSION_REASON_V1_NOT_PAID, settlement.EmissionExclusionReason)
		require.Equal(t, before.treasury, f.balances().treasury)
		require.Zero(t, stub.used)
		if sameDay {
			require.Equal(t, uint64(70), stub.freed)
		} else {
			require.Zero(t, stub.freed, "yesterday's quota is not given back")
		}
		require.Len(t, stub.flows, 1)
		require.Zero(t, stub.flows[0].ComputeAmount)
		require.Len(t, stub.flows[0].CheckerFees, 1)
		require.Equal(t, uint64(40), stub.flows[0].CheckerFees[0].Amount)
		require.Equal(t, uint64(40), f.st.earnings[f.verifiers[0]], "the pool pays the Checker whole")
		f.requireConserved(t)
	}
}

func TestFeeRule5EmissionExclusions(t *testing.T) {
	reason := func(name string) types.EmissionExclusionReasonV1 {
		name, _, _ = strings.Cut(name, " ")
		return types.EmissionExclusionReasonV1(types.EmissionExclusionReasonV1_value["EMISSION_EXCLUSION_REASON_V1_"+name])
	}
	for name, tc := range map[string]struct {
		change func(*v1Fixture, *econStub)
		amount uint64
	}{
		"UNSPECIFIED":                      {func(*v1Fixture, *econStub) {}, v1Gross},
		"NOT_WHITELISTED":                  {func(_ *v1Fixture, s *econStub) { s.notListed = true }, 0},
		"NOT_WHITELISTED for another spec": {func(_ *v1Fixture, s *econStub) { s.spec = bytes32(0x77) }, 0},
		"NOT_WHITELISTED without a spec":   {func(_ *v1Fixture, s *econStub) { s.spec = nil }, 0},
		"SUBSIDY_PAYER":                    {func(_ *v1Fixture, s *econStub) { s.subsidy = true }, 0},
		"ORDER_LIMIT":                      {func(_ *v1Fixture, s *econStub) { s.limit = 150 }, 150},
		"COMMERCIAL": {func(f *v1Fixture, _ *econStub) {
			row, err := f.keeper.Econ.DispatchBasis.Get(f.ctx, f.taskKey)
			require.NoError(t, err)
			row.Kind = types.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_COMMERCIAL
			require.NoError(t, f.keeper.Econ.DispatchBasis.Set(f.ctx, f.taskKey, row))
		}, 0},
		"COMMERCIAL by its anchor": {func(f *v1Fixture, _ *econStub) {
			require.NoError(t, f.keeper.Econ.DispatchBasis.Set(f.ctx, types.NewTaskKey(bytes32(0x99)), types.TaskDispatchBasisState{
				TaskId: bytes32(0x99), Kind: types.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_COMMERCIAL,
			}))
			require.NoError(t, f.keeper.Econ.DispatchBasis.Set(f.ctx, f.taskKey, types.TaskDispatchBasisState{
				TaskId: f.taskID, Kind: types.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_RENEWAL, AnchorTaskIdOrZero32: bytes32(0x99),
			}))
		}, 0},
		"RENEWAL_LIMIT": {func(f *v1Fixture, _ *econStub) {
			require.NoError(t, f.keeper.Econ.DispatchBasis.Set(f.ctx, f.taskKey, types.TaskDispatchBasisState{
				TaskId: f.taskID, Kind: types.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_RENEWAL, AnchorTaskIdOrZero32: bytes32(0x99), RenewalOverLimit: true,
			}))
		}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			f, stub := newFeeRule5Fixture(t, v1Price, 0)
			tc.change(f, stub)
			settlement, _ := f.settleUnselected(t)
			require.Equal(t, reason(name), settlement.EmissionExclusionReason)
			require.Equal(t, shared.NewAmount(tc.amount), settlement.EmissionAmount)
			require.Len(t, stub.flows, 1, "the order is reported whatever excludes it")
			require.Equal(t, tc.amount, stub.flows[0].ComputeAmount)
			f.requireConserved(t)

			// The check fees of an order count only when the order does. When it was not
			// paid, only a renewal that is over its limit or lost its anchor is left out here.
			core, err := f.keeper.TaskCore.Get(f.ctx, f.taskKey)
			require.NoError(t, err)
			budget, err := f.keeper.TaskBudget.Get(f.ctx, f.taskKey)
			require.NoError(t, err)
			fees := []V1VerifierFee{{Verifier: v1TestAddress(0xe7), Gross: 40}}
			_, _, day := f.keeper.reportOrderFinal(f.ctx, core, budget, f.worker, 10, v1Gross, fees)
			require.NotZero(t, day)
			require.Len(t, stub.flows, 2)
			require.Equal(t, tc.amount != 0, len(stub.flows[1].CheckerFees) == 1)
			stub.flows = nil
			f.keeper.reportOrderFinal(f.ctx, core, budget, f.worker, 0, 0, fees)
			if name == "RENEWAL_LIMIT" || name == "COMMERCIAL by its anchor" {
				require.Empty(t, stub.flows)
			} else {
				require.Len(t, stub.flows, 1)
				require.Len(t, stub.flows[0].CheckerFees, 1)
			}
		})
	}
}

// While a settlement waits for a billing check nothing is reported. The check fees paid
// at its start are reported with the order, and count only when the order does.
func TestFeeRule5HeldSettlementReportsItsCheckFeesAtTheEnd(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*econStub)
		attest bool
		orders int
		counts bool
	}{
		"billed":                 {func(*econStub) {}, true, 1, true},
		"billed, over a limit":   {func(s *econStub) { s.limit = 1 }, true, 1, true},
		"billed, not listed":     {func(s *econStub) { s.notListed = true }, true, 1, false},
		"billed to a subsidy":    {func(s *econStub) { s.subsidy = true }, true, 1, false},
		"refunded at the expiry": {func(*econStub) {}, false, 0, false},
	} {
		t.Run(name, func(t *testing.T) {
			f, stub := newFeeRule5Fixture(t, v1Price, 0)
			const pool = 1_000_000
			f.bank.fund(types.AuditPoolModuleName, pool)
			f.total = f.bank.total()
			require.NoError(t, f.keeper.V1.PoolLedger.Set(f.ctx, types.AuditPoolLedgerState{
				BalanceTotal: shared.NewAmount(pool), ArrearsTotal: shared.NewAmount(0), NextSeq: 1, HeadSeq: 1,
			}))
			height := f.sampleFor(t, v1TriggerBillingSlow) + 50
			panel := types.V1PanelAssignmentState{TaskId: f.taskID, ModelId: f.modelID, Worker: f.worker}
			require.NoError(t, f.keeper.V1C3.Panel.Set(f.ctx, f.taskKey, panel))
			for i, verifier := range f.verifiers[:3] {
				require.NoError(t, f.keeper.v1SetVote(f.ctx, types.V1PanelVoteState{TaskId: f.taskID, Verifier: verifier, Revealed: i != 2}))
			}
			f.st.configs[string(f.modelID)] = hubtypes.ModelAuditConfigState{ModelId: f.modelID, PanelVerifyRatioBps: 30_000}
			slot, _, err := f.keeper.v1PanelFees(f.ctx, panel)
			require.NoError(t, err)
			require.NotZero(t, slot)
			var fees []V1VerifierFee
			for _, verifier := range f.verifiers[:2] {
				fees = append(fees, V1VerifierFee{Verifier: verifier, Beneficiary: verifier, Gross: slot})
			}
			tc.change(stub)
			require.NoError(t, f.conclude(t, height, V1AuditOutcome{Conclusion: types.AuditConclusionV1_AUDIT_CONCLUSION_V1_UNVERIFIED_TIMEOUT, Fees: fees}))
			require.True(t, f.meta(t).SettlementHeldForBilling)
			require.Empty(t, stub.flows)
			earned := f.st.earnings[f.verifiers[0]]
			require.NotZero(t, earned)
			if tc.attest {
				_, err := f.server.AttestSlowReceipts(f.at(int64(height+10)), &types.MsgAttestSlowReceipts{
					SubmitterAddress: f.builders[0],
					Items: []types.SlowReceiptAttestationV1{{
						TaskId: f.taskID, BillingStatus: types.BillingCheckStatusV1_BILLING_CHECK_STATUS_V1_PENDING, AttestedBillingUnits: 4,
						AttestedBillingDigest: f.c6Digest(t, 4), BillingAnomalyClass: types.BillingAnomalyClassV1_BILLING_ANOMALY_CLASS_V1_SUSPECTED_MISMATCH,
					}},
				})
				require.NoError(t, err)
			} else {
				f.block(t, height+types.RecommendedBillingAttestMaxHoldBlocks)
			}
			require.False(t, f.meta(t).SettlementHeldForBilling)
			require.Len(t, stub.flows, tc.orders)
			var reported []types.OrderCheckerFee
			for _, flow := range stub.flows {
				reported = append(reported, flow.CheckerFees...)
			}
			if tc.counts {
				require.Len(t, reported, 2)
				for _, fee := range reported {
					require.Contains(t, f.verifiers[:2], fee.Checker.String())
					require.Equal(t, slot, fee.Amount)
				}
			} else {
				require.Empty(t, reported)
			}
			require.Equal(t, earned, f.st.earnings[f.verifiers[0]], "the Verifiers are paid once")
			f.requireConserved(t)
		})
	}
}

// What the user pays is what the parties receive, to the unit, for random prices
// and quotas through the real settlement.
func TestFeeRule5SettlementConservesRandom(t *testing.T) {
	rng := rand.New(rand.NewSource(20261227))
	for i := 0; i < 25; i++ {
		price := 1_000_000 + rng.Uint64()>>uint(20+rng.Intn(20))
		quota := rng.Uint64() % (price/50_000 + 1)
		f, _ := newFeeRule5Fixture(t, price, quota)
		before := f.balances()
		settlement, events := f.settleUnselected(t)
		require.Empty(t, hookFailures(events))
		after := f.balances()
		user := mustAmount(settlement.OriginalReservedAmount) - mustAmount(settlement.RefundAmount)
		received := (after.held - before.held) + (after.pool - before.pool) + (after.treasury - before.treasury) +
			(after.rewards - before.rewards) + f.bank.module(types.ValidatorCashPoolModuleName)
		require.Equalf(t, int64(user), received, "price %d quota %d", price, quota)
		f.requireConserved(t)
	}
}

// ---- admission ----------------------------------------------------------------

// startV1Period gives a dispatch fixture on V1 parameters what the switch to the
// protocol leaves on a chain: the period schedule, and a Worker and a reference
// Verifier in one environment class.
func startV1Period(t *testing.T, f *dispatchFixture) {
	t.Helper()
	params, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	require.NoError(t, f.keeper.v1EnsurePeriodSchedule(f.ctx, params))
	f.keeper.hubKeeper = &econHub{tc601RealSettlementHub: &tc601RealSettlementHub{dispatchTestHub: f.hub, beacons: map[uint64]hubtypes.BeaconState{}}}
	requireV1Wired(t, f.keeper)
	authority, err := f.keeper.addressCodec.BytesToString(f.keeper.authority)
	require.NoError(t, err)
	server, model := NewMsgServerImpl(f.keeper), bytes32(0x55)
	_, err = server.SetReferenceVerifiers(f.ctx, &types.MsgSetReferenceVerifiers{Authority: authority, Entries: []types.ReferenceVerifierEntry{{
		OperatorAddress: v1TestAddress(0xe7), Active: true, ModelIds: [][]byte{model}, EnvClassIds: []string{tc601EnvClass},
	}}})
	require.NoError(t, err)
	_, err = server.DeclareOperatorEnvClass(f.ctx, &types.MsgDeclareOperatorEnvClass{OperatorAddress: f.worker, EnvClassId: tc601EnvClass, ModelId: model})
	require.NoError(t, err)
}

func newFeeRule5DispatchFixture(t *testing.T) (*dispatchFixture, *econStub) {
	t.Helper()
	f := newDispatchFixtureAtHeight(t, 121, func(p *types.TaskParamsV1) {
		session := p.Session
		*p = p.WithV1Recommended(1).WithFeeRuleV5()
		p.Session = session
	})
	startV1Period(t, f)
	f.keeper.hubKeeper.(*econHub).native = true
	f.ctx = onEconDay(f.ctx, econTestDay)
	stub := newEconStub()
	stub.channel, stub.available = v1TestAddress(0xc1), 1<<40
	f.keeper.SetEconHooks(stub.hooks())
	return f, stub
}

func (f *dispatchFixture) feeRule5Order(t *testing.T, sequence, short uint64) types.SignedOrderV2 {
	t.Helper()
	order := f.signedOrder(t, sequence, f.delegateKey).Order
	order.MaxFee = shared.NewAmount(^uint64(0))
	costs, err := types.TaskOrderCostsFeeRule5(order, types.FeeRuleV5Rates{InQuotaBps: 600, OverQuotaBps: 2_100, GatewayBps: 25, ValidatorBps: 25, VerifyShareBps: 1_000})
	require.NoError(t, err)
	order.MaxFee = shared.NewAmount(mustAmount(costs.OrderValue) + mustAmount(costs.ProtocolFeeMax) + mustAmount(order.TxFeeReserve) - short)
	return signDispatchOrder(t, order, f.delegateKey)
}

func (f *dispatchFixture) recordEntry(entry *types.DispatchEntryV1, bases ...*types.DispatchBasisV1) (*types.BatchItemResultV1, error) {
	response, err := NewMsgServerImpl(f.keeper).RecordDispatch(f.ctx, &types.MsgRecordDispatch{
		SubmitterAddress: f.hub.builders[0], Entries: []*types.DispatchRecordEntryV1{dispatchEntryItem(entry)}, DispatchBases: bases,
	})
	if err != nil {
		return nil, err
	}
	return response.Results[0], nil
}

func TestFeeRule5Admission(t *testing.T) {
	f, stub := newFeeRule5DispatchFixture(t)
	entry := f.entry(t, f.feeRule5Order(t, 0, 0), f.hub.builders[0])
	result, err := f.recordEntry(entry)
	require.NoError(t, err)
	require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, result.Status, result.String())
	budget, err := f.keeper.TaskBudget.Get(f.ctx, entry.Record.TaskId)
	require.NoError(t, err)
	require.NoError(t, types.ValidateTaskBudgetFeeRule(budget))
	core, err := f.keeper.TaskCore.Get(f.ctx, entry.Record.TaskId)
	require.NoError(t, err)
	require.Equal(t, core.OrderValue, budget.QuotaReserved)
	require.Equal(t, stub.channel, budget.ChannelAddress)
	require.Equal(t, econTestDay, budget.QuotaDay)
	require.Equal(t, f.hub.builders[0], budget.RoutingFeePayee)
	require.Equal(t, []byte(f.ownerRaw), []byte(stub.payer))
	basis, err := f.keeper.Econ.DispatchBasis.Get(f.ctx, entry.Record.TaskId)
	require.NoError(t, err)
	require.Equal(t, types.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_DRAWN, basis.Kind)

	breakdown, err := (&queryServer{k: f.keeper}).TaskFeeBreakdown(f.ctx, &types.QueryTaskFeeBreakdownRequest{TaskId: entry.Record.TaskId})
	require.NoError(t, err)
	require.False(t, breakdown.Settled)
	require.Equal(t, budget.ProtocolFeeMax, breakdown.ProtocolFee)

	// The deadline of the Worker passes: the user gets everything back.
	f.timeOutInference(t, entry)
	settlement, err := f.keeper.ReadTaskSettlement(f.ctx, entry.Record.TaskId)
	require.NoError(t, err)
	require.Equal(t, settlement.OriginalReservedAmount, settlement.RefundAmount)
	require.Equal(t, types.EmissionExclusionReasonV1_EMISSION_EXCLUSION_REASON_V1_NOT_PAID, settlement.EmissionExclusionReason)
	require.Equal(t, mustAmount(budget.QuotaReserved), stub.freed)
	require.Empty(t, stub.flows)
	_, err = (&queryServer{k: f.keeper}).Settlement(f.ctx, &types.QuerySettlementRequest{TaskId: entry.Record.TaskId})
	require.NoError(t, err)
}

func TestFeeRule5AdmissionRefusals(t *testing.T) {
	refused := func(t *testing.T, f *dispatchFixture, short uint64) {
		entry := f.entry(t, f.feeRule5Order(t, 0, short), f.hub.builders[0])
		result, err := f.recordEntry(entry)
		if err == nil {
			require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_REJECTED, result.Status)
		}
		for _, has := range []func() (bool, error){
			func() (bool, error) { return f.keeper.TaskBudget.Has(f.ctx, entry.Record.TaskId) },
			func() (bool, error) { return f.keeper.Econ.DispatchBasis.Has(f.ctx, entry.Record.TaskId) },
		} {
			found, err := has()
			require.NoError(t, err)
			require.False(t, found, "a refused order leaves nothing")
		}
	}
	t.Run("max_fee one short", func(t *testing.T) {
		f, _ := newFeeRule5DispatchFixture(t)
		refused(t, f, 1)
	})
	t.Run("hooks not bound", func(t *testing.T) {
		f, _ := newFeeRule5DispatchFixture(t)
		f.keeper.SetEconHooks(EconHooks{})
		refused(t, f, 0)
	})
	t.Run("rates unavailable", func(t *testing.T) {
		f, stub := newFeeRule5DispatchFixture(t)
		stub.fail["ChannelFeeRates"] = "error"
		refused(t, f, 0)
	})
	t.Run("gateway stake", func(t *testing.T) {
		f, stub := newFeeRule5DispatchFixture(t)
		stub.refuseGate = true
		refused(t, f, 0)
	})
}

// A quota or gateway check that fails does not lose an order the Worker accepted:
// it is charged at the higher rate, which its max_fee covers.
func TestFeeRule5AdmissionSurvivesFailingHooks(t *testing.T) {
	for _, method := range []string{"ReserveQuota", "GatewayMayDispatch"} {
		for _, how := range []string{"error", "panic"} {
			f, stub := newFeeRule5DispatchFixture(t)
			stub.fail[method] = how
			entry := f.entry(t, f.feeRule5Order(t, 0, 0), f.hub.builders[0])
			result, err := f.recordEntry(entry)
			require.NoError(t, err)
			require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, result.Status)
			budget, err := f.keeper.TaskBudget.Get(f.ctx, entry.Record.TaskId)
			require.NoError(t, err)
			require.NoError(t, types.ValidateTaskBudgetFeeRule(budget))
			if method == "ReserveQuota" {
				require.Empty(t, budget.ChannelAddress)
				require.Equal(t, shared.NewAmount(0), budget.QuotaReserved)
			}
		}
	}
}

func TestRenewalAnchorsRefusesEveryOtherClaim(t *testing.T) {
	f, _ := newFeeRule5DispatchFixture(t)
	params, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	entry := f.entry(t, f.feeRule5Order(t, 0, 0), f.hub.builders[0])
	digest, err := types.TaskOrderHash(entry.SignedOrder.Order)
	require.NoError(t, err)
	renewal := func(change func(*types.DispatchBasisV1)) *types.DispatchBasisV1 {
		row := &types.DispatchBasisV1{OrderDigest: digest[:], Kind: types.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_RENEWAL, AnchorTaskId: bytes32(0x42)}
		if change != nil {
			change(row)
		}
		return row
	}
	check := func(params types.TaskParamsV1, rows ...*types.DispatchBasisV1) error {
		_, err := renewalAnchors(&types.MsgRecordDispatch{Entries: []*types.DispatchRecordEntryV1{dispatchEntryItem(entry)}, DispatchBases: rows}, params)
		return err
	}
	require.Error(t, check(params, renewal(nil)), "a drawn order takes no entry")
	entry.WinnerTicket.StickyRunCount = 2
	require.NoError(t, check(params, renewal(nil)))
	require.Error(t, check(params, renewal(nil), renewal(nil)), "twice")
	require.Error(t, check(params, nil))
	for _, change := range []func(*types.DispatchBasisV1){
		func(r *types.DispatchBasisV1) {
			r.Kind = types.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_COMMERCIAL
		},
		func(r *types.DispatchBasisV1) { r.Kind = types.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_DRAWN },
		func(r *types.DispatchBasisV1) { r.OrderDigest = bytes32(0x43) },
		func(r *types.DispatchBasisV1) { r.AnchorTaskId = nil },
	} {
		require.Error(t, check(params, renewal(change)))
	}
	require.Error(t, check(types.DefaultTaskParams(), renewal(nil)), "fee rule 3 takes none")
}

// The basis comes from the signed ticket: a kept Worker renews the drawn order the
// ticket points at, else the order the message named, else it is commercial.
func TestDeriveDispatchBasis(t *testing.T) {
	f, _ := newFeeRule5DispatchFixture(t)
	first := f.entry(t, f.feeRule5Order(t, 0, 0), f.hub.builders[0])
	_, err := f.recordEntry(first)
	require.NoError(t, err)
	params, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	admission, err := f.keeper.prepareDispatchOrder(f.ctx, f.feeRule5Order(t, 1, 0), f.hub.builders[0], params, uint64(sdk.UnwrapSDKContext(f.ctx).BlockHeight()))
	require.NoError(t, err)
	state := types.DispatchRecordState{BuilderAddress: f.hub.builders[0], StickyRunCount: 2, StickyAnchorSequence: 0, Winner: &types.CandidateMemberRefV1{OperatorAddress: f.worker}}
	derive := func(admission dispatchOrderAdmission, state types.DispatchRecordState) types.TaskDispatchBasisState {
		basis, err := f.keeper.deriveDispatchBasis(f.ctx, admission, state)
		require.NoError(t, err)
		require.NoError(t, types.ValidateDispatchBasis(basis))
		return basis
	}
	const (
		drawn, renewal = types.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_DRAWN, types.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_RENEWAL
		commercial     = types.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_COMMERCIAL
	)
	basis := derive(admission, state)
	require.Equal(t, renewal, basis.Kind)
	require.Equal(t, first.Record.TaskId, basis.AnchorTaskIdOrZero32)

	state.StickyRunCount = 1
	require.Equal(t, commercial, derive(admission, state).Kind, "a record without a draw to check")
	require.Equal(t, drawn, basisKind(t, f.keeper, f.ctx, first.Record.TaskId))
	state.StickyRunCount, state.StickyAnchorSequence = 2, 7
	require.Equal(t, commercial, derive(admission, state).Kind)
	admission.renewalAnchor = first.Record.TaskId
	require.Equal(t, renewal, derive(admission, state).Kind, "the message named a drawn order")
	state.Winner = &types.CandidateMemberRefV1{OperatorAddress: v1TestAddress(0x99)}
	require.Equal(t, commercial, derive(admission, state).Kind, "another Worker")
	state.Winner = &types.CandidateMemberRefV1{OperatorAddress: f.worker}
	other := admission
	other.core.ProfileVersion++
	require.Equal(t, commercial, derive(other, state).Kind, "another profile version")
	other = admission
	other.core.ModelId = bytes32(0x77)
	require.Equal(t, commercial, derive(other, state).Kind, "another model")
	row, err := f.keeper.Econ.DispatchBasis.Get(f.ctx, first.Record.TaskId)
	require.NoError(t, err)
	row.Kind = commercial
	require.NoError(t, f.keeper.Econ.DispatchBasis.Set(f.ctx, first.Record.TaskId, row))
	require.Equal(t, commercial, derive(admission, state).Kind, "only a drawn order can be an anchor")
}

// ---- migration, params, genesis -------------------------------------------------

func TestMigrateFeeRuleV5(t *testing.T) {
	f := newDispatchFixtureAtHeight(t, 121, func(p *types.TaskParamsV1) {
		session := p.Session
		*p = p.WithV1Recommended(1)
		p.Session = session
	})
	startV1Period(t, f)
	hub := f.keeper.hubKeeper.(*econHub)
	short, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	require.Error(t, types.ValidateFeeRule5Windows(short.Dispatch))
	setWindows := func(window, response uint64) {
		params, err := f.keeper.Params.Get(f.ctx)
		require.NoError(t, err)
		meta, err := f.keeper.GetTaskParamsMeta(f.ctx)
		require.NoError(t, err)
		next := params
		next.Dispatch.DispatchChallengeWindowBlocks, next.Dispatch.DispatchChallengeResponseBlocks = window, response
		next.Evidence.MaxEvidenceRetentionBlocks = max(next.Evidence.MaxEvidenceRetentionBlocks, window)
		require.NoError(t, f.keeper.writeParamsVersion(f.ctx, meta, params, next))
	}
	entry, result := f.recordResult(t, 0)
	require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, result.Status)
	budget, err := f.keeper.TaskBudget.Get(f.ctx, entry.Record.TaskId)
	require.NoError(t, err)
	before, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	unchanged := func() {
		params, err := f.keeper.Params.Get(f.ctx)
		require.NoError(t, err)
		require.Equal(t, before, params)
	}
	require.ErrorContains(t, f.keeper.MigrateFeeRuleV5(f.ctx), "not bound")
	unchanged()
	stub := newEconStub()
	stub.in = 50
	f.keeper.SetEconHooks(stub.hooks())
	require.ErrorContains(t, f.keeper.MigrateFeeRuleV5(f.ctx), "native token")
	unchanged()
	hub.native = true
	require.ErrorIs(t, f.keeper.MigrateFeeRuleV5(f.ctx), types.ErrFeeRule5Rates)
	unchanged()
	stub.in = 600
	setWindows(short.Dispatch.DispatchChallengeWindowBlocks, types.RecommendedDispatchChallengeResponseBlocks)
	require.ErrorContains(t, f.keeper.MigrateFeeRuleV5(f.ctx), "dispatch_challenge_window_blocks")
	setWindows(types.RecommendedDispatchChallengeWindowBlocks, types.RecommendedDispatchChallengeResponseBlocks)
	before, err = f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	require.NoError(t, f.keeper.MigrateFeeRuleV5(f.ctx))
	after, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	require.Equal(t, before.WithFeeRuleV5(), after)
	require.NoError(t, f.keeper.EnsureParamsVersionInvariant(f.ctx))
	gateway, _, err := f.keeper.canonicalAddress("gateway", f.hub.builders[0])
	require.NoError(t, err)
	open, err := f.keeper.HasOpenGatewayOrders(f.ctx, gateway, ^uint64(0))
	require.NoError(t, err)
	require.True(t, open, "the order in flight is counted")
	open, err = f.keeper.HasOpenGatewayOrders(f.ctx, gateway, 1)
	require.NoError(t, err)
	require.True(t, open, "and it was accepted before any time asked for")
	require.NoError(t, f.keeper.EnsureGatewayOrdersInvariant(f.ctx))
	meta, err := f.keeper.GetTaskParamsMeta(f.ctx)
	require.NoError(t, err)
	require.NoError(t, f.keeper.MigrateFeeRuleV5(f.ctx))
	require.NoError(t, f.keeper.MigrateFeeRuleV3(f.ctx), "the older migration leaves fee rule 5 alone")
	again, err := f.keeper.GetTaskParamsMeta(f.ctx)
	require.NoError(t, err)
	require.Equal(t, meta, again)

	// The task in flight settles under fee rule 3 and touches no hook.
	kept, err := f.keeper.TaskBudget.Get(f.ctx, entry.Record.TaskId)
	require.NoError(t, err)
	require.Equal(t, budget, kept)
	stub.calls = nil
	f.timeOutInference(t, entry)
	settlement, err := f.keeper.ReadTaskSettlement(f.ctx, entry.Record.TaskId)
	require.NoError(t, err)
	require.Equal(t, types.TaskFeeRuleVersionV3, settlement.FeeRuleVersion)
	require.Empty(t, settlement.ComputeAmount.AtomicUnits)
	open, err = f.keeper.HasOpenGatewayOrders(f.ctx, gateway, ^uint64(0))
	require.NoError(t, err)
	require.False(t, open)
	require.NoError(t, f.keeper.EnsureGatewayOrdersInvariant(f.ctx))
	require.Empty(t, stub.calls)
}

type econHub struct {
	*tc601RealSettlementHub
	native bool
}

func (h *econHub) ReleaseTaskLiabilities(context.Context, string, string, uint64) error { return nil }
func (h *econHub) ReleaseTaskLiabilityWithoutCredit(context.Context, []byte, shared.Duty, string, uint64) error {
	return nil
}

func (h *econHub) GetHubParams(ctx sdk.Context) hubtypes.HubParamsSnapshot {
	params := h.tc601RealSettlementHub.GetHubParams(ctx)
	params.NativeTokenEnabled = h.native
	return params
}

// Fee rule 3 tasks never reach a hook and store no fee rule 5 byte.
func TestFeeRule3TaskIsUntouchedByFeeRule5(t *testing.T) {
	f := newV1FixtureUndispatched(t, false)
	stub := newEconStub()
	for _, method := range []string{"SettleOrderQuota", "OnOrderFinal", "CreditValidatorCash", "WhitelistedSpec"} {
		stub.fail[method] = "panic"
	}
	f.keeper.SetEconHooks(stub.hooks())
	settlement, _ := f.settleUnselected(t)
	require.Empty(t, stub.calls)
	require.NoError(t, types.ValidateTaskSettlementFeeRule(settlement))
	stored, err := f.keeper.TaskSettlement.Get(f.ctx, f.taskKey)
	require.NoError(t, err)
	raw, err := stored.Marshal()
	require.NoError(t, err)
	stored.ComputeAmountAtomicUnits, stored.EmissionAmountAtomicUnits, stored.GatewayFeePayee = "", "", nil
	again, err := stored.Marshal()
	require.NoError(t, err)
	require.True(t, bytes.Equal(raw, again))
	f.requireConserved(t)
}

func TestFeeRule5GenesisRows(t *testing.T) {
	f, _ := newFeeRule5Fixture(t, v1Price, 0)
	require.NoError(t, f.keeper.Econ.RenewalGroups.Set(f.ctx, types.NewTaskKey(bytes32(0x31)), types.RenewalGroupState{
		AnchorTaskId: bytes32(0x31), Used: shared.NewAmount(4),
	}))
	var exported, again types.GenesisState
	require.NoError(t, f.keeper.exportFeeRule5Genesis(f.ctx, &exported))
	require.Len(t, exported.FeeRule_5.DispatchBases, 1)
	fresh := newV1FixtureUndispatched(t, false)
	require.NoError(t, fresh.keeper.initFeeRule5Genesis(fresh.ctx, exported))
	require.NoError(t, fresh.keeper.exportFeeRule5Genesis(fresh.ctx, &again))
	require.Equal(t, exported, again)

	empty := newV1FixtureUndispatched(t, false)
	var none types.GenesisState
	require.NoError(t, empty.keeper.exportFeeRule5Genesis(empty.ctx, &none))
	require.Nil(t, none.FeeRule_5)

	// A basis without its fee rule 5 task, or the reverse, is refused.
	genesis := types.DefaultGenesis()
	genesis.FeeRule_5 = &types.FeeRule5GenesisState{DispatchBases: exported.FeeRule_5.DispatchBases}
	require.ErrorContains(t, genesis.Validate(), "dispatch basis")
}

// Every path that makes a task final removes it from its gateway's open orders. A
// row left behind would lock the gateway's stake.
func TestGatewayOpenOrdersFollowEveryFinalityPath(t *testing.T) {
	open := func(t *testing.T, k Keeper, ctx context.Context, gateway string) bool {
		t.Helper()
		require.NoError(t, k.EnsureGatewayOrdersInvariant(ctx))
		raw, _, err := k.canonicalAddress("gateway", gateway)
		require.NoError(t, err)
		has, err := k.HasOpenGatewayOrders(ctx, raw, ^uint64(0))
		require.NoError(t, err)
		return has
	}
	dispatched := func(t *testing.T) (*dispatchFixture, *types.DispatchEntryV1, string) {
		f, _ := newFeeRule5DispatchFixture(t)
		gateway := f.hub.builders[0]
		require.False(t, open(t, f.keeper, f.ctx, gateway))
		entry := f.entry(t, f.feeRule5Order(t, 0, 0), gateway)
		_, err := f.recordEntry(entry)
		require.NoError(t, err)
		require.True(t, open(t, f.keeper, f.ctx, gateway))
		require.False(t, open(t, f.keeper, f.ctx, f.hub.builders[1]))
		return f, entry, gateway
	}
	t.Run("the Worker times out", func(t *testing.T) {
		f, entry, gateway := dispatched(t)
		f.timeOutInference(t, entry)
		require.False(t, open(t, f.keeper, f.ctx, gateway))
	})
	t.Run("the chain halted", func(t *testing.T) {
		f, entry, gateway := dispatched(t)
		_, _, err := f.keeper.ExpireTaskOnChainHalt(f.ctx, entry.Record.TaskId, 1_000_000, 1_020_001)
		require.NoError(t, err)
		require.False(t, open(t, f.keeper, f.ctx, gateway))
	})
	settled := func(t *testing.T) (*v1Fixture, string) {
		f, _ := newFeeRule5Fixture(t, v1Price, 0)
		params, err := f.keeper.Params.Get(f.ctx)
		require.NoError(t, err)
		require.NoError(t, f.keeper.Params.Set(f.ctx, params.WithFeeRuleV5()))
		require.NoError(t, f.keeper.RebuildGatewayOrders(f.ctx))
		require.True(t, open(t, f.keeper, f.ctx, v1TestAddress(0xd1)))
		return f, v1TestAddress(0xd1)
	}
	t.Run("settled unselected", func(t *testing.T) {
		f, gateway := settled(t)
		f.settleUnselected(t)
		require.False(t, open(t, f.keeper, f.ctx, gateway))
	})
	t.Run("refunded after an audit", func(t *testing.T) {
		f, gateway := settled(t)
		f.dispatch(t, 5)
		f.verifiedReceipt(t, 10)
		f.drawWith(t, 10, types.BasisPointsMaximum, true)
		require.NoError(t, f.conclude(t, 60, V1AuditOutcome{Conclusion: types.AuditConclusionV1_AUDIT_CONCLUSION_V1_HARD_REJECT}))
		require.False(t, open(t, f.keeper, f.ctx, gateway))
	})
	t.Run("closed in quarantine without a refund", func(t *testing.T) {
		f, gateway := settled(t)
		held := f.heldTask(t)
		expire := held + types.RecommendedBillingAttestMaxHoldBlocks
		require.NoError(t, f.keeper.VerifierCandidateWindow.Remove(f.ctx, types.NewVerifyRoundKey(f.taskKey, types.VerifyRoundV1)))
		threshold := uint64(types.V1QueueFailureQuarantineThreshold)
		f.quietBlocks(t, expire, expire+threshold-1)
		end := f.runQuarantineCycles(t, types.V1QueueKindV1_V1_QUEUE_KIND_V1_BILLING_HOLD)
		require.True(t, open(t, f.keeper, f.ctx, gateway), "quarantine alone does not release the gateway")
		refunded, found := v1EventAttr(f.block(t, end), "task.v1.EventV1QuarantinedTaskClosed", "refunded")
		require.True(t, found)
		require.Equal(t, "false", refunded)
		core, err := f.keeper.TaskCore.Get(f.ctx, f.taskKey)
		require.NoError(t, err)
		require.NotEqual(t, shared.TaskFinalityStatusV1_TASK_FINALITY_STATUS_V1_FINAL, core.FinalityStatus)
		require.False(t, open(t, f.keeper, f.ctx, gateway))
		require.NoError(t, f.keeper.closeGatewayOrder(f.ctx, f.taskKey), "a repair that settles the task closes it again")

		// An import rebuilds the rows after the audit rows are in, and leaves it out.
		budget, err := f.keeper.TaskBudget.Get(f.ctx, f.taskKey)
		require.NoError(t, err)
		params, err := f.keeper.Params.Get(f.ctx)
		require.NoError(t, err)
		var exported types.GenesisState
		require.NoError(t, f.keeper.exportV1Genesis(f.ctx, &exported))
		restarted := newAnchorOnlyFixture(t, 1_000_000, false)
		require.Equal(t, f.taskKey, restarted.taskKey)
		restarted.keeper.hubKeeper = v1HubStub{anchorOnlyHubStub: restarted.keeper.hubKeeper.(anchorOnlyHubStub), st: &v1HubState{native: true}}
		require.NoError(t, restarted.keeper.Params.Set(restarted.ctx, params))
		require.NoError(t, restarted.keeper.TaskBudget.Set(restarted.ctx, f.taskKey, budget))
		require.NoError(t, restarted.keeper.initV1Genesis(restarted.ctx, exported))
		require.NoError(t, restarted.keeper.RebuildGatewayOrders(restarted.ctx))
		require.False(t, open(t, restarted.keeper, restarted.ctx, gateway))

		// Another order of the same gateway still counts.
		other := types.NewTaskKey(bytes32(0x5b))
		core.TaskId, budget.TaskId = bytes32(0x5b), bytes32(0x5b)
		require.NoError(t, f.keeper.TaskCore.Set(f.ctx, other, core))
		require.NoError(t, f.keeper.TaskBudget.Set(f.ctx, other, budget))
		require.NoError(t, f.keeper.openGatewayOrder(f.ctx, other, gateway, budget.QuotaDay))
		require.True(t, open(t, f.keeper, f.ctx, gateway))
	})
	// The rows do not depend on the fee rule, only on the native token.
	t.Run("fee rule 3 with the native token", func(t *testing.T) {
		dispatched3 := func(t *testing.T, native bool) (*dispatchFixture, *types.DispatchEntryV1, string) {
			f := newDispatchFixtureAtHeight(t, 121, func(p *types.TaskParamsV1) {
				session := p.Session
				*p = p.WithV1Recommended(1)
				p.Session = session
			})
			startV1Period(t, f)
			f.keeper.hubKeeper.(*econHub).native = native
			f.ctx = onEconDay(f.ctx, econTestDay)
			entry, result := f.recordResult(t, 0)
			require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, result.Status)
			return f, entry, f.hub.builders[0]
		}
		f, entry, gateway := dispatched3(t, true)
		raw, _, err := f.keeper.canonicalAddress("gateway", gateway)
		require.NoError(t, err)
		start := econTestDay * secondsPerDay
		for before, want := range map[uint64]bool{start: false, start + 1: true, ^uint64(0): true} {
			has, err := f.keeper.HasOpenGatewayOrders(f.ctx, raw, before)
			require.NoError(t, err)
			require.Equal(t, want, has, before)
		}
		require.NoError(t, f.keeper.RebuildGatewayOrders(f.ctx))
		require.True(t, open(t, f.keeper, f.ctx, gateway), "a second build adds no row")
		f.timeOutInference(t, entry)
		require.False(t, open(t, f.keeper, f.ctx, gateway))

		halted, entry, gateway := dispatched3(t, true)
		_, _, err = halted.keeper.ExpireTaskOnChainHalt(halted.ctx, entry.Record.TaskId, 1_000_000, 1_020_001)
		require.NoError(t, err)
		require.False(t, open(t, halted.keeper, halted.ctx, gateway))

		// An order in flight without rows, as before the upgrade, is counted once built.
		upgraded, entry, gateway := dispatched3(t, false)
		_, err = upgraded.keeper.HasOpenGatewayOrders(upgraded.ctx, raw, ^uint64(0))
		require.ErrorIs(t, err, types.ErrFeeRule5Unavailable)
		require.NoError(t, upgraded.keeper.RebuildGatewayOrders(upgraded.ctx))
		has, err := upgraded.keeper.Econ.OpenOrderGateway.Has(upgraded.ctx, types.NewTaskKey(entry.Record.TaskId))
		require.NoError(t, err)
		require.False(t, has, "nothing is written without the native token")
		require.NoError(t, upgraded.keeper.EnsureGatewayOrdersInvariant(upgraded.ctx))
		upgraded.keeper.hubKeeper.(*econHub).native = true
		require.NoError(t, upgraded.keeper.RebuildGatewayOrders(upgraded.ctx))
		require.True(t, open(t, upgraded.keeper, upgraded.ctx, gateway))
		upgraded.timeOutInference(t, entry)
		require.False(t, open(t, upgraded.keeper, upgraded.ctx, gateway))

		settled3 := func(t *testing.T) (*v1Fixture, string) {
			f := newV1FixtureUndispatched(t, false)
			f.keeper.hubKeeper.(v1HubStub).st.native = true
			require.NoError(t, f.keeper.RebuildGatewayOrders(f.ctx))
			budget, err := f.keeper.TaskBudget.Get(f.ctx, f.taskKey)
			require.NoError(t, err)
			require.Equal(t, types.TaskFeeRuleVersionV3, budget.FeeRuleVersion)
			require.True(t, open(t, f.keeper, f.ctx, budget.RoutingFeePayee))
			return f, budget.RoutingFeePayee
		}
		paid, gateway := settled3(t)
		paid.settleUnselected(t)
		require.False(t, open(t, paid.keeper, paid.ctx, gateway))

		cheated, gateway := settled3(t)
		cheated.dispatch(t, 5)
		cheated.verifiedReceipt(t, 10)
		cheated.drawWith(t, 10, types.BasisPointsMaximum, true)
		require.NoError(t, cheated.conclude(t, 60, V1AuditOutcome{Conclusion: types.AuditConclusionV1_AUDIT_CONCLUSION_V1_HARD_REJECT}))
		require.False(t, open(t, cheated.keeper, cheated.ctx, gateway))

		held, gateway := settled3(t)
		expire := held.heldTask(t) + types.RecommendedBillingAttestMaxHoldBlocks
		require.NoError(t, held.keeper.VerifierCandidateWindow.Remove(held.ctx, types.NewVerifyRoundKey(held.taskKey, types.VerifyRoundV1)))
		held.quietBlocks(t, expire, expire+uint64(types.V1QueueFailureQuarantineThreshold)-1)
		held.block(t, held.runQuarantineCycles(t, types.V1QueueKindV1_V1_QUEUE_KIND_V1_BILLING_HOLD))
		require.False(t, open(t, held.keeper, held.ctx, gateway))
	})
	t.Run("the accept time is the start of the day", func(t *testing.T) {
		f, entry, gateway := dispatched(t)
		raw, _, err := f.keeper.canonicalAddress("gateway", gateway)
		require.NoError(t, err)
		start := econTestDay * secondsPerDay
		for before, want := range map[uint64]bool{0: false, start - 1: false, start: false, start + 1: true, start + secondsPerDay: true} {
			has, err := f.keeper.HasOpenGatewayOrders(f.ctx, raw, before)
			require.NoError(t, err)
			require.Equal(t, want, has, before)
		}
		// Rebuilt from the tasks, as an import does, the rows are the same.
		key := types.NewTaskKey(entry.Record.TaskId)
		row, err := f.keeper.Econ.OpenOrderGateway.Get(f.ctx, key)
		require.NoError(t, err)
		require.NoError(t, f.keeper.closeGatewayOrder(f.ctx, key))
		require.Error(t, f.keeper.EnsureGatewayOrdersInvariant(f.ctx))
		require.NoError(t, f.keeper.RebuildGatewayOrders(f.ctx))
		rebuilt, err := f.keeper.Econ.OpenOrderGateway.Get(f.ctx, key)
		require.NoError(t, err)
		require.Equal(t, row, rebuilt)
		require.True(t, open(t, f.keeper, f.ctx, gateway))
	})
	t.Run("a stale row is caught", func(t *testing.T) {
		f, _ := settled(t)
		require.NoError(t, f.keeper.setGatewayOrder(f.ctx, types.NewTaskKey(bytes32(0x5a)), v1TestAddress(0xd1), 3))
		require.Error(t, f.keeper.EnsureGatewayOrdersInvariant(f.ctx))
	})
}
