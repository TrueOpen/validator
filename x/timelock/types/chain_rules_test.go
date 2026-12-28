package types

import (
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"
)

func TestDelayFloorDependsOnTheChain(t *testing.T) {
	params := DefaultParams()
	params.DelaySeconds = MainnetMinDelaySeconds - 1
	for _, chainID := range []string{"trueopen-1", "trueopen-mainnet-1", "unknown", "", "trueopen-testnet-", "trueopen-testnet-X"} {
		require.ErrorContains(t, params.ValidateForChain(chainID), "delay_seconds", chainID)
		require.NoError(t, DefaultParams().ValidateForChain(chainID))
	}
	params.DelaySeconds = RecommendedTestnetDelaySeconds
	for _, chainID := range []string{"trueopen-testnet-1", "trueopen-devnet-1", "trueopen-localnet-1", "node-simapp"} {
		require.NoError(t, params.ValidateForChain(chainID), chainID)
	}
	params.DelaySeconds = 0
	require.Error(t, params.ValidateForChain("trueopen-testnet-1"))
}

func TestValidateMainnetGenesis(t *testing.T) {
	genesis := DefaultGenesis()
	require.ErrorContains(t, genesis.ValidateMainnetGenesis(), "canceller_address")
	genesis.Params.CancellerAddress = sdk.AccAddress(make([]byte, 20)).String()
	require.NoError(t, genesis.ValidateMainnetGenesis())
	genesis.PendingCancellerAddress = sdk.AccAddress(append(make([]byte, 19), 1)).String()
	require.NoError(t, genesis.Validate())
	require.ErrorContains(t, genesis.ValidateMainnetGenesis(), "under way")
	genesis.PendingCancellerAddress = genesis.Params.CancellerAddress
	require.ErrorContains(t, genesis.Validate(), "already")
	genesis.PendingCancellerAddress = "nobody"
	require.ErrorContains(t, genesis.Validate(), "pending_canceller_address")
	genesis.PendingCancellerAddress = ""
	genesis.Params.DelaySeconds--
	require.ErrorContains(t, genesis.ValidateMainnetGenesis(), "delay_seconds")
}
