package types

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFaultPauseRules(t *testing.T) {
	ready := DefaultTaskParams().WithTimeoutFaultsRecorded().Verification
	ready.V1ProtocolEnabled = true
	ready.FaultPauseRules = RecommendedFaultPauseRules()
	require.NoError(t, ready.validateFaultPauses())
	require.Nil(t, ready.FaultPauseRule(FaultPauseKindV1_FAULT_PAUSE_KIND_V1_INFER_TIMEOUT))
	require.Equal(t, uint64(5_400), ready.FaultPauseRule(FaultPauseKindV1_FAULT_PAUSE_KIND_V1_PROBE_REFUSAL).BaseBlocks)

	for name, change := range map[string]func(*VerificationParamsV1){
		"rule 0":          func(v *VerificationParamsV1) { v.TimeoutFaultRule = TimeoutFaultRulePenalize },
		"no V1":           func(v *VerificationParamsV1) { v.V1ProtocolEnabled = false },
		"nothing":         func(v *VerificationParamsV1) { v.FaultPauseRules[0] = nil },
		"no kind":         func(v *VerificationParamsV1) { v.FaultPauseRules[0].Kind = 0 },
		"unknown kind":    func(v *VerificationParamsV1) { v.FaultPauseRules[3].Kind = 6 },
		"twice":           func(v *VerificationParamsV1) { v.FaultPauseRules[1].Kind = v.FaultPauseRules[0].Kind },
		"descending":      func(v *VerificationParamsV1) { v.FaultPauseRules[0].Kind = 5 },
		"free":            func(v *VerificationParamsV1) { v.FaultPauseRules[0].FreeCount = 65 },
		"no window":       func(v *VerificationParamsV1) { v.FaultPauseRules[0].WindowBlocks = 0 },
		"window":          func(v *VerificationParamsV1) { v.FaultPauseRules[0].WindowBlocks = FaultPauseWindowMaximum + 1 },
		"no base":         func(v *VerificationParamsV1) { v.FaultPauseRules[0].BaseBlocks = 0 },
		"max below base":  func(v *VerificationParamsV1) { v.FaultPauseRules[0].MaxBlocks = 1_799 },
		"max is too long": func(v *VerificationParamsV1) { v.FaultPauseRules[0].MaxBlocks = faultPauseBlocksMaximum + 1 },
	} {
		v := ready
		v.FaultPauseRules = RecommendedFaultPauseRules()
		change(&v)
		require.ErrorContains(t, v.validateFaultPauses(), "fault_pause_rules", name)
	}
	ready.FaultPauseRules = nil
	require.NoError(t, ready.validateFaultPauses())
}

func TestFaultPauseRulesNeedTheV1Schema(t *testing.T) {
	params := DefaultTaskParamsV2()
	params.Verification.FaultPauseRules = RecommendedFaultPauseRules()
	require.ErrorContains(t, params.Validate(), "schema_version")
}
