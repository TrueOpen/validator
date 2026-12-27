package types

import (
	"fmt"

	shared "github.com/TrueOpen/node/x/shared/types"
)

func (v VerificationParamsV1) receiptWindowFieldsUnset() bool {
	return v.ReceiptWorkerWindowBlocks == 0 && v.UnsubmittedGatewayShareRule == 0
}

// validateReceiptWindow refuses fields 230 and 231: this version has no rule
// that reads them.
func (p TaskParamsV1) validateReceiptWindow() error {
	if !p.Verification.receiptWindowFieldsUnset() {
		return fmt.Errorf("verification.receipt_worker_window_blocks and verification.unsubmitted_gateway_share_rule are not supported")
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
