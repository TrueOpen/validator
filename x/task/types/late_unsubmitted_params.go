package types

import (
	"fmt"

	shared "github.com/TrueOpen/node/x/shared/types"
)

// Consequences of audit material never submitted, not even in the late window
// (AuditConclusionV1 WORKER_MATERIAL_EXPIRED), VerificationParamsV1 193-198.
const (
	// LateUnsubmittedRuleFixed is the rule of every body recorded before the
	// fields existed: late_unsubmitted_slash_tier1_bps and
	// transition_cheat_jail_tier1_blocks the first time in the window, the
	// whole bond and a tombstone the second, the batch forfeited each time.
	LateUnsubmittedRuleFixed = uint32(0)
	// LateUnsubmittedRuleParams takes every consequence from the parameters.
	LateUnsubmittedRuleParams = uint32(1)

	// Recommended values, set by genesis or governance
	// (WithRecommendedLateUnsubmitted). No Default* value changes.
	RecommendedLateUnsubmittedRule               = LateUnsubmittedRuleParams
	RecommendedLateUnsubmittedRuleSlashTier1Bps  = uint32(0)
	RecommendedLateUnsubmittedRuleSlashTier2Bps  = uint32(0)
	RecommendedLateUnsubmittedRuleTombstoneCount = uint32(0)
	RecommendedLateUnsubmittedRuleForfeitBatch   = false
	RecommendedLateUnsubmittedRuleJailBlocks     = uint64(0)
	RecommendedLateSubmissionSlashBps            = uint32(0)
	lateUnsubmittedTombstoneCountMinimum         = uint32(2)
	lateUnsubmittedTombstoneCountMaximum         = uint32(V1LateLedgerEntriesMax)
)

// WithRecommendedLateUnsubmitted switches the parameters to
// LateUnsubmittedRuleParams at the recommended values. It is not part of
// WithV1Recommended.
func (p TaskParamsV1) WithRecommendedLateUnsubmitted() TaskParamsV1 {
	v := &p.Verification
	v.LateUnsubmittedRule = RecommendedLateUnsubmittedRule
	v.LateUnsubmittedSlashTier1Bps = RecommendedLateUnsubmittedRuleSlashTier1Bps
	v.LateUnsubmittedSlashTier2Bps = RecommendedLateUnsubmittedRuleSlashTier2Bps
	v.LateUnsubmittedTombstoneCount = RecommendedLateUnsubmittedRuleTombstoneCount
	v.LateUnsubmittedForfeitBatch = RecommendedLateUnsubmittedRuleForfeitBatch
	v.LateUnsubmittedJailBlocks = RecommendedLateUnsubmittedRuleJailBlocks
	v.LateSubmissionSlashBps = RecommendedLateSubmissionSlashBps
	return p
}

// LateUnsubmittedConsequence is what one undelivered material costs its Worker.
type LateUnsubmittedConsequence struct {
	SlashBps   uint32
	Tombstone  bool
	JailBlocks uint64
	// KeepBatch leaves the Worker's batch of the period alone.
	KeepBatch bool
}

// None reports a consequence with nothing to execute.
func (c LateUnsubmittedConsequence) None() bool {
	return c.SlashBps == 0 && !c.Tombstone && c.JailBlocks == 0 && c.KeepBatch
}

// LateUnsubmittedConsequenceOf returns the consequence of the count-th (from 1)
// undelivered material of a Worker in the window.
func (v VerificationParamsV1) LateUnsubmittedConsequenceOf(count uint32) LateUnsubmittedConsequence {
	if v.LateUnsubmittedRule == LateUnsubmittedRuleFixed {
		if count >= 2 {
			return LateUnsubmittedConsequence{SlashBps: BasisPointsMaximum, Tombstone: true}
		}
		return LateUnsubmittedConsequence{SlashBps: v.LateUnsubmittedSlashTier1Bps, JailBlocks: v.TransitionCheatJailTier1Blocks}
	}
	out := LateUnsubmittedConsequence{
		SlashBps: v.LateUnsubmittedSlashTier1Bps, JailBlocks: v.LateUnsubmittedJailBlocks, KeepBatch: !v.LateUnsubmittedForfeitBatch,
	}
	if count >= 2 {
		out.SlashBps = v.LateUnsubmittedSlashTier2Bps
	}
	if v.LateUnsubmittedTombstoneCount != 0 && count >= v.LateUnsubmittedTombstoneCount {
		// A tombstone has no end, so no stop is added to it.
		out.Tombstone, out.JailBlocks = true, 0
	}
	return out
}

// LateUnsubmittedOff reports that no undelivered material costs anything,
// whatever its count. What is recorded meanwhile never counts later.
func (v VerificationParamsV1) LateUnsubmittedOff() bool {
	return v.LateUnsubmittedRule == LateUnsubmittedRuleParams && v.LateUnsubmittedSlashTier1Bps == 0 &&
		v.LateUnsubmittedSlashTier2Bps == 0 && v.LateUnsubmittedTombstoneCount == 0 &&
		!v.LateUnsubmittedForfeitBatch && v.LateUnsubmittedJailBlocks == 0
}

// LateSubmissionSlash is the slash of a material submitted in the late window
// beyond the free periods; booked is false when late submissions cost nothing
// and are not to be counted.
func (v VerificationParamsV1) LateSubmissionSlash() (bps uint32, booked bool) {
	if v.LateUnsubmittedRule == LateUnsubmittedRuleParams {
		return v.LateSubmissionSlashBps, v.LateSubmissionSlashBps != 0
	}
	return v.AnchorTimeoutSlashBps, true
}

// lateUnsubmittedFieldsUnset reports whether fields 193-198 hold their proto
// zero values.
func (v VerificationParamsV1) lateUnsubmittedFieldsUnset() bool {
	return v.LateUnsubmittedRule == 0 && v.LateUnsubmittedSlashTier2Bps == 0 && v.LateUnsubmittedTombstoneCount == 0 &&
		!v.LateUnsubmittedForfeitBatch && v.LateUnsubmittedJailBlocks == 0 && v.LateSubmissionSlashBps == 0
}

// lateUnsubmittedSlashTier1Minimum is the least late_unsubmitted_slash_tier1_bps.
func (v VerificationParamsV1) lateUnsubmittedSlashTier1Minimum() uint32 {
	if v.LateUnsubmittedRule == LateUnsubmittedRuleParams {
		return 0
	}
	return 1
}

// validateLateUnsubmitted checks fields 193-198, whether or not the V1 protocol
// is switched on.
func (v VerificationParamsV1) validateLateUnsubmitted() error {
	switch v.LateUnsubmittedRule {
	case LateUnsubmittedRuleFixed:
		if !v.lateUnsubmittedFieldsUnset() {
			return fmt.Errorf("verification.late_unsubmitted_rule %d requires the late_unsubmitted fields 194-198 to be unset", LateUnsubmittedRuleFixed)
		}
		return nil
	case LateUnsubmittedRuleParams:
	default:
		return fmt.Errorf("verification.late_unsubmitted_rule must be %d or %d", LateUnsubmittedRuleFixed, LateUnsubmittedRuleParams)
	}
	if v.LateUnsubmittedSlashTier2Bps < v.LateUnsubmittedSlashTier1Bps || v.LateUnsubmittedSlashTier2Bps > BasisPointsMaximum {
		return fmt.Errorf("verification.late_unsubmitted_slash_tier2_bps must be in [late_unsubmitted_slash_tier1_bps, %d]", BasisPointsMaximum)
	}
	if n := v.LateUnsubmittedTombstoneCount; n != 0 && (n < lateUnsubmittedTombstoneCountMinimum || n > lateUnsubmittedTombstoneCountMaximum) {
		return fmt.Errorf("verification.late_unsubmitted_tombstone_count must be 0 or in [%d, %d]",
			lateUnsubmittedTombstoneCountMinimum, lateUnsubmittedTombstoneCountMaximum)
	}
	if n := v.LateUnsubmittedJailBlocks; n != 0 && (n < v1ShortWindowMinimum || n > v1YearBlocks) {
		return fmt.Errorf("verification.late_unsubmitted_jail_blocks must be 0 or in [%d, %d]", v1ShortWindowMinimum, v1YearBlocks)
	}
	if v.LateSubmissionSlashBps > BasisPointsMaximum {
		return fmt.Errorf("verification.late_submission_slash_bps must be in [0, %d]", BasisPointsMaximum)
	}
	return nil
}

// lateUnsubmittedCanonicalFields frames fields 193-198 after field 192, and
// nothing when all of them are unset: a body recorded before they existed keeps
// its hash.
func lateUnsubmittedCanonicalFields(v VerificationParamsV1) []shared.CanonicalFieldV1 {
	if v.lateUnsubmittedFieldsUnset() {
		return nil
	}
	return shared.RawCanonicalFieldsV1(
		shared.Uint32BE(v.LateUnsubmittedRule),
		shared.Uint32BE(v.LateUnsubmittedSlashTier2Bps),
		shared.Uint32BE(v.LateUnsubmittedTombstoneCount),
		shared.BoolByte(v.LateUnsubmittedForfeitBatch),
		shared.Uint64BE(v.LateUnsubmittedJailBlocks),
		shared.Uint32BE(v.LateSubmissionSlashBps),
	)
}
