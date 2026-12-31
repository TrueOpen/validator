package types

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDepositReferences(t *testing.T) {
	for _, valid := range []string{"A", "IN-2027.01_1", strings.Repeat("Z", 36)} {
		require.NoError(t, ValidateDepositReference(valid))
	}
	for _, invalid := range []string{
		"", strings.Repeat("A", 37), "A B", "A\n", "A/B", "\u00c9", "A\x00", "-", "._-",
		"6f9619ff-8b86-4d01-b42d-00cf4fc964ff", // One deposit has one spelling.
	} {
		require.Error(t, ValidateDepositReference(invalid), "%q", invalid)
	}
}

func TestAWithdrawalReferenceIsAUUID(t *testing.T) {
	const uuid = "6f9619ff-8b86-4d01-b42d-00cf4fc964ff"
	require.NoError(t, ValidateWithdrawalReference(uuid))
	for _, invalid := range []string{
		"", strings.ToUpper(uuid), "{" + uuid + "}", uuid + "0", uuid[:35], strings.ReplaceAll(uuid, "-", ""),
		"6f9619ff-8b86-4d01-b42d-00cf4fc964fg", "6f9619ff08b86-4d01-b42d-00cf4fc964ff", "6f9619f-f8b86-4d01-b42d-00cf4fc964ff",
		"6222021234567890123", "john-smith", "OUT-1", strings.Repeat("a", 36), strings.Repeat("-", 36), strings.Repeat("0", 64),
	} {
		require.Error(t, ValidateWithdrawalReference(invalid), "%q", invalid)
	}
}

func TestDefaultGenesisIsValid(t *testing.T) {
	require.NoError(t, DefaultGenesis().Validate())
}
