package types

import (
	"fmt"

	shared "github.com/TrueOpen/node/x/shared/types"
)

// Refused receipts that are recorded, VerificationParamsV1 251. 0, the value of
// every existing parameter body, records none.
const (
	// RecommendedMaxRefusedReceiptRecordsPerPeriod is set by genesis or governance
	// (WithRecommendedRefusedReceiptRecords). No Default* value changes.
	RecommendedMaxRefusedReceiptRecordsPerPeriod = uint32(16)
	maxRefusedReceiptRecordsPerPeriod            = uint32(1_000)
)

// WithRecommendedRefusedReceiptRecords records refused receipts up to the
// recommended limit. It is not part of WithV1Recommended.
func (p TaskParamsV1) WithRecommendedRefusedReceiptRecords() TaskParamsV1 {
	p.Verification.MaxRefusedReceiptRecordsPerPeriod = RecommendedMaxRefusedReceiptRecordsPerPeriod
	return p
}

// RecordsRefusedFileReceipts reports whether the receipt of an image or video order
// is recorded when the chain refuses it from the Worker.
func (v VerificationParamsV1) RecordsRefusedFileReceipts() bool {
	return v.MaxRefusedReceiptRecordsPerPeriod != 0 && !v.ReceiptWindowOn()
}

func (v VerificationParamsV1) validateRefusedReceiptRecords() error {
	limit := v.MaxRefusedReceiptRecordsPerPeriod
	if limit > maxRefusedReceiptRecordsPerPeriod {
		return fmt.Errorf("verification.max_refused_receipt_records_per_period must be at most %d", maxRefusedReceiptRecordsPerPeriod)
	}
	if limit != 0 && !v.V1ProtocolEnabled {
		return fmt.Errorf("verification.max_refused_receipt_records_per_period requires verification.v1_protocol_enabled")
	}
	return nil
}

func refusedReceiptCanonicalFields(v VerificationParamsV1) []shared.CanonicalFieldV1 {
	if v.MaxRefusedReceiptRecordsPerPeriod == 0 {
		return nil
	}
	return shared.RawCanonicalFieldsV1(shared.Uint32BE(251), shared.Uint32BE(v.MaxRefusedReceiptRecordsPerPeriod))
}
