package types

import (
	"testing"

	"github.com/stretchr/testify/require"

	shared "github.com/TrueOpen/node/x/shared/types"
)

func TestTimeoutFaultFieldsAreFramedOnlyWhenSet(t *testing.T) {
	params := DefaultTaskParamsV2()
	require.Empty(t, timeoutFaultCanonicalFields(params.Verification))
	params.Verification.TimeoutFaultRule = TimeoutFaultRuleRecord
	require.Len(t, timeoutFaultCanonicalFields(params.Verification), 5)
}

func TestTimeoutFaultFieldsChangeTheParamsHash(t *testing.T) {
	base := DefaultTaskParamsV2()
	if base.SchemaVersion < TaskParamsSchemaVersionV3 {
		base.SchemaVersion = TaskParamsSchemaVersionV3
	}
	seen := map[string]bool{}
	for _, set := range []func(*VerificationParamsV1){
		func(*VerificationParamsV1) {},
		func(v *VerificationParamsV1) { v.TimeoutFaultRule = 1 },
		func(v *VerificationParamsV1) { v.MaterialPauseBlocks = 1 },
		func(v *VerificationParamsV1) { v.MaterialPauseWindowBlocks = 1 },
		func(v *VerificationParamsV1) { v.MaterialPauseMaxBlocks = 1 },
	} {
		params := base
		set(&params.Verification)
		frame := shared.NewCanonicalFrameBuilderV1().Field(CanonicalTaskParamsTypedFields(params)...).Build()
		raw, err := frame.Bytes()
		require.NoError(t, err)
		seen[string(raw)] = true
	}
	require.Len(t, seen, 5)
}

func TestTimeoutFaultRuleHasLimits(t *testing.T) {
	recorded := DefaultTaskParamsV2().WithTimeoutFaultsRecorded().Verification
	require.NoError(t, recorded.validateTimeoutFaults())
	for name, tune := range map[string]func(*VerificationParamsV1){
		"timeout_fault_rule must be":            func(v *VerificationParamsV1) { v.TimeoutFaultRule = 2 },
		"material_pause fields need":            func(v *VerificationParamsV1) { v.TimeoutFaultRule = 0 },
		"requires late_unsubmitted_rule":        func(v *VerificationParamsV1) { v.LateUnsubmittedSlashTier2Bps = 1 },
		"late_submission consequence":           func(v *VerificationParamsV1) { v.LateSubmissionSlashBps = 1 },
		"objective_fault_ladder_kinds":          func(v *VerificationParamsV1) { v.ObjectiveFaultLadderKinds = 3 },
		"infer_timeout_pause fields to be zero": func(v *VerificationParamsV1) { v.InferTimeoutPauseBlocks = 1 },
		"material_pause_blocks must be in":      func(v *VerificationParamsV1) { v.MaterialPauseBlocks = 0 },
		"require material_lock_rule":            func(v *VerificationParamsV1) { v.MaterialLockRule = MaterialLockRuleBuilder },
		"[1, material_pause_max_blocks]":        func(v *VerificationParamsV1) { v.MaterialPauseMaxBlocks = v.MaterialPauseBlocks - 1 },
		"material_pause_max_blocks at most":     func(v *VerificationParamsV1) { v.MaterialPauseMaxBlocks = materialPauseMaximum + 1 },
		"material_pause_window_blocks in":       func(v *VerificationParamsV1) { v.MaterialPauseWindowBlocks = 0 },
	} {
		v := recorded
		tune(&v)
		require.ErrorContains(t, v.validateTimeoutFaults(), name)
	}
	noPause := recorded
	noPause.MaterialPauseBlocks, noPause.MaterialPauseWindowBlocks, noPause.MaterialPauseMaxBlocks = 0, 0, 0
	require.NoError(t, noPause.validateTimeoutFaults())
	twoOutputs := recorded
	twoOutputs.ObjectiveFaultLadderKinds = ladderOutputEquivocation
	require.NoError(t, twoOutputs.validateTimeoutFaults())
}

func TestTimeoutFaultRuleIsNotSetBack(t *testing.T) {
	before := DefaultTaskParamsV2().Verification
	recorded := DefaultTaskParamsV2().WithTimeoutFaultsRecorded().Verification
	require.NoError(t, CheckTimeoutFaultRuleChange(before, recorded))
	require.NoError(t, CheckTimeoutFaultRuleChange(before, before))
	require.NoError(t, CheckTimeoutFaultRuleChange(recorded, recorded))
	require.Error(t, CheckTimeoutFaultRuleChange(recorded, before))
}
