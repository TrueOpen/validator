package types

import (
	"fmt"

	shared "github.com/TrueOpen/node/x/shared/types"
)

// Receipts the Worker submits itself, VerificationParamsV1 230 and 231. A Task
// Builder submits a receipt of anchor commitment schema version 3 until
// receipt_worker_window_blocks before the inference deadline; after that height
// the Worker may submit it as well.
const (
	// UnsubmittedGatewayShareRecorder pays the gateway share to the Task Builder
	// that recorded the order, whoever submitted the receipt.
	UnsubmittedGatewayShareRecorder = uint32(0)
	// UnsubmittedGatewayShareSecurityFund sends it to the security fund when the
	// Worker did what the Task Builders left undone.
	UnsubmittedGatewayShareSecurityFund = uint32(1)

	// Recommended values, set by genesis or governance
	// (WithRecommendedReceiptWindow). No Default* value changes.
	RecommendedReceiptWorkerWindowBlocks = uint64(150)
	RecommendedUnsubmittedGatewayShare   = UnsubmittedGatewayShareSecurityFund

	receiptWorkerWindowMinimum = uint64(50)
)

// WithRecommendedReceiptWindow lets a Worker submit its own receipt at the
// recommended values. It is not part of WithV1Recommended.
func (p TaskParamsV1) WithRecommendedReceiptWindow() TaskParamsV1 {
	p.Verification.ReceiptWorkerWindowBlocks = RecommendedReceiptWorkerWindowBlocks
	p.Verification.UnsubmittedGatewayShareRule = RecommendedUnsubmittedGatewayShare
	return p
}

// ReceiptWindowOn reports whether the Task Builders' receipt window ends before
// the inference deadline.
func (v VerificationParamsV1) ReceiptWindowOn() bool { return v.ReceiptWorkerWindowBlocks != 0 }

// BuilderReceiptWindowEnd is the last height of the Task Builders' receipt
// window of a task recorded at recordHeight: receipt_worker_window_blocks before
// its inference deadline. A Profile whose inference timeout is short keeps at
// least half of it for the Task Builders. With the rule off it is the deadline.
func (v VerificationParamsV1) BuilderReceiptWindowEnd(recordHeight, inferDeadline uint64) uint64 {
	if !v.ReceiptWindowOn() || recordHeight >= inferDeadline {
		return inferDeadline
	}
	return inferDeadline - min(v.ReceiptWorkerWindowBlocks, (inferDeadline-recordHeight)/2)
}

func (v VerificationParamsV1) receiptWindowFieldsUnset() bool {
	return v.ReceiptWorkerWindowBlocks == 0 && v.UnsubmittedGatewayShareRule == 0
}

// validateReceiptWindow checks fields 230 and 231 against each other and the
// rest of the body.
func (p TaskParamsV1) validateReceiptWindow() error {
	v := p.Verification
	if v.receiptWindowFieldsUnset() {
		return nil
	}
	if !v.ReceiptWindowOn() || v.UnsubmittedGatewayShareRule != UnsubmittedGatewayShareSecurityFund {
		return fmt.Errorf("verification.receipt_worker_window_blocks and verification.unsubmitted_gateway_share_rule %d must be set together", UnsubmittedGatewayShareSecurityFund)
	}
	if v.ReceiptWorkerWindowBlocks < receiptWorkerWindowMinimum || v.ReceiptWorkerWindowBlocks > v1YearBlocks {
		return fmt.Errorf("verification.receipt_worker_window_blocks must be 0 or in [%d, %d]", receiptWorkerWindowMinimum, v1YearBlocks)
	}
	if !v.V1ProtocolEnabled {
		return fmt.Errorf("verification.receipt_worker_window_blocks requires verification.v1_protocol_enabled")
	}
	if p.Fee.FeeRuleVersion != TaskFeeRuleVersionV5 {
		return fmt.Errorf("verification.unsubmitted_gateway_share_rule %d requires fee_rule_version %d", UnsubmittedGatewayShareSecurityFund, TaskFeeRuleVersionV5)
	}
	if p.Fee.ImmediateSettlementEnabled {
		return fmt.Errorf("verification.receipt_worker_window_blocks and fee.immediate_settlement_enabled must not both be on")
	}
	return nil
}

// receiptWindowCanonicalFields frames fields 230 and 231 after field 215, and
// nothing while both are unset. The leading field number keeps the group apart
// from any other optional group.
func receiptWindowCanonicalFields(v VerificationParamsV1) []shared.CanonicalFieldV1 {
	if v.receiptWindowFieldsUnset() {
		return nil
	}
	return shared.RawCanonicalFieldsV1(
		shared.Uint32BE(230),
		shared.Uint64BE(v.ReceiptWorkerWindowBlocks),
		shared.Uint32BE(v.UnsubmittedGatewayShareRule),
	)
}
