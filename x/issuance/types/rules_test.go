package types

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestReferences(t *testing.T) {
	for _, valid := range []string{"A", "IN-2027.01_1", strings.Repeat("Z", 36)} {
		require.NoError(t, ValidateDepositReference(valid))
		require.NoError(t, ValidateWithdrawalReference(valid))
	}
	uuid := "6f9619ff-8b86-4d01-b42d-00cf4fc964ff"
	require.NoError(t, ValidateWithdrawalReference(uuid))
	require.Error(t, ValidateDepositReference(uuid), "one deposit has one spelling")
	for _, invalid := range []string{"", strings.Repeat("A", 37), "A B", "A\n", "A/B", "É", "A\x00"} {
		require.Error(t, ValidateDepositReference(invalid), "%q", invalid)
		require.Error(t, ValidateWithdrawalReference(invalid), "%q", invalid)
	}
}

func TestDefaultGenesisIsValid(t *testing.T) {
	require.NoError(t, DefaultGenesis().Validate())
}
