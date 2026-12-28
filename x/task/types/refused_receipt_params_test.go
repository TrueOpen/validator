package types

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRefusedReceiptParams(t *testing.T) {
	base := DefaultTaskParams().WithV1Recommended(2)
	require.Zero(t, base.Verification.MaxRefusedReceiptRecordsPerPeriod)
	on := base.WithRecommendedRefusedReceiptRecords()
	require.NoError(t, on.Validate())
	require.NoError(t, on.WithRecommendedReceiptWindow().Validate())
	require.Nil(t, refusedReceiptCanonicalFields(base.Verification))
	require.Len(t, refusedReceiptCanonicalFields(on.Verification), 2)

	on.Verification.MaxRefusedReceiptRecordsPerPeriod = maxRefusedReceiptRecordsPerPeriod
	require.NoError(t, on.Validate())
	on.Verification.MaxRefusedReceiptRecordsPerPeriod++
	require.Error(t, on.Validate())

	old := DefaultTaskParams()
	old.Verification.MaxRefusedReceiptRecordsPerPeriod = 1
	require.Error(t, old.Validate(), "only with the V1 protocol")
}
