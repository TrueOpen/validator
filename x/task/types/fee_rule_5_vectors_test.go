package types_test

import (
	"encoding/hex"
	"encoding/json"
	"math/rand"
	"os"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	shared "github.com/TrueOpen/node/x/shared/types"
	tasktypes "github.com/TrueOpen/node/x/task/types"
)

func feeRule5VectorPlan(t *testing.T) tasktypes.SettlementPlanV1 {
	t.Helper()
	return tasktypes.SettlementPlanV1{
		TaskId: settlementHash(t, repeatHex("11", 32)), SettlementId: settlementHash(t, repeatHex("bb", 32)),
		FeeRuleVersion: tasktypes.TaskFeeRuleVersionV5, EffectiveVerifyRound: 1, GeneratedTokenCount: 1000, WorkUnit: 1000,
		WorkerGross: shared.NewAmount(98_000_000), WorkerMaintenance: shared.NewAmount(0), WorkerNet: shared.NewAmount(98_000_000),
		VerifierSlotGross:     shared.NewAmount(0),
		GasReimbursements:     []tasktypes.TaskGasReimbursementV1{settlementVectorGasItem(t)},
		GasReimbursementsHash: settlementHash(t, "2b0307c665550120236cb703ef2acc083eb30573d886fed71eba267e00f5b1e3"),
		MaintenanceFee:        shared.NewAmount(0), RefundAmount: shared.NewAmount(18_199_980), OriginalReservedAmount: shared.NewAmount(133_200_000),
		SettlementFactsHash: settlementHash(t, repeatHex("dd", 32)), TaskRoundSummaryHash: settlementHash(t, repeatHex("cd", 32)),
		SettlementBillHash: settlementHash(t, repeatHex("ab", 32)),
		ComputeAmount:      shared.NewAmount(100_000_000), InQuotaAmount: shared.NewAmount(40_000_000),
		FeeInQuotaBps: 600, FeeOverQuotaBps: 2_100, ProtocolFee: shared.NewAmount(15_000_000),
		GatewayFeeBps: 25, GatewayFeePayee: settlementAddress(t, revenueAddress1), GatewayFee: shared.NewAmount(250_000),
		ValidatorFeeBps: 25, ValidatorFee: shared.NewAmount(250_000), TreasuryFee: shared.NewAmount(14_500_000),
		VerifyShareBps: 200, VerifyPoolAmount: shared.NewAmount(2_000_000), ChannelAddress: settlementAddress(t, revenueAddress2),
	}
}

func planDigest(t *testing.T, plan tasktypes.SettlementPlanV1) string {
	t.Helper()
	digest, err := tasktypes.SettlementPlanHash("trueopen-golden-1", plan)
	require.NoError(t, err)
	return hex.EncodeToString(digest[:])
}

func TestSettlementPlanHashV3MatchesWireVector(t *testing.T) {
	vector := loadSettlementVector(t, "settlement_plan_v3")
	require.Equal(t, shared.DomainSettlementPlanV3, vector.Domain)
	plan := feeRule5VectorPlan(t)
	require.NoError(t, tasktypes.CheckFeeRule5Plan(plan))
	require.Equal(t, vector.DigestHex, planDigest(t, plan))

	flip := func(address string) string {
		raw, err := hex.DecodeString(address)
		require.NoError(t, err)
		raw[len(raw)-1] ^= 1
		return settlementAddress(t, hex.EncodeToString(raw))
	}
	for name, change := range map[string]func(*tasktypes.SettlementPlanV1){
		"conservation.short_reserve": func(p *tasktypes.SettlementPlanV1) { p.OriginalReservedAmount = shared.NewAmount(133_199_999) },
		"channel.absent":             func(p *tasktypes.SettlementPlanV1) { p.ChannelAddress = "" },
		"field.settlement_plan.worker_maintenance.atomic_units": func(p *tasktypes.SettlementPlanV1) {
			p.WorkerMaintenance = shared.NewAmount(1)
		},
		"field.settlement_plan.compute_amount.atomic_units":     func(p *tasktypes.SettlementPlanV1) { p.ComputeAmount = shared.NewAmount(100_000_001) },
		"field.settlement_plan.in_quota_amount.atomic_units":    func(p *tasktypes.SettlementPlanV1) { p.InQuotaAmount = shared.NewAmount(40_000_001) },
		"field.settlement_plan.fee_in_quota_bps":                func(p *tasktypes.SettlementPlanV1) { p.FeeInQuotaBps++ },
		"field.settlement_plan.fee_over_quota_bps":              func(p *tasktypes.SettlementPlanV1) { p.FeeOverQuotaBps++ },
		"field.settlement_plan.protocol_fee.atomic_units":       func(p *tasktypes.SettlementPlanV1) { p.ProtocolFee = shared.NewAmount(15_000_001) },
		"field.settlement_plan.gateway_fee_bps":                 func(p *tasktypes.SettlementPlanV1) { p.GatewayFeeBps++ },
		"field.settlement_plan.gateway_fee_payee":               func(p *tasktypes.SettlementPlanV1) { p.GatewayFeePayee = flip(revenueAddress1) },
		"field.settlement_plan.gateway_fee.atomic_units":        func(p *tasktypes.SettlementPlanV1) { p.GatewayFee = shared.NewAmount(250_001) },
		"field.settlement_plan.validator_fee_bps":               func(p *tasktypes.SettlementPlanV1) { p.ValidatorFeeBps++ },
		"field.settlement_plan.validator_fee.atomic_units":      func(p *tasktypes.SettlementPlanV1) { p.ValidatorFee = shared.NewAmount(250_001) },
		"field.settlement_plan.treasury_fee.atomic_units":       func(p *tasktypes.SettlementPlanV1) { p.TreasuryFee = shared.NewAmount(14_500_001) },
		"field.settlement_plan.verify_share_bps":                func(p *tasktypes.SettlementPlanV1) { p.VerifyShareBps++ },
		"field.settlement_plan.verify_pool_amount.atomic_units": func(p *tasktypes.SettlementPlanV1) { p.VerifyPoolAmount = shared.NewAmount(2_000_001) },
		"field.settlement_plan.channel_address":                 func(p *tasktypes.SettlementPlanV1) { p.ChannelAddress = flip(revenueAddress2) },
	} {
		t.Run(name, func(t *testing.T) {
			changed := feeRule5VectorPlan(t)
			change(&changed)
			require.Equal(t, settlementMutationDigest(t, "settlement_plan_v3", name), planDigest(t, changed))
		})
	}
}

// The destination of the gateway fee is in the hash only when it is the security
// fund, and survives the way through the settlement row.
func TestSettlementPlanHashOfTheSecurityFundShare(t *testing.T) {
	plan := feeRule5VectorPlan(t)
	recorder := planDigest(t, plan)
	plan.GatewayFeeToSecurityFund = true
	toFund := planDigest(t, plan)
	require.NotEqual(t, recorder, toFund)

	var row tasktypes.TaskSettlementState
	tasktypes.CopyFeeRule5PlanFields(&row, plan)
	rebuilt := feeRule5VectorPlan(t)
	tasktypes.CopyFeeRule5SettlementFields(&rebuilt, row)
	require.Equal(t, toFund, planDigest(t, rebuilt))
}

func TestSettlementPlanV3RefusesWhatTheVectorRefuses(t *testing.T) {
	address := settlementAddress(t, revenueAddress1)
	for name, change := range map[string]func(*tasktypes.SettlementPlanV1){
		"gateway payee absent":     func(p *tasktypes.SettlementPlanV1) { p.GatewayFeePayee = "" },
		"fee rule 3":               func(p *tasktypes.SettlementPlanV1) { p.FeeRuleVersion = 3 },
		"fee rule 4":               func(p *tasktypes.SettlementPlanV1) { p.FeeRuleVersion = 4 },
		"fee rule 6":               func(p *tasktypes.SettlementPlanV1) { p.FeeRuleVersion = 6 },
		"in quota above compute":   func(p *tasktypes.SettlementPlanV1) { p.InQuotaAmount = shared.NewAmount(100_000_001) },
		"maintenance fee":          func(p *tasktypes.SettlementPlanV1) { p.MaintenanceFee = shared.NewAmount(1) },
		"worker verify share":      func(p *tasktypes.SettlementPlanV1) { p.WorkerVerifyShareGross = shared.NewAmount(1) },
		"unpaid seats":             func(p *tasktypes.SettlementPlanV1) { p.UnpaidSeatTotal = shared.NewAmount(1) },
		"routing fee bps":          func(p *tasktypes.SettlementPlanV1) { p.RoutingFeeBps = 1 },
		"routing fee payee":        func(p *tasktypes.SettlementPlanV1) { p.RoutingFeePayee = address },
		"routing fee":              func(p *tasktypes.SettlementPlanV1) { p.RoutingFee = shared.NewAmount(1) },
		"model revenue bps":        func(p *tasktypes.SettlementPlanV1) { p.ModelRevenueBps = 1 },
		"model revenue payee":      func(p *tasktypes.SettlementPlanV1) { p.ModelRevenuePayee = address },
		"model revenue":            func(p *tasktypes.SettlementPlanV1) { p.ModelRevenue = shared.NewAmount(1) },
		"channel is not canonical": func(p *tasktypes.SettlementPlanV1) { p.ChannelAddress = "x" },
	} {
		t.Run(name, func(t *testing.T) {
			plan := feeRule5VectorPlan(t)
			change(&plan)
			_, err := tasktypes.SettlementPlanHash("trueopen-golden-1", plan)
			require.Error(t, err)
		})
	}
}

func TestFeeRule5SettlementItemsAddUpToTheReservation(t *testing.T) {
	plan := feeRule5VectorPlan(t)
	worker, owner := settlementAddress(t, repeatHex("0a", 20)), settlementAddress(t, repeatHex("0b", 20))
	items, err := tasktypes.SettlementItems(plan, worker, owner, true)
	require.NoError(t, err)
	total, last := uint64(0), int32(0)
	kinds := []string{}
	for _, item := range items {
		value, err := shared.ParseAmount(item.Amount)
		require.NoError(t, err)
		total += value
		require.GreaterOrEqual(t, int32(item.Kind), last)
		last = int32(item.Kind)
		kinds = append(kinds, item.Kind.String()[len("SETTLEMENT_ITEM_KIND_V1_"):])
	}
	require.Equal(t, uint64(133_200_000), total)
	require.Subset(t, kinds, []string{"WORKER_INFERENCE", "REFUND", "GATEWAY_FEE", "VALIDATOR_FEE", "TREASURY_FEE", "VERIFY_POOL"})
	require.True(t, items[0].HeldForBatch)
	require.Equal(t, shared.NewAmount(98_000_000), items[0].Amount)
}

func TestTaskOrderCostsFeeRule5MatchesWireVectors(t *testing.T) {
	raw, err := os.ReadFile("testdata/fee_rule_5_economics_v1.json")
	require.NoError(t, err)
	var fixture struct {
		Cases []struct {
			Name   string `json:"name"`
			Inputs struct {
				MaxOutputTokens string `json:"max_output_tokens"`
				PriceBid        string `json:"price_bid"`
				VerifyRatioBps  uint32 `json:"verify_ratio_bps"`
				InQuota         uint32 `json:"fee_in_quota_bps"`
				OverQuota       uint32 `json:"fee_over_quota_bps"`
				TxFeeReserve    string `json:"tx_fee_reserve"`
				MaxFee          string `json:"max_fee"`
			} `json:"inputs"`
			Expect         string `json:"expect"`
			ComputeMax     string `json:"compute_max"`
			VerifyMax      string `json:"verify_max"`
			WorkerMax      string `json:"worker_max"`
			OrderValue     string `json:"order_value"`
			ProtocolFeeMax string `json:"protocol_fee_max"`
		} `json:"cases"`
	}
	require.NoError(t, json.Unmarshal(raw, &fixture))
	require.Len(t, fixture.Cases, 8)
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			tokens, err := strconv.ParseUint(tc.Inputs.MaxOutputTokens, 10, 64)
			require.NoError(t, err)
			order := tasktypes.TaskOrderV3{
				PriceBid: shared.Amount{AtomicUnits: tc.Inputs.PriceBid}, MaxFee: shared.Amount{AtomicUnits: tc.Inputs.MaxFee},
				TxFeeReserve: shared.Amount{AtomicUnits: tc.Inputs.TxFeeReserve},
			}
			order.GenerationParams.MaxOutputTokens = tokens
			costs, err := tasktypes.TaskOrderCostsFeeRule5(order, tasktypes.FeeRuleV5Rates{
				InQuotaBps: tc.Inputs.InQuota, OverQuotaBps: tc.Inputs.OverQuota, VerifyShareBps: tc.Inputs.VerifyRatioBps,
			})
			if tc.Expect == "reject" {
				require.Error(t, err)
				return
			}
			require.Equal(t, "accept", tc.Expect)
			require.NoError(t, err)
			require.Equal(t, tc.OrderValue, costs.OrderValue.AtomicUnits)
			require.Equal(t, tc.ComputeMax, costs.OrderValue.AtomicUnits)
			require.Equal(t, tc.VerifyMax, costs.VerifyMax.AtomicUnits)
			require.Equal(t, tc.WorkerMax, costs.WorkerMax.AtomicUnits)
			require.Equal(t, tc.ProtocolFeeMax, costs.ProtocolFeeMax.AtomicUnits)
		})
	}
}

func TestFeeRule5ParamsBounds(t *testing.T) {
	good := tasktypes.DefaultTaskParams().WithV1Recommended(1).WithFeeRuleV5()
	require.NoError(t, good.Validate())
	require.Equal(t, tasktypes.TaskFeeRuleVersionV3, tasktypes.DefaultTaskParams().Fee.FeeRuleVersion, "the default stays on fee rule 3")
	for name, change := range map[string]func(*tasktypes.TaskFeeParamsV1){
		"maintenance":       func(p *tasktypes.TaskFeeParamsV1) { p.MaintenanceRateBps = 1 },
		"routing":           func(p *tasktypes.TaskFeeParamsV1) { p.RoutingFeeBps = 1 },
		"model revenue":     func(p *tasktypes.TaskFeeParamsV1) { p.ModelRevenueBps = 1 },
		"rate sum":          func(p *tasktypes.TaskFeeParamsV1) { p.GatewayFeeBps, p.ValidatorFeeBps = 5_001, 5_000 },
		"rate overflow":     func(p *tasktypes.TaskFeeParamsV1) { p.GatewayFeeBps, p.ValidatorFeeBps = 1<<31, 1<<31 },
		"exposure":          func(p *tasktypes.TaskFeeParamsV1) { p.ImmediateExposureBps = 10_001 },
		"no renewal limit":  func(p *tasktypes.TaskFeeParamsV1) { p.RenewalMaxAmount = shared.NewAmount(0) },
		"no renewal window": func(p *tasktypes.TaskFeeParamsV1) { p.RenewalWindowSeconds = 0 },
		"renewal amount":    func(p *tasktypes.TaskFeeParamsV1) { p.RenewalMaxAmount = shared.Amount{AtomicUnits: "01"} },
		"fee rule 4":        func(p *tasktypes.TaskFeeParamsV1) { p.FeeRuleVersion = 4 },
	} {
		t.Run(name, func(t *testing.T) {
			params := good
			change(&params.Fee)
			require.Error(t, params.Validate())
		})
	}
	require.NoError(t, tasktypes.ValidateFeeRule5NodeRates(25, 25, 600, 2_100))
	require.NoError(t, tasktypes.ValidateFeeRule5NodeRates(0, 0, 0, 0))
	require.Error(t, tasktypes.ValidateFeeRule5NodeRates(25, 25, 50, 2_100), "equal rates lose a unit to rounding")
	require.Error(t, tasktypes.ValidateFeeRule5NodeRates(25, 25, 2_100, 49))
}

// Random plans built from the split conserve to the unit, and moving one unit of
// any part breaks the check.
func TestCheckFeeRule5PlanRandom(t *testing.T) {
	rng := rand.New(rand.NewSource(5))
	for i := 0; i < 5_000; i++ {
		rates := tasktypes.FeeRuleV5Rates{
			InQuotaBps: uint32(rng.Intn(10_001)), OverQuotaBps: uint32(rng.Intn(10_001)), GatewayBps: uint32(rng.Intn(100)),
			ValidatorBps: uint32(rng.Intn(100)), VerifyShareBps: uint32(rng.Intn(10_001)),
		}
		if rates.Validate() != nil {
			continue
		}
		gross := rng.Uint64() >> (4 + rng.Intn(60))
		split, err := tasktypes.FeeRuleV5Split(gross, rng.Uint64()>>rng.Intn(64), rates)
		require.NoError(t, err)
		refund := rng.Uint64() >> 8
		plan := feeRule5VectorPlan(t)
		plan.GasReimbursements = nil
		plan.WorkerGross, plan.WorkerNet = shared.NewAmount(split.Inference), shared.NewAmount(split.Inference)
		plan.ComputeAmount, plan.InQuotaAmount = shared.NewAmount(split.Gross), shared.NewAmount(split.InQuota)
		plan.ProtocolFee, plan.GatewayFee = shared.NewAmount(split.TotalFee), shared.NewAmount(split.Gateway)
		plan.ValidatorFee, plan.TreasuryFee = shared.NewAmount(split.Validator), shared.NewAmount(split.Treasury)
		plan.VerifyPoolAmount = shared.NewAmount(split.Verify)
		plan.RefundAmount, plan.OriginalReservedAmount = shared.NewAmount(refund), shared.NewAmount(split.UserPays+refund)
		require.NoError(t, tasktypes.CheckFeeRule5Plan(plan))
		plan.TreasuryFee = shared.NewAmount(split.Treasury + 1)
		require.Error(t, tasktypes.CheckFeeRule5Plan(plan))
		plan.TreasuryFee, plan.RefundAmount = shared.NewAmount(split.Treasury), shared.NewAmount(refund+1)
		require.Error(t, tasktypes.CheckFeeRule5Plan(plan))
	}
}
