package types

import (
	"fmt"

	shared "github.com/TrueOpen/node/x/shared/types"
)

// Receipts the Worker submits itself, VerificationParamsV1 230, 231 and 238. A
// Task Builder submits a receipt of anchor commitment schema version 3 until
// receipt_worker_window_blocks before the inference deadline; after that height
// the Worker may submit it as well. Such a receipt waits receipt_pending_blocks
// for the recording Task Builder's check, and without one the user is refunded.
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
	RecommendedReceiptPendingBlocks      = uint64(9_000)

	receiptWorkerWindowMinimum = uint64(50)
	receiptPendingMinimum      = uint64(150)
	// ReceiptPendingMaximum bounds the wait. A Worker keeps the evidence of a
	// receipt for this long and the audit that may follow.
	ReceiptPendingMaximum = uint64(43_200)
	// ReceiptWindowEvidenceRetentionMinimum is the least
	// evidence.max_evidence_retention_blocks with the rule on, about 6 hours at
	// 2.5 blocks per second. A Task Builder deletes an output once the chain
	// starts to clean up its task, so this is how long the output of a receipt
	// that was confirmed late can still be fetched.
	ReceiptWindowEvidenceRetentionMinimum = uint64(54_000)
)

// WithRecommendedReceiptWindow lets a Worker submit its own receipt at the
// recommended values, and raises the evidence retention to what that requires.
// It is not part of WithV1Recommended.
func (p TaskParamsV1) WithRecommendedReceiptWindow() TaskParamsV1 {
	p.Verification.ReceiptWorkerWindowBlocks = RecommendedReceiptWorkerWindowBlocks
	p.Verification.ReceiptPendingBlocks = RecommendedReceiptPendingBlocks
	p.Evidence.MaxEvidenceRetentionBlocks = max(p.Evidence.MaxEvidenceRetentionBlocks, ReceiptWindowEvidenceRetentionMinimum)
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
	return v.ReceiptWorkerWindowBlocks == 0 && v.UnsubmittedGatewayShareRule == 0 && v.ReceiptPendingBlocks == 0
}

// validateReceiptWindow checks fields 230, 231 and 238 against each other and
// the rest of the body. Field 231 must be 0 in this version.
func (p TaskParamsV1) validateReceiptWindow() error {
	v := p.Verification
	if v.receiptWindowFieldsUnset() {
		return nil
	}
	if v.UnsubmittedGatewayShareRule != UnsubmittedGatewayShareRecorder {
		return fmt.Errorf("verification.unsubmitted_gateway_share_rule must be %d in this version", UnsubmittedGatewayShareRecorder)
	}
	if !v.ReceiptWindowOn() || v.ReceiptPendingBlocks == 0 {
		return fmt.Errorf("verification.receipt_worker_window_blocks and verification.receipt_pending_blocks must be set together")
	}
	if v.ReceiptWorkerWindowBlocks < receiptWorkerWindowMinimum || v.ReceiptWorkerWindowBlocks > v1YearBlocks {
		return fmt.Errorf("verification.receipt_worker_window_blocks must be 0 or in [%d, %d]", receiptWorkerWindowMinimum, v1YearBlocks)
	}
	if v.ReceiptPendingBlocks < receiptPendingMinimum || v.ReceiptPendingBlocks > ReceiptPendingMaximum {
		return fmt.Errorf("verification.receipt_pending_blocks must be 0 or in [%d, %d]", receiptPendingMinimum, ReceiptPendingMaximum)
	}
	if p.Evidence.MaxEvidenceRetentionBlocks < ReceiptWindowEvidenceRetentionMinimum {
		return fmt.Errorf("evidence.max_evidence_retention_blocks must be at least %d with verification.receipt_worker_window_blocks set", ReceiptWindowEvidenceRetentionMinimum)
	}
	if !v.V1ProtocolEnabled {
		return fmt.Errorf("verification.receipt_worker_window_blocks requires verification.v1_protocol_enabled")
	}
	if p.Fee.ImmediateSettlementEnabled {
		return fmt.Errorf("verification.receipt_worker_window_blocks and fee.immediate_settlement_enabled must not both be on")
	}
	return nil
}

// receiptWindowCanonicalFields frames fields 230 and 231 after field 215, and
// field 238 after them; a group whose fields are unset adds nothing. The leading
// field number keeps each apart from any other optional group.
func receiptWindowCanonicalFields(v VerificationParamsV1) []shared.CanonicalFieldV1 {
	if v.ReceiptWorkerWindowBlocks == 0 && v.UnsubmittedGatewayShareRule == 0 {
		return nil
	}
	return shared.RawCanonicalFieldsV1(
		shared.Uint32BE(230),
		shared.Uint64BE(v.ReceiptWorkerWindowBlocks),
		shared.Uint32BE(v.UnsubmittedGatewayShareRule),
	)
}

// receiptPendingCanonicalFields frames field 238 only when it is set.
func receiptPendingCanonicalFields(v VerificationParamsV1) []shared.CanonicalFieldV1 {
	if v.ReceiptPendingBlocks == 0 {
		return nil
	}
	return shared.RawCanonicalFieldsV1(shared.Uint32BE(238), shared.Uint64BE(v.ReceiptPendingBlocks))
}
