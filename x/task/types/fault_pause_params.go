package types

import (
	"fmt"
	"slices"
)

// The pauses after repeated faults of being late or silent, VerificationParamsV1 252.
const (
	faultPauseFreeMaximum = uint32(64)
	// FaultPauseWindowMaximum is thirty days at three blocks a second.
	FaultPauseWindowMaximum = uint64(7_776_000)
	// faultPauseBlocksMaximum is three days.
	faultPauseBlocksMaximum = uint64(777_600)
)

// RecommendedFaultPauseRules are the rules of a new chain at three blocks a second. A
// Worker is not paused after orders it did not finish: until deliveries are confirmed with
// a signature the chain cannot tell a late answer from one that did not arrive.
func RecommendedFaultPauseRules() []*FaultPauseRuleV1 {
	const day = uint64(259_200)
	return []*FaultPauseRuleV1{
		{Kind: FaultPauseKindV1_FAULT_PAUSE_KIND_V1_MISSED_VERIFICATION, FreeCount: 2, WindowBlocks: day, BaseBlocks: 1_800, MaxBlocks: 43_200},
		{Kind: FaultPauseKindV1_FAULT_PAUSE_KIND_V1_UNREVEALED, WindowBlocks: day, BaseBlocks: 5_400, MaxBlocks: 129_600},
		{Kind: FaultPauseKindV1_FAULT_PAUSE_KIND_V1_UNREVEALED_DISPUTED, WindowBlocks: 3 * day, BaseBlocks: 21_600, MaxBlocks: day},
		{Kind: FaultPauseKindV1_FAULT_PAUSE_KIND_V1_PROBE_REFUSAL, FreeCount: 2, WindowBlocks: day, BaseBlocks: 5_400, MaxBlocks: 129_600},
	}
}

// FaultPauseRule is the rule of a kind, nil without one.
func (v VerificationParamsV1) FaultPauseRule(kind FaultPauseKindV1) *FaultPauseRuleV1 {
	if i := slices.IndexFunc(v.FaultPauseRules, func(rule *FaultPauseRuleV1) bool { return rule.Kind == kind }); i >= 0 {
		return v.FaultPauseRules[i]
	}
	return nil
}

// OfVerifier reports a fault that keeps a Verifier from new audits, not a Worker from orders.
func (kind FaultPauseKindV1) OfVerifier() bool {
	return kind == FaultPauseKindV1_FAULT_PAUSE_KIND_V1_MISSED_VERIFICATION || kind == FaultPauseKindV1_FAULT_PAUSE_KIND_V1_UNREVEALED ||
		kind == FaultPauseKindV1_FAULT_PAUSE_KIND_V1_UNREVEALED_DISPUTED
}

func (kind FaultPauseKindV1) defined() bool {
	_, ok := FaultPauseKindV1_name[int32(kind)]
	return ok && kind != FaultPauseKindV1_FAULT_PAUSE_KIND_V1_UNSPECIFIED
}

// validateFaultPauses checks field 252.
func (v VerificationParamsV1) validateFaultPauses() error {
	if len(v.FaultPauseRules) == 0 {
		return nil
	}
	if !v.V1ProtocolEnabled || !v.TimeoutFaultsRecordedOnly() {
		return fmt.Errorf("verification.fault_pause_rules require v1_protocol_enabled and timeout_fault_rule %d", TimeoutFaultRuleRecord)
	}
	previous := FaultPauseKindV1_FAULT_PAUSE_KIND_V1_UNSPECIFIED
	for i, rule := range v.FaultPauseRules {
		if rule == nil || !rule.Kind.defined() || rule.Kind <= previous {
			return fmt.Errorf("verification.fault_pause_rules[%d] must name a kind above the one before it", i)
		}
		previous = rule.Kind
		if rule.FreeCount > faultPauseFreeMaximum || rule.WindowBlocks == 0 || rule.WindowBlocks > FaultPauseWindowMaximum ||
			rule.BaseBlocks == 0 || rule.BaseBlocks > rule.MaxBlocks || rule.MaxBlocks > faultPauseBlocksMaximum {
			return fmt.Errorf("verification.fault_pause_rules[%d]: free_count must be at most %d, window_blocks in [1, %d] and base_blocks in [1, max_blocks], with max_blocks at most %d",
				i, faultPauseFreeMaximum, FaultPauseWindowMaximum, faultPauseBlocksMaximum)
		}
	}
	return nil
}
