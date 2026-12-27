package types

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestStepFailureLimitBounds(t *testing.T) {
	require.Zero(t, DefaultHubParams().MaxEndBlockStepFailureSeconds)
	require.NoError(t, DefaultHubParams().Validate())
	v4 := HubParamsV2{SchemaVersion: HubParamsSchemaVersionV4}
	for limit, ok := range map[uint64]bool{
		0: true, 1: false, MinEndBlockStepFailureSeconds - 1: false, MinEndBlockStepFailureSeconds: true,
		RecommendedMaxEndBlockStepFailureSeconds: true, MaxEndBlockStepFailureSeconds: true, MaxEndBlockStepFailureSeconds + 1: false,
	} {
		v4.MaxEndBlockStepFailureSeconds = limit
		require.Equal(t, ok, validateStepFailureLimit(v4) == nil, limit)
	}
	old := DefaultHubParams()
	old.MaxEndBlockStepFailureSeconds = RecommendedMaxEndBlockStepFailureSeconds
	require.ErrorContains(t, old.Validate(), "requires Hub schema_version 4")
}

// The parameter hash covers the limit from schema version 4 on and does not
// change below it.
func TestStepFailureLimitIsPartOfTheHash(t *testing.T) {
	old := DefaultHubParams()
	require.Nil(t, stepFailureLimitCanonicalValues(old))
	v4 := DefaultHubParams()
	v4.SchemaVersion, v4.Economics = HubParamsSchemaVersionV4, &EconomicsParamsV1{
		ModelRegistrationDeposit: AmountFromUint64(0), TreasuryAnnualSpendCap: AmountFromUint64(0), TreasuryLargeSpendAmount: AmountFromUint64(0),
	}
	require.Len(t, CanonicalHubParamsTypedFields(v4), len(CanonicalHubParamsTypedFields(old))+2)
	zero, err := HubParamsHash("chain", 1, v4)
	require.NoError(t, err)
	v4.MaxEndBlockStepFailureSeconds = RecommendedMaxEndBlockStepFailureSeconds
	set, err := HubParamsHash("chain", 1, v4)
	require.NoError(t, err)
	require.NotEqual(t, zero, set)
}
