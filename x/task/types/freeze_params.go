package types

import (
	"fmt"
	"testing"

	shared "github.com/TrueOpen/node/x/shared/types"
)

// Holding the pay of a Worker while a fault of it is looked into,
// VerificationParamsV1 253-264.
const (
	// FreezeRuleOff is the rule of every body recorded before the fields existed: a
	// penalty holds the batch it was found in, and nothing else.
	FreezeRuleOff = uint32(0)
	// FreezeRuleHold holds all unpaid orders of the Worker, whatever batch they are
	// in, until every cause is closed.
	FreezeRuleHold = uint32(1)

	// Values of a new chain.
	RecommendedFreezeMinSeconds              = uint64(216_000)
	RecommendedFreezeMaxSeconds              = uint64(604_800)
	RecommendedFreezeStopDispatchLeadSeconds = uint64(216_000)
	RecommendedFreezeInflightCap             = uint32(20)
	RecommendedFreezeBlockGapMaxSeconds      = uint64(60)
	RecommendedFreezeOutageCreditMaxSeconds  = uint64(172_800)
	RecommendedFreezeSweepOrdersPerBlock     = uint32(256)
	RecommendedCheatTombstoneAt              = uint32(1)
	RecommendedSettlementReviewSeconds       = uint64(2_592_000)

	freezeSecondsMaximum = uint64(31_536_000)
	// A Worker gets a quarter of the orders per block, which must not be zero.
	freezeSweepOrdersMinimum           = uint32(4)
	freezeSweepOrdersMaximum           = uint32(10_000)
	freezeInflightCapMaximum           = uint32(10_000)
	cheatTombstoneAtMaximum            = uint32(3)
	settlementReviewWarningsMaximum    = 8
	freezeBlockGapSecondsMaximum       = uint64(3_600)
	settlementReviewSecondsMaximum     = freezeSecondsMaximum
	recommendedReviewWarningFirst      = uint64(604_800)
	recommendedReviewWarningSecond     = uint64(1_814_400)
	freezePenaltyLockToWithdrawalRatio = uint64(2)
)

// FreezeOn reports FreezeRuleHold.
func (v VerificationParamsV1) FreezeOn() bool { return v.FreezeRule == FreezeRuleHold }

// WithRecommendedFreeze switches the parameters to FreezeRuleHold at the values of a
// new chain, with the rules it requires. It is not part of WithV1Recommended.
func (p TaskParamsV1) WithRecommendedFreeze(reviewAuthority string) TaskParamsV1 {
	p = p.WithTimeoutFaultsRecorded()
	v := &p.Verification
	v.ObjectiveFaultLadderKinds = 0
	v.WithdrawHoldMaxBlocks = RecommendedWithdrawHoldMaxBlocks
	v.PenaltyLockMaxBlocks = max(RecommendedPenaltyLockMaxBlocks, freezePenaltyLockToWithdrawalRatio*RecommendedWithdrawHoldMaxBlocks)
	v.FreezeRule = FreezeRuleHold
	v.FreezeMinSeconds = RecommendedFreezeMinSeconds
	v.FreezeMaxSeconds = RecommendedFreezeMaxSeconds
	v.FreezeStopDispatchLeadSeconds = RecommendedFreezeStopDispatchLeadSeconds
	v.FreezeInflightCap = RecommendedFreezeInflightCap
	v.FreezeBlockGapMaxSeconds = RecommendedFreezeBlockGapMaxSeconds
	v.FreezeOutageCreditMaxSeconds = RecommendedFreezeOutageCreditMaxSeconds
	v.FreezeSweepOrdersPerBlock = RecommendedFreezeSweepOrdersPerBlock
	v.CheatTombstoneAt = RecommendedCheatTombstoneAt
	v.SettlementReviewSeconds = RecommendedSettlementReviewSeconds
	v.SettlementReviewWarningSeconds = []uint64{recommendedReviewWarningFirst, recommendedReviewWarningSecond}
	v.SettlementReviewAuthority = reviewAuthority
	return p
}

// WithFreezeOf takes fields 253-264 from other.
func (v VerificationParamsV1) WithFreezeOf(other VerificationParamsV1) VerificationParamsV1 {
	v.FreezeRule, v.FreezeMinSeconds, v.FreezeMaxSeconds = other.FreezeRule, other.FreezeMinSeconds, other.FreezeMaxSeconds
	v.FreezeStopDispatchLeadSeconds, v.FreezeInflightCap = other.FreezeStopDispatchLeadSeconds, other.FreezeInflightCap
	v.FreezeBlockGapMaxSeconds, v.FreezeOutageCreditMaxSeconds = other.FreezeBlockGapMaxSeconds, other.FreezeOutageCreditMaxSeconds
	v.FreezeSweepOrdersPerBlock, v.CheatTombstoneAt = other.FreezeSweepOrdersPerBlock, other.CheatTombstoneAt
	v.SettlementReviewSeconds, v.SettlementReviewWarningSeconds = other.SettlementReviewSeconds, other.SettlementReviewWarningSeconds
	v.SettlementReviewAuthority = other.SettlementReviewAuthority
	return v
}

// FreezeTerms is the part of the parameters that a freeze keeps from its start.
func (v VerificationParamsV1) FreezeTerms() FreezeTermsV1 {
	return FreezeTermsV1{
		MinSeconds: v.FreezeMinSeconds, MaxSeconds: v.FreezeMaxSeconds,
		StopDispatchLeadSeconds: v.FreezeStopDispatchLeadSeconds, OutageCreditMaxSeconds: v.FreezeOutageCreditMaxSeconds,
	}
}

func (v VerificationParamsV1) freezeFieldsUnset() bool {
	return v.FreezeRule == 0 && v.FreezeMinSeconds == 0 && v.FreezeMaxSeconds == 0 && v.FreezeStopDispatchLeadSeconds == 0 &&
		v.FreezeInflightCap == 0 && v.FreezeBlockGapMaxSeconds == 0 && v.FreezeOutageCreditMaxSeconds == 0 &&
		v.FreezeSweepOrdersPerBlock == 0 && v.CheatTombstoneAt == 0 && v.SettlementReviewSeconds == 0 &&
		len(v.SettlementReviewWarningSeconds) == 0 && v.SettlementReviewAuthority == ""
}

// freezeRuleAllowed keeps the rule off every chain until the version that also sorts
// the orders at the end of a freeze and executes penalties under it.
var freezeRuleAllowed = testing.Testing

// validateFreeze checks fields 253-264 and what they require of the rest.
func (v VerificationParamsV1) validateFreeze() error {
	switch v.FreezeRule {
	case FreezeRuleOff:
		if !v.freezeFieldsUnset() {
			return fmt.Errorf("verification fields 254-264 need freeze_rule %d", FreezeRuleHold)
		}
		return nil
	case FreezeRuleHold:
	default:
		return fmt.Errorf("verification.freeze_rule must be %d or %d", FreezeRuleOff, FreezeRuleHold)
	}
	if !freezeRuleAllowed() {
		return fmt.Errorf("verification.freeze_rule %d is not supported by this version", FreezeRuleHold)
	}
	for _, need := range []struct {
		name string
		met  bool
	}{
		{"v1_protocol_enabled", v.V1ProtocolEnabled},
		{"batch_settlement_period_blocks", v.BatchSettlementPeriodBlocks != 0},
		{"recheck_unpaid_orders", v.RecheckOn()},
		{"must_audit_orders", v.MustAuditOn()},
		{"material_lock_rule 1", v.MaterialLockedByWorker()},
		{"timeout_fault_rule 1", v.TimeoutFaultsRecordedOnly()},
		{"objective_fault_ladder_kinds 0", v.ObjectiveFaultLadderKinds == 0},
		{"withdraw_hold_max_blocks and a penalty_lock_max_blocks of at least twice that",
			v.WithdrawHoldMaxBlocks != 0 && v.PenaltyLockMaxBlocks/freezePenaltyLockToWithdrawalRatio >= v.WithdrawHoldMaxBlocks},
	} {
		if !need.met {
			return fmt.Errorf("verification.freeze_rule %d requires %s", FreezeRuleHold, need.name)
		}
	}
	if v.FreezeMinSeconds == 0 || v.FreezeStopDispatchLeadSeconds == 0 || v.FreezeMaxSeconds > freezeSecondsMaximum ||
		v.FreezeMinSeconds > v.FreezeMaxSeconds || v.FreezeStopDispatchLeadSeconds > v.FreezeMaxSeconds-v.FreezeMinSeconds {
		return fmt.Errorf("verification.freeze_min_seconds + freeze_stop_dispatch_lead_seconds must be at most freeze_max_seconds, and that at most %d", freezeSecondsMaximum)
	}
	if v.FreezeInflightCap == 0 || v.FreezeInflightCap > freezeInflightCapMaximum {
		return fmt.Errorf("verification.freeze_inflight_cap must be in [1, %d]", freezeInflightCapMaximum)
	}
	if v.FreezeBlockGapMaxSeconds == 0 || v.FreezeBlockGapMaxSeconds > freezeBlockGapSecondsMaximum {
		return fmt.Errorf("verification.freeze_block_gap_max_seconds must be in [1, %d]", freezeBlockGapSecondsMaximum)
	}
	if v.FreezeOutageCreditMaxSeconds > freezeSecondsMaximum {
		return fmt.Errorf("verification.freeze_outage_credit_max_seconds must be at most %d", freezeSecondsMaximum)
	}
	if v.FreezeSweepOrdersPerBlock < freezeSweepOrdersMinimum || v.FreezeSweepOrdersPerBlock > freezeSweepOrdersMaximum {
		return fmt.Errorf("verification.freeze_sweep_orders_per_block must be in [%d, %d]", freezeSweepOrdersMinimum, freezeSweepOrdersMaximum)
	}
	if v.CheatTombstoneAt == 0 || v.CheatTombstoneAt > cheatTombstoneAtMaximum {
		return fmt.Errorf("verification.cheat_tombstone_at must be in [1, %d]", cheatTombstoneAtMaximum)
	}
	if v.SettlementReviewSeconds == 0 || v.SettlementReviewSeconds > settlementReviewSecondsMaximum {
		return fmt.Errorf("verification.settlement_review_seconds must be in [1, %d]", settlementReviewSecondsMaximum)
	}
	if len(v.SettlementReviewWarningSeconds) > settlementReviewWarningsMaximum {
		return fmt.Errorf("verification.settlement_review_warning_seconds has more than %d entries", settlementReviewWarningsMaximum)
	}
	previous := uint64(0)
	for _, at := range v.SettlementReviewWarningSeconds {
		if at <= previous || at >= v.SettlementReviewSeconds {
			return fmt.Errorf("verification.settlement_review_warning_seconds must ascend from above 0 to below settlement_review_seconds")
		}
		previous = at
	}
	_, err := shared.CanonicalBech32Address("verification.settlement_review_authority", v.SettlementReviewAuthority)
	return err
}

// CheckFreezeRuleChange refuses a change of what governance cannot set: only genesis, or
// an upgrade that converts the batches and penalties of the other rule, switches the
// rule, and one clock measures every freeze.
func CheckFreezeRuleChange(current, next VerificationParamsV1) error {
	if current.FreezeRule != next.FreezeRule {
		return fmt.Errorf("verification.freeze_rule is set by genesis or an upgrade only")
	}
	if current.FreezeBlockGapMaxSeconds != next.FreezeBlockGapMaxSeconds {
		return fmt.Errorf("verification.freeze_block_gap_max_seconds is set by genesis or an upgrade only")
	}
	return nil
}

// faultPauseCanonicalFields frames the list 252 when it has an entry, led by its
// number.
func faultPauseCanonicalFields(v VerificationParamsV1) []shared.CanonicalFieldV1 {
	if len(v.FaultPauseRules) == 0 {
		return nil
	}
	rules := make([]shared.CanonicalFieldV1, 0, len(v.FaultPauseRules))
	for _, rule := range v.FaultPauseRules {
		if rule == nil {
			rule = &FaultPauseRuleV1{}
		}
		rules = append(rules, shared.NestedCanonicalFieldV1(shared.NewCanonicalFrameBuilderV1().Raw(
			shared.Uint32BE(uint32(rule.Kind)), shared.Uint32BE(rule.FreeCount), shared.Uint64BE(rule.WindowBlocks),
			shared.Uint64BE(rule.BaseBlocks), shared.Uint64BE(rule.MaxBlocks)).Build()))
	}
	return append(shared.RawCanonicalFieldsV1(shared.Uint32BE(252)),
		shared.NestedCanonicalFieldV1(shared.CanonicalRepeatedFieldsV1(rules)))
}

// freezeCanonicalFields frames fields 253-264 when one of them is set, led by 253 and
// last.
func freezeCanonicalFields(v VerificationParamsV1) []shared.CanonicalFieldV1 {
	if v.freezeFieldsUnset() {
		return nil
	}
	warnings := make([]shared.CanonicalFieldV1, 0, len(v.SettlementReviewWarningSeconds))
	for _, at := range v.SettlementReviewWarningSeconds {
		warnings = append(warnings, shared.RawCanonicalFieldV1(shared.Uint64BE(at)))
	}
	fields := shared.RawCanonicalFieldsV1(
		shared.Uint32BE(253),
		shared.Uint32BE(v.FreezeRule),
		shared.Uint64BE(v.FreezeMinSeconds),
		shared.Uint64BE(v.FreezeMaxSeconds),
		shared.Uint64BE(v.FreezeStopDispatchLeadSeconds),
		shared.Uint32BE(v.FreezeInflightCap),
		shared.Uint64BE(v.FreezeBlockGapMaxSeconds),
		shared.Uint64BE(v.FreezeOutageCreditMaxSeconds),
		shared.Uint32BE(v.FreezeSweepOrdersPerBlock),
		shared.Uint32BE(v.CheatTombstoneAt),
		shared.Uint64BE(v.SettlementReviewSeconds),
	)
	return append(fields,
		shared.NestedCanonicalFieldV1(shared.CanonicalRepeatedFieldsV1(warnings)),
		shared.RawCanonicalFieldV1([]byte(v.SettlementReviewAuthority)))
}
