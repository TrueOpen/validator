package types

import (
	"fmt"

	shared "github.com/TrueOpen/node/x/shared/types"
)

// Rule for the faults of being late, VerificationParamsV1 246-249. Until deliveries
// are confirmed with a signature the chain cannot tell a late answer from one that
// did not arrive.
const (
	// TimeoutFaultRulePenalize is the rule of every body recorded before the fields
	// existed.
	TimeoutFaultRulePenalize = uint32(0)
	// TimeoutFaultRuleRecord records an accepted order without a result, a ticket both
	// accepted and rejected, a missed Verifier seat, an unrevealed vote and a refused
	// probe. Refused probes still extend the open reviews; nothing else follows. Audit
	// material that is late or missing stops new orders for a short time.
	TimeoutFaultRuleRecord = uint32(1)

	// Values of a new chain at 2.5 blocks a second: ten minutes, and an hour each.
	RecommendedMaterialPauseBlocks       = uint64(1_500)
	RecommendedMaterialPauseWindowBlocks = uint64(9_000)
	RecommendedMaterialPauseMaxBlocks    = uint64(9_000)
	materialPauseMaximum                 = uint64(9_000)
	materialPauseWindowMaximum           = uint64(216_000)
)

// WithTimeoutFaultsRecorded switches the parameters to TimeoutFaultRuleRecord at the
// values of a new chain, with the material rule it requires. It is not part of
// WithV1Recommended. The rules of field 252 are RecommendedFaultPauseRules.
func (p TaskParamsV1) WithTimeoutFaultsRecorded() TaskParamsV1 {
	p = p.WithRecommendedMaterialLock()
	v := &p.Verification
	v.TimeoutFaultRule = TimeoutFaultRuleRecord
	v.MaterialPauseBlocks = RecommendedMaterialPauseBlocks
	v.MaterialPauseWindowBlocks = RecommendedMaterialPauseWindowBlocks
	v.MaterialPauseMaxBlocks = RecommendedMaterialPauseMaxBlocks
	return p
}

// TimeoutFaultsRecordedOnly reports TimeoutFaultRuleRecord.
func (v VerificationParamsV1) TimeoutFaultsRecordedOnly() bool {
	return v.TimeoutFaultRule == TimeoutFaultRuleRecord
}

func (v VerificationParamsV1) timeoutFaultFieldsUnset() bool {
	return v.TimeoutFaultRule == 0 && v.MaterialPauseBlocks == 0 && v.MaterialPauseWindowBlocks == 0 && v.MaterialPauseMaxBlocks == 0
}

// validateTimeoutFaults checks fields 246-249.
func (v VerificationParamsV1) validateTimeoutFaults() error {
	pause, window, longest := v.MaterialPauseBlocks, v.MaterialPauseWindowBlocks, v.MaterialPauseMaxBlocks
	switch v.TimeoutFaultRule {
	case TimeoutFaultRulePenalize:
		if !v.timeoutFaultFieldsUnset() {
			return fmt.Errorf("the verification.material_pause fields need timeout_fault_rule %d", TimeoutFaultRuleRecord)
		}
		return nil
	case TimeoutFaultRuleRecord:
	default:
		return fmt.Errorf("verification.timeout_fault_rule must be %d or %d", TimeoutFaultRulePenalize, TimeoutFaultRuleRecord)
	}
	if !v.LateUnsubmittedOff() || v.LateSubmissionSlashBps != 0 {
		return fmt.Errorf("verification.timeout_fault_rule %d requires late_unsubmitted_rule %d with every late_unsubmitted and late_submission consequence zero",
			TimeoutFaultRuleRecord, LateUnsubmittedRuleParams)
	}
	if v.ObjectiveFaultLadderKinds&(ladderDispatchContradiction|ladderInferTimeout) != 0 {
		return fmt.Errorf("verification.timeout_fault_rule %d excludes bits %d and %d of objective_fault_ladder_kinds",
			TimeoutFaultRuleRecord, ladderDispatchContradiction, ladderInferTimeout)
	}
	if v.InferTimeoutPauseBlocks != 0 {
		return fmt.Errorf("verification.timeout_fault_rule %d requires the infer_timeout_pause fields to be zero", TimeoutFaultRuleRecord)
	}
	if pause == 0 && window == 0 && longest == 0 {
		return nil
	}
	if !v.MaterialLockedByWorker() {
		// Under the other rule a Task Builder registers the material, and its failure
		// would stop the Worker.
		return fmt.Errorf("the verification.material_pause fields require material_lock_rule %d", MaterialLockRuleWorker)
	}
	if pause == 0 || pause > longest || longest > materialPauseMaximum || window == 0 || window > materialPauseWindowMaximum {
		return fmt.Errorf("verification.material_pause_blocks must be in [1, material_pause_max_blocks], material_pause_max_blocks at most %d and material_pause_window_blocks in [1, %d]",
			materialPauseMaximum, materialPauseWindowMaximum)
	}
	return nil
}

// CheckTimeoutFaultRuleChange refuses to charge for being late again: orders and seats
// from before the change would be charged for what had no price at the time.
func CheckTimeoutFaultRuleChange(current, next VerificationParamsV1) error {
	if current.TimeoutFaultsRecordedOnly() && !next.TimeoutFaultsRecordedOnly() {
		return fmt.Errorf("verification.timeout_fault_rule cannot be set back from %d", TimeoutFaultRuleRecord)
	}
	return nil
}

// timeoutFaultCanonicalFields frames fields 246-249 when one of them is set, led by
// 246 and after 209-244.
func timeoutFaultCanonicalFields(v VerificationParamsV1) []shared.CanonicalFieldV1 {
	if v.timeoutFaultFieldsUnset() {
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
