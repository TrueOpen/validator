package types

import (
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"
)

func freezeTestParams() TaskParamsV1 {
	return v1TestParams().WithRecommendedFreeze(sdk.AccAddress(make([]byte, 20)).String())
}

func TestFreezeParams(t *testing.T) {
	require.NoError(t, freezeTestParams().Validate())
	require.False(t, v1TestParams().Verification.FreezeOn())

	for name, change := range map[string]func(*VerificationParamsV1){
		"fields 254-264":                    func(v *VerificationParamsV1) { v.FreezeRule = 0 },
		"freeze_rule must be":               func(v *VerificationParamsV1) { v.FreezeRule = 2 },
		"requires objective_fault_ladder":   func(v *VerificationParamsV1) { v.ObjectiveFaultLadderKinds = 1 },
		"requires withdraw_hold_max_blocks": func(v *VerificationParamsV1) { v.PenaltyLockMaxBlocks = 2*v.WithdrawHoldMaxBlocks - 1 },
		"requires recheck_unpaid_orders":    func(v *VerificationParamsV1) { v.RecheckUnpaidOrders = 0 },
		"requires must_audit_orders":        func(v *VerificationParamsV1) { v.MustAuditOrders = 0 },
		"requires material_lock_rule":       func(v *VerificationParamsV1) { v.MaterialLockRule = 0 },
		"requires timeout_fault_rule":       func(v *VerificationParamsV1) { v.TimeoutFaultRule = 0 },
		"requires batch_settlement_period":  func(v *VerificationParamsV1) { v.BatchSettlementPeriodBlocks = 0 },
		"requires v1_protocol_enabled":      func(v *VerificationParamsV1) { v.V1ProtocolEnabled = false },
		"at most freeze_max_seconds": func(v *VerificationParamsV1) {
			v.FreezeMaxSeconds = v.FreezeMinSeconds + v.FreezeStopDispatchLeadSeconds - 1
		},
		"freeze_inflight_cap must":           func(v *VerificationParamsV1) { v.FreezeInflightCap = 0 },
		"freeze_block_gap_max_seconds must":  func(v *VerificationParamsV1) { v.FreezeBlockGapMaxSeconds = 0 },
		"freeze_outage_credit_max_seconds":   func(v *VerificationParamsV1) { v.FreezeOutageCreditMaxSeconds = freezeSecondsMaximum + 1 },
		"freeze_sweep_orders_per_block must": func(v *VerificationParamsV1) { v.FreezeSweepOrdersPerBlock = 3 },
		"cheat_tombstone_at must":            func(v *VerificationParamsV1) { v.CheatTombstoneAt = 4 },
		"settlement_review_seconds must":     func(v *VerificationParamsV1) { v.SettlementReviewSeconds = 0 },
		"warning_seconds must ascend":        func(v *VerificationParamsV1) { v.SettlementReviewWarningSeconds = []uint64{5, 5} },
		"warning_seconds has more":           func(v *VerificationParamsV1) { v.SettlementReviewWarningSeconds = make([]uint64, 9) },
		"settlement_review_authority":        func(v *VerificationParamsV1) { v.SettlementReviewAuthority = "x" },
	} {
		t.Run(name, func(t *testing.T) {
			v := freezeTestParams().Verification
			change(&v)
			require.ErrorContains(t, v.validateFreeze(), name)
		})
	}
	last := freezeTestParams().Verification
	last.SettlementReviewWarningSeconds = []uint64{last.SettlementReviewSeconds}
	require.Error(t, last.validateFreeze())
	last.SettlementReviewWarningSeconds = nil
	require.NoError(t, last.validateFreeze())
}

// Outside a test program the rule is refused, whatever else is set.
func TestFreezeRuleIsNotForChains(t *testing.T) {
	was := freezeRuleAllowed
	defer func() { freezeRuleAllowed = was }()
	freezeRuleAllowed = func() bool { return false }
	require.ErrorContains(t, freezeTestParams().Validate(), "not supported by this version")
	require.NoError(t, v1TestParams().Validate())
}

func TestFreezeRuleIsSetByGenesisOnly(t *testing.T) {
	on, off := freezeTestParams().Verification, v1TestParams().Verification
	require.NoError(t, CheckFreezeRuleChange(on, on))
	require.Error(t, CheckFreezeRuleChange(on, off))
	require.Error(t, CheckFreezeRuleChange(off, on))
	gap := on
	gap.FreezeBlockGapMaxSeconds++
	require.Error(t, CheckFreezeRuleChange(on, gap))
	longer := on
	longer.FreezeMaxSeconds++
	require.NoError(t, CheckFreezeRuleChange(on, longer))
}
