package types

import (
	"fmt"

	shared "github.com/TrueOpen/node/x/shared/types"
)

// The pinned wire has parameters of rules that this version does not have. The params
// hash frames them as wire's vectors do, and a body that sets one is refused. The
// version that adds a rule takes its fields out of the refusal.

// penaltyCanonicalFields frames fields 232-237 when one of them is set, led by 232.
func penaltyCanonicalFields(v VerificationParamsV1) []shared.CanonicalFieldV1 {
	if v.ObjectiveFaultLadderKinds == 0 && v.InferTimeoutPauseFree == 0 && v.InferTimeoutPauseWindowBlocks == 0 &&
		v.InferTimeoutPauseBlocks == 0 && v.WithdrawHoldMaxBlocks == 0 && v.PenaltyLockMaxBlocks == 0 {
		return nil
	}
	return shared.RawCanonicalFieldsV1(
		shared.Uint32BE(232),
		shared.Uint32BE(v.ObjectiveFaultLadderKinds),
		shared.Uint32BE(v.InferTimeoutPauseFree),
		shared.Uint64BE(v.InferTimeoutPauseWindowBlocks),
		shared.Uint64BE(v.InferTimeoutPauseBlocks),
		shared.Uint64BE(v.WithdrawHoldMaxBlocks),
		shared.Uint64BE(v.PenaltyLockMaxBlocks),
	)
}

// recheckCanonicalFields frames fields 209, 211-213 and 240-244 when one of them is
// set, led by 209 and after field 238.
func recheckCanonicalFields(v VerificationParamsV1) []shared.CanonicalFieldV1 {
	if v.MustAuditOrders == 0 && v.MustAuditOrdersMax == 0 && v.RecheckUnpaidOrders == 0 && v.MustAuditNetworkMaxOpen == 0 &&
		v.RecheckMaxOrderAgeBlocks == 0 && v.RecheckHoldMaxBlocks == 0 && v.RecheckCountReferenceReports == 0 &&
		v.MustAuditDecayBlocks == 0 && v.RecheckUnseatedReferenceReports == 0 {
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

// timeoutFaultCanonicalFields frames fields 246-249 when one of them is set, led by
// 246.
func timeoutFaultCanonicalFields(v VerificationParamsV1) []shared.CanonicalFieldV1 {
	if v.TimeoutFaultRule == 0 && v.MaterialPauseBlocks == 0 && v.MaterialPauseWindowBlocks == 0 && v.MaterialPauseMaxBlocks == 0 {
		return nil
	}
	return shared.RawCanonicalFieldsV1(
		shared.Uint32BE(246),
		shared.Uint32BE(v.TimeoutFaultRule),
		shared.Uint64BE(v.MaterialPauseBlocks),
		shared.Uint64BE(v.MaterialPauseWindowBlocks),
		shared.Uint64BE(v.MaterialPauseMaxBlocks),
	)
}

// refusedReceiptCanonicalFields frames field 251 when it is set, led by its number and
// last.
func refusedReceiptCanonicalFields(v VerificationParamsV1) []shared.CanonicalFieldV1 {
	if v.MaxRefusedReceiptRecordsPerPeriod == 0 {
		return nil
	}
	return shared.RawCanonicalFieldsV1(shared.Uint32BE(251), shared.Uint32BE(v.MaxRefusedReceiptRecordsPerPeriod))
}

// claimLimitCanonicalFields frames dispatch fields 33-35 when one of them is set.
func claimLimitCanonicalFields(p DispatchParamsV1) []shared.CanonicalFieldV1 {
	if p.UnbondingClaimExclusionHeight == 0 && p.WorkerClaimWindowBlocks == 0 && p.MaxWorkerClaimsPerWindow == 0 {
		return nil
	}
	return shared.RawCanonicalFieldsV1(
		shared.Uint64BE(p.UnbondingClaimExclusionHeight),
		shared.Uint64BE(p.WorkerClaimWindowBlocks),
		shared.Uint32BE(p.MaxWorkerClaimsPerWindow),
	)
}

// refuseReservedFields refuses the verification parameters of rules that this version
// does not have.
func (v VerificationParamsV1) refuseReservedFields() error {
	for _, group := range []struct {
		name string
		set  bool
	}{
		{"232-237", len(penaltyCanonicalFields(v)) != 0},
		{"209, 211-213 and 240-244", len(recheckCanonicalFields(v)) != 0},
		{"246-249", len(timeoutFaultCanonicalFields(v)) != 0},
		{"251", len(refusedReceiptCanonicalFields(v)) != 0},
	} {
		if group.set {
			return fmt.Errorf("verification fields %s are not supported by this version", group.name)
		}
	}
	return nil
}

// refuseReservedGenesis refuses the genesis rows of those rules.
func (gs GenesisState) refuseReservedGenesis() error {
	if gs.PenaltyRules != nil && gs.PenaltyRules.Size() != 0 {
		return fmt.Errorf("penalty_rules is not supported by this version")
	}
	if gs.Recheck != nil && gs.Recheck.Size() != 0 {
		return fmt.Errorf("recheck is not supported by this version")
	}
	if len(gs.WorkerRefusedReceiptCounts)+len(gs.RefusedReceiptTaskIds) != 0 {
		return fmt.Errorf("worker_refused_receipt_counts and refused_receipt_task_ids are not supported by this version")
	}
	return nil
}
