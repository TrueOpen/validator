package types

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestReceiptWindowParams(t *testing.T) {
	base := DefaultTaskParams().WithV1Recommended(2)
	require.NoError(t, base.Validate())
	require.True(t, base.Verification.receiptWindowFieldsUnset())
	require.ErrorContains(t, base.WithRecommendedReceiptWindow().Validate(), "fee_rule_version 5")
	on := base.WithFeeRuleV5().WithRecommendedReceiptWindow()
	require.NoError(t, on.Validate())

	for name, change := range map[string]func(*TaskParamsV1){
		"window alone":         func(p *TaskParamsV1) { p.Verification.UnsubmittedGatewayShareRule = 0 },
		"destination alone":    func(p *TaskParamsV1) { p.Verification.ReceiptWorkerWindowBlocks = 0 },
		"unknown destination":  func(p *TaskParamsV1) { p.Verification.UnsubmittedGatewayShareRule = 2 },
		"window too short":     func(p *TaskParamsV1) { p.Verification.ReceiptWorkerWindowBlocks = 49 },
		"immediate settlement": func(p *TaskParamsV1) { p.Fee.ImmediateSettlementEnabled = true },
	} {
		p := on
		change(&p)
		require.Error(t, p.Validate(), name)
	}
}

func TestReceiptWindowCanonicalFields(t *testing.T) {
	require.Nil(t, receiptWindowCanonicalFields(VerificationParamsV1{}))
	require.NotEqual(t, receiptWindowCanonicalFields(VerificationParamsV1{ReceiptWorkerWindowBlocks: 150, UnsubmittedGatewayShareRule: 1}),
		receiptWindowCanonicalFields(VerificationParamsV1{ReceiptWorkerWindowBlocks: 151, UnsubmittedGatewayShareRule: 1}))
	require.NotEqual(t, receiptWindowCanonicalFields(VerificationParamsV1{ReceiptWorkerWindowBlocks: 150, UnsubmittedGatewayShareRule: 1}),
		receiptWindowCanonicalFields(VerificationParamsV1{ReceiptWorkerWindowBlocks: 150}))
}

func TestBuilderReceiptWindowEnd(t *testing.T) {
	off := VerificationParamsV1{}
	require.Equal(t, uint64(1_000), off.BuilderReceiptWindowEnd(10, 1_000))
	on := VerificationParamsV1{ReceiptWorkerWindowBlocks: 150}
	require.Equal(t, uint64(850), on.BuilderReceiptWindowEnd(10, 1_000))
	require.Equal(t, uint64(150), on.BuilderReceiptWindowEnd(100, 200), "a short timeout is halved")
	require.Equal(t, uint64(200), on.BuilderReceiptWindowEnd(200, 200))
}

func TestGatewayShareDestinationNeedsFeeRule5(t *testing.T) {
	require.ErrorContains(t, requireNoFeeRule5Plan(SettlementPlanV1{FeeRuleVersion: 3, GatewayFeeToSecurityFund: true}), "fee rule 5 field")
	require.ErrorContains(t, requireNoFeeRule5Settlement(TaskSettlementState{FeeRuleVersion: 3, GatewayFeeToSecurityFund: true}), "fee rule 5 field")
}
