package types

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPenaltyFieldsAreFramedOnlyWhenSet(t *testing.T) {
	params := DefaultTaskParamsV2()
	require.Empty(t, penaltyCanonicalFields(params.Verification))
	params.Verification.WithdrawHoldMaxBlocks = 1
	require.Len(t, penaltyCanonicalFields(params.Verification), 7)

	fee := DefaultTaskParamsV2().WithFeeRuleV5().Fee
	before := canonicalTaskFeeParamsFields(fee)
	fee.QuotaRetryIntervalBlocks = 25
	require.Len(t, canonicalTaskFeeParamsFields(fee), len(before)+1)
	require.ErrorContains(t, validateFeeParams(fee, false), "quota_retry_interval_blocks is not supported")
}

func TestInferTimeoutPauseHasLimits(t *testing.T) {
	for _, c := range []struct {
		free          uint32
		window, pause uint64
		valid         bool
	}{
		{0, 0, 0, true},
		{2, 1, 1, true},
		{2, 9_000, 1_500, true},
		{100, 216_000, 9_000, true},
		{0, 9_000, 1_500, false},
		{1, 9_000, 1_500, false},
		{101, 9_000, 1_500, false},
		{2, 0, 1_500, false},
		{2, 216_001, 1_500, false},
		{2, 9_000, 0, false},
		{2, 9_000, 9_001, false},
	} {
		v := DefaultTaskParamsV2().Verification
		v.InferTimeoutPauseFree, v.InferTimeoutPauseWindowBlocks, v.InferTimeoutPauseBlocks = c.free, c.window, c.pause
		if err := v.validatePenalties(); c.valid {
			require.NoError(t, err, c)
		} else {
			require.ErrorContains(t, err, "infer_timeout_pause", c)
		}
		v.ObjectiveFaultLadderKinds = 4
		require.ErrorContains(t, v.validatePenalties(), "objective_fault_ladder_kinds")
	}
}
