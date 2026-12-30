package types_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	shared "github.com/TrueOpen/node/x/shared/types"
	tasktypes "github.com/TrueOpen/node/x/task/types"
)

func waivedRule3Plan(t *testing.T) tasktypes.SettlementPlanV1 {
	t.Helper()
	plan := feeRule3VectorPlan(t)
	plan.WorkerGross, plan.WorkerMaintenance, plan.WorkerNet = shared.NewAmount(100_000), shared.NewAmount(500), shared.NewAmount(99_500)
	plan.WorkerVerifyShareGross, plan.WorkerVerifyShareMaintenance = shared.NewAmount(0), shared.NewAmount(0)
	plan.MaintenanceFee, plan.RefundAmount = shared.NewAmount(500), shared.NewAmount(54_680)
	plan.WaivedVerifyShare = shared.NewAmount(20_000)
	return plan
}

func waivedRule5Plan(t *testing.T) tasktypes.SettlementPlanV1 {
	t.Helper()
	plan := feeRule5VectorPlan(t)
	plan.VerifyPoolAmount, plan.RefundAmount = shared.NewAmount(0), shared.NewAmount(20_199_980)
	plan.WaivedVerifyShare = shared.NewAmount(2_000_000)
	return plan
}

// A waived verify share is in the plan hash only when it is not zero, so that a plan
// without one keeps the hash it had before the field existed.
func TestWaivedVerifyShareMatchesWireVectors(t *testing.T) {
	for name, plan := range map[string]func(*testing.T) tasktypes.SettlementPlanV1{
		"settlement_plan_v2": feeRule3VectorPlan, "settlement_plan_v3": feeRule5VectorPlan,
	} {
		before := loadSettlementVector(t, name).DigestHex
		require.Equal(t, before, loadSettlementVector(t, name+"_waived_zero").DigestHex)
		zero := plan(t)
		require.Equal(t, before, planDigest(t, zero), "unset")
		zero.WaivedVerifyShare = shared.NewAmount(0)
		require.Equal(t, before, planDigest(t, zero), "zero")
	}
	for name, plan := range map[string]func(*testing.T) tasktypes.SettlementPlanV1{
		"settlement_plan_v2_waived": waivedRule3Plan, "settlement_plan_v3_waived": waivedRule5Plan,
	} {
		require.Equal(t, loadSettlementVector(t, name).DigestHex, planDigest(t, plan(t)), name)
		changed := plan(t)
		changed.WaivedVerifyShare = shared.NewAmount(mustParse(t, changed.WaivedVerifyShare) + 1)
		require.Equal(t, settlementMutationDigest(t, name, "field.settlement_plan.waived_verify_share.atomic_units"), planDigest(t, changed), name)
	}
	both := waivedRule5Plan(t)
	both.GatewayFeeToSecurityFund = true
	require.Equal(t, loadSettlementVector(t, "settlement_plan_v3_waived_gateway_fee_to_security_fund").DigestHex, planDigest(t, both), "field 43 before field 44")
	require.NoError(t, tasktypes.CheckFeeRule5Plan(waivedRule5Plan(t)))

	// It survives the way through the settlement row.
	var row tasktypes.TaskSettlementState
	tasktypes.CopyFeeRule5PlanFields(&row, waivedRule5Plan(t))
	rebuilt := waivedRule5Plan(t)
	rebuilt.WaivedVerifyShare = shared.NewAmount(0)
	tasktypes.CopyFeeRule5SettlementFields(&rebuilt, row)
	require.Equal(t, planDigest(t, waivedRule5Plan(t)), planDigest(t, rebuilt))
}

func mustParse(t *testing.T, amount shared.Amount) uint64 {
	t.Helper()
	value, err := shared.ParseAmount(amount)
	require.NoError(t, err)
	return value
}

func TestWaivedVerifyShareIsRefusedWhereItCannotBe(t *testing.T) {
	plan := feeRule3VectorPlan(t)
	plan.FeeRuleVersion, plan.WaivedVerifyShare = tasktypes.TaskFeeRuleVersionV2, shared.NewAmount(1)
	_, err := tasktypes.SettlementPlanHash("trueopen-golden-1", plan)
	require.Error(t, err, "fee rule 2 does not frame it")

	for name, change := range map[string]func(*tasktypes.SettlementPlanV1){
		"and charged":              func(p *tasktypes.SettlementPlanV1) { p.VerifyPoolAmount = shared.NewAmount(2_000_000) },
		"above the refund":         func(p *tasktypes.SettlementPlanV1) { p.WaivedVerifyShare = shared.NewAmount(20_199_981) },
		"not part of the price":    func(p *tasktypes.SettlementPlanV1) { p.WaivedVerifyShare = shared.NewAmount(1_999_999) },
		"not returned to the user": func(p *tasktypes.SettlementPlanV1) { p.RefundAmount = shared.NewAmount(18_199_980) },
	} {
		t.Run(name, func(t *testing.T) {
			plan := waivedRule5Plan(t)
			change(&plan)
			require.Error(t, tasktypes.CheckFeeRule5Plan(plan))
		})
	}
}

func TestSettledVerifyFeeIsWhatReachedThePool(t *testing.T) {
	for name, tc := range map[string]struct {
		row  tasktypes.TaskSettlementState
		want uint64
	}{
		"fee rule 3":        {tasktypes.TaskSettlementState{FeeRuleVersion: 3, UnpaidSeatTotal: shared.NewAmount(50)}, 50},
		"fee rule 5":        {tasktypes.TaskSettlementState{FeeRuleVersion: 5, UnpaidSeatTotal: shared.NewAmount(0), VerifyPoolAmount: shared.NewAmount(4)}, 4},
		"waived":            {tasktypes.TaskSettlementState{FeeRuleVersion: 5, VerifyPoolAmount: shared.NewAmount(0), WaivedVerifyShare: shared.NewAmount(4)}, 0},
		"before the fields": {tasktypes.TaskSettlementState{FeeRuleVersion: 2}, 0},
	} {
		got, err := tasktypes.SettledVerifyFee(tc.row)
		require.NoError(t, err, name)
		require.Equal(t, tc.want, got, name)
	}
}
