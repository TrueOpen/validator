package types

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRequiresMainnetSafeguards(t *testing.T) {
	for _, chainID := range []string{
		"", " ", "trueopen-1", "trueopen-mainnet-1", "trueopen-loadtest-3",
		"trueopen-testnet", "trueopen-testnet-", "trueopen-testnet- x", "trueopen-testnet-1 ", " trueopen-testnet-1", "Trueopen-testnet-1", "trueopen-testnet-X",
		"trueopen-devnet", "trueopen-devnet-", "trueopen-devnet-X", "xtrueopen-devnet-1", "TESTING",
	} {
		require.True(t, RequiresMainnetSafeguards(chainID), "%q", chainID)
	}
	for _, chainID := range []string{
		"trueopen-testnet-1", "trueopen-testnet-2.b", "trueopen-devnet-1", "trueopen-localnet-1", "trueopen-e2e-1", "trueopen-test-1",
		"testing", "localnet", "devnet", "node-simapp",
	} {
		require.False(t, RequiresMainnetSafeguards(chainID), "%q", chainID)
	}
}
