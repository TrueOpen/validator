package types

import (
	"fmt"

	shared "github.com/TrueOpen/node/x/shared/types"
)

// What follows when the audit material of a drawn order cannot be had
// (material_lock_rule 1), VerificationParamsV1 209, 211-213 and 240-244: the
// Worker's next orders are all audited, and a random part of its orders that
// were not drawn and are not paid yet is audited as well.
const (
	// Recommended values, set by genesis or governance (WithRecommendedRecheck).
	// No Default* value changes.
	RecommendedMustAuditOrders     = uint32(20)
	RecommendedMustAuditOrdersMax  = uint32(640)
	RecommendedRecheckUnpaidOrders = uint32(20)
	// 30 days at 2.5 blocks per second.
	RecommendedMustAuditDecayBlocks = uint64(6_480_000)
	// recheck_unseated_reference_reports is not used any more: an order without panel
	// seats waits for them and no Verifier reports its material. It stays in the params
	// hash. RecommendedRecheckUnseatedReferenceReports is also the least that can be set.
	RecommendedRecheckUnseatedReferenceReports = uint32(3)

	mustAuditOrdersMaximum = uint32(10_000)
	// RecheckUnpaidOrdersMaximum bounds the orders one recheck holds.
	RecheckUnpaidOrdersMaximum = uint32(100)
)

// WithRecommendedRecheck sets the recommended values; the age and the time a
// picked order may take follow from the batch and audit windows of the body. It
// is not part of WithV1Recommended.
func (p TaskParamsV1) WithRecommendedRecheck() TaskParamsV1 {
	v := &p.Verification
	v.MustAuditOrders, v.MustAuditOrdersMax = RecommendedMustAuditOrders, RecommendedMustAuditOrdersMax
	v.RecheckUnpaidOrders = RecommendedRecheckUnpaidOrders
	v.MustAuditDecayBlocks = RecommendedMustAuditDecayBlocks
	v.RecheckUnseatedReferenceReports = RecommendedRecheckUnseatedReferenceReports
	if age, ok := v.recheckOrderAgeFloor(); ok {
		v.RecheckMaxOrderAgeBlocks = age
	}
	v.RecheckHoldMaxBlocks = max(v.MaxAuditLifecycleBlocks, 1)
	return p
}

// RecheckOn reports whether unpaid orders are audited after an audit without
// material.
func (v VerificationParamsV1) RecheckOn() bool { return v.RecheckUnpaidOrders != 0 }

// MustAuditOn reports whether the Worker's next orders are all audited then.
func (v VerificationParamsV1) MustAuditOn() bool { return v.MustAuditOrders != 0 }

// recheckOrderAgeFloor is how long an order can stay unpaid without anything
// wrong with it: its period, the publication window, and one audit of another
// order of the batch.
func (v VerificationParamsV1) recheckOrderAgeFloor() (uint64, bool) {
	sum := v.BatchSettlementPeriodBlocks
	for _, part := range []uint64{v.BatchPublicationWindowBlocks, v.MaxAuditLifecycleBlocks} {
		next, overflow := shared.CheckedHeightAddV1(sum, part)
		if overflow {
			return 0, false
		}
		sum = next
	}
	return sum, true
}

func (v VerificationParamsV1) recheckFieldsUnset() bool {
	return v.MustAuditOrders == 0 && v.MustAuditOrdersMax == 0 && v.RecheckUnpaidOrders == 0 && v.MustAuditNetworkMaxOpen == 0 &&
		v.RecheckMaxOrderAgeBlocks == 0 && v.RecheckHoldMaxBlocks == 0 && v.RecheckCountReferenceReports == 0 && v.MustAuditDecayBlocks == 0 &&
		v.RecheckUnseatedReferenceReports == 0
}

// validateRecheck checks the fields against each other and the rest of the body.
// material_lock_rule 1 and the two rules go together: each needs the other.
func (p TaskParamsV1) validateRecheck() error {
	v := p.Verification
	if v.recheckFieldsUnset() && !v.MaterialLockedByWorker() {
		return nil
	}
	if !v.MaterialLockedByWorker() {
		return fmt.Errorf("verification.must_audit_orders and verification.recheck_unpaid_orders require material_lock_rule %d", MaterialLockRuleWorker)
	}
	if !v.MustAuditOn() || !v.RecheckOn() {
		return fmt.Errorf("verification.material_lock_rule %d requires must_audit_orders and recheck_unpaid_orders to be set", MaterialLockRuleWorker)
	}
	if v.MustAuditOrdersMax < v.MustAuditOrders || v.MustAuditOrdersMax > mustAuditOrdersMaximum {
		return fmt.Errorf("verification.must_audit_orders_max must be in [must_audit_orders, %d]", mustAuditOrdersMaximum)
	}
	if v.RecheckUnpaidOrders > RecheckUnpaidOrdersMaximum {
		return fmt.Errorf("verification.recheck_unpaid_orders must be at most %d", RecheckUnpaidOrdersMaximum)
	}
	if v.MustAuditDecayBlocks == 0 || v.MustAuditDecayBlocks > v1YearBlocks {
		return fmt.Errorf("verification.must_audit_decay_blocks must be in [1, %d]", v1YearBlocks)
	}
	if v.BatchSettlementPeriodBlocks == 0 {
		return fmt.Errorf("verification.recheck_unpaid_orders requires batch_settlement_period_blocks")
	}
	age, ok := v.recheckOrderAgeFloor()
	if !ok || v.RecheckMaxOrderAgeBlocks < age || v.RecheckMaxOrderAgeBlocks > v1YearBlocks {
		return fmt.Errorf("verification.recheck_max_order_age_blocks must cover batch_settlement_period_blocks + batch_publication_window_blocks + max_audit_lifecycle_blocks (%d) and be at most %d", age, v1YearBlocks)
	}
	if v.RecheckHoldMaxBlocks == 0 || v.RecheckHoldMaxBlocks < v.MaxAuditLifecycleBlocks || v.RecheckHoldMaxBlocks > v1YearBlocks {
		return fmt.Errorf("verification.recheck_hold_max_blocks must be in [max_audit_lifecycle_blocks, %d]", v1YearBlocks)
	}
	if v.RecheckCountReferenceReports > 1 {
		return fmt.Errorf("verification.recheck_count_reference_reports must be 0 or 1")
	}
	if n := v.RecheckUnseatedReferenceReports; n != 0 && (n < RecommendedRecheckUnseatedReferenceReports || n > V1MaxReferenceVerifiers) {
		return fmt.Errorf("verification.recheck_unseated_reference_reports must be 0 or in [%d, %d]", RecommendedRecheckUnseatedReferenceReports, V1MaxReferenceVerifiers)
	}
	if p.Fee.ImmediateSettlementEnabled {
		return fmt.Errorf("verification.recheck_unpaid_orders and fee.immediate_settlement_enabled must not both be on")
	}
	return nil
}

// recheckCanonicalFields frames fields 209, 211-213 and 240-244 after the
// receipt window group, and nothing while they are unset. The leading field
// number keeps the group apart from any other optional one.
func recheckCanonicalFields(v VerificationParamsV1) []shared.CanonicalFieldV1 {
	if v.recheckFieldsUnset() {
		return nil
	}
	return shared.RawCanonicalFieldsV1(
		shared.Uint32BE(209),
		shared.Uint32BE(v.MustAuditOrders),
		shared.Uint32BE(v.MustAuditOrdersMax),
		shared.Uint32BE(v.RecheckUnpaidOrders),
		shared.Uint32BE(v.MustAuditNetworkMaxOpen),
		shared.Uint64BE(v.RecheckMaxOrderAgeBlocks),
		shared.Uint64BE(v.RecheckHoldMaxBlocks),
		shared.Uint32BE(v.RecheckCountReferenceReports),
		shared.Uint64BE(v.MustAuditDecayBlocks),
		shared.Uint32BE(v.RecheckUnseatedReferenceReports),
	)
}
