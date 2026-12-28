package types

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestReceiptWindowParams(t *testing.T) {
	base := DefaultTaskParams().WithV1Recommended(2)
	require.NoError(t, base.Validate())
	require.True(t, base.Verification.receiptWindowFieldsUnset())
	require.NoError(t, base.WithRecommendedReceiptWindow().Validate(), "no fee rule is needed: the share stays with the recorder")
	on := base.WithFeeRuleV5().WithRecommendedReceiptWindow()
	require.NoError(t, on.Validate())

	for name, change := range map[string]func(*TaskParamsV1){
		"window alone":   func(p *TaskParamsV1) { p.Verification.ReceiptPendingBlocks = 0 },
		"wait alone":     func(p *TaskParamsV1) { p.Verification.ReceiptWorkerWindowBlocks = 0 },
		"wait too short": func(p *TaskParamsV1) { p.Verification.ReceiptPendingBlocks = 149 },
		"wait too long":  func(p *TaskParamsV1) { p.Verification.ReceiptPendingBlocks = ReceiptPendingMaximum + 1 },
		"destination": func(p *TaskParamsV1) {
			p.Verification.UnsubmittedGatewayShareRule = UnsubmittedGatewayShareSecurityFund
		},
		"window too short":          func(p *TaskParamsV1) { p.Verification.ReceiptWorkerWindowBlocks = 49 },
		"evidence kept too briefly": func(p *TaskParamsV1) { p.Evidence.MaxEvidenceRetentionBlocks = 53_999 },
		"immediate settlement":      func(p *TaskParamsV1) { p.Fee.ImmediateSettlementEnabled = true },
	} {
		p := on
		change(&p)
		require.Error(t, p.Validate(), name)
	}
}

func TestReceiptWindowNeedsTheEvidenceRetention(t *testing.T) {
	off := DefaultTaskParams().WithV1Recommended(2)
	require.Less(t, off.Evidence.MaxEvidenceRetentionBlocks, ReceiptWindowEvidenceRetentionMinimum)
	require.NoError(t, off.Validate(), "the rule is off")
	for _, blocks := range []uint64{14_400, 53_999} {
		off.Evidence.MaxEvidenceRetentionBlocks = blocks
		require.NoError(t, off.Validate(), "the rule is off")
	}
	on := off.WithRecommendedReceiptWindow()
	require.Equal(t, uint64(54_000), on.Evidence.MaxEvidenceRetentionBlocks)
	require.NoError(t, on.Validate())
	on.Evidence.MaxEvidenceRetentionBlocks = 53_999
	require.ErrorContains(t, on.Validate(), "evidence.max_evidence_retention_blocks must be at least 54000")
	off.Evidence.MaxEvidenceRetentionBlocks = 216_000
	require.Equal(t, uint64(216_000), off.WithRecommendedReceiptWindow().Evidence.MaxEvidenceRetentionBlocks, "a longer retention is kept")
}

func TestReceiptWindowCanonicalFields(t *testing.T) {
	require.Nil(t, receiptWindowCanonicalFields(VerificationParamsV1{}))
	require.NotEqual(t, receiptWindowCanonicalFields(VerificationParamsV1{ReceiptWorkerWindowBlocks: 150, UnsubmittedGatewayShareRule: 1}),
		receiptWindowCanonicalFields(VerificationParamsV1{ReceiptWorkerWindowBlocks: 151, UnsubmittedGatewayShareRule: 1}))
	require.NotEqual(t, receiptWindowCanonicalFields(VerificationParamsV1{ReceiptWorkerWindowBlocks: 150, UnsubmittedGatewayShareRule: 1}),
		receiptWindowCanonicalFields(VerificationParamsV1{ReceiptWorkerWindowBlocks: 150}))
	require.Len(t, receiptWindowCanonicalFields(VerificationParamsV1{ReceiptWorkerWindowBlocks: 150}), 3)
	require.Len(t, receiptWindowCanonicalFields(VerificationParamsV1{ReceiptWorkerWindowBlocks: 150, ReceiptPendingBlocks: 9_000}), 3, "field 238 is framed apart")
	require.Nil(t, receiptPendingCanonicalFields(VerificationParamsV1{ReceiptWorkerWindowBlocks: 150}))
	require.Len(t, receiptPendingCanonicalFields(VerificationParamsV1{ReceiptPendingBlocks: 9_000}), 2)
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
