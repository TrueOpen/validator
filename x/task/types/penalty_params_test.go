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
