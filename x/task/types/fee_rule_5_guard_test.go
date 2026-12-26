package types

import (
	"testing"

	"github.com/stretchr/testify/require"

	shared "github.com/TrueOpen/node/x/shared/types"
)

func TestFeeRule5FieldsAreRefused(t *testing.T) {
	const want = "fee rule 5 is not supported"
	require.NoError(t, requireNoFeeRule5Params(TaskFeeParamsV1{}))
	require.NoError(t, requireNoFeeRule5Params(TaskFeeParamsV1{RenewalMaxAmount: shared.NewAmount(0)}))
	fee := DefaultTaskParams().Fee
	fee.GatewayFeeBps = 25
	require.ErrorContains(t, validateFeeParams(fee, false), want)
	require.ErrorContains(t, requireNoFeeRule5Params(TaskFeeParamsV1{ImmediateSettlementEnabled: true}), want)

	require.ErrorContains(t, ValidateTaskBudgetFeeRule(TaskBudgetState{FeeRuleVersion: 3, QuotaReserved: shared.NewAmount(1)}), want)
	require.ErrorContains(t, ValidateTaskSettlementFeeRule(TaskSettlementState{FeeRuleVersion: 3, ChannelAddress: "x"}), want)
	_, err := SettlementPlanHash("chain", SettlementPlanV1{SettlementId: make([]byte, 32), FeeRuleVersion: 3, TreasuryFee: shared.NewAmount(1)})
	require.Error(t, err)
	require.ErrorContains(t, requireNoFeeRule5Plan(SettlementPlanV1{TreasuryFee: shared.NewAmount(1)}), want)
	require.ErrorContains(t, GenesisState{FeeRule_5: &FeeRule5GenesisState{}}.Validate(), "not supported")
}
