package cmd

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"testing"

	clienthelpers "cosmossdk.io/client/v2/helpers"
	"cosmossdk.io/log"
	abci "github.com/cometbft/cometbft/abci/types"
	cmttypes "github.com/cometbft/cometbft/types"
	dbm "github.com/cosmos/cosmos-db"
	"github.com/cosmos/cosmos-sdk/client/flags"
	"github.com/cosmos/cosmos-sdk/server"
	svrcmd "github.com/cosmos/cosmos-sdk/server/cmd"
	simtestutil "github.com/cosmos/cosmos-sdk/testutil/sims"
	genutiltypes "github.com/cosmos/cosmos-sdk/x/genutil/types"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"

	nodeapp "github.com/TrueOpen/node/app"
)

// runGenesisValidate runs the command as built by NewRootCmd.
func runGenesisValidate(t *testing.T, chainID string, height int64, block ...cmttypes.BlockParams) (string, error) {
	t.Helper()
	state, err := json.Marshal(startTestApp(t, chainID).DefaultGenesis())
	require.NoError(t, err)
	genesis := genutiltypes.NewAppGenesisWithVersion(chainID, state)
	genesis.InitialHeight = height
	if len(block) > 0 {
		params := cmttypes.DefaultConsensusParams()
		params.Block = block[0]
		genesis.Consensus = &genutiltypes.ConsensusGenesis{Params: params}
	}
	path := filepath.Join(t.TempDir(), "genesis.json")
	require.NoError(t, genesis.SaveAs(path))

	root := NewRootCmd()
	var output bytes.Buffer
	root.SetOut(&output)
	root.SetErr(&output)
	root.SetArgs([]string{"genesis", "validate", path})
	err = svrcmd.Execute(root, clienthelpers.EnvPrefix, t.TempDir())
	return output.String(), err
}

// startTestApp returns the app as `noded start` creates it.
func startTestApp(t *testing.T, chainID string) *nodeapp.App {
	t.Helper()
	options := viper.New()
	options.Set(flags.FlagHome, t.TempDir())
	options.Set(flags.FlagChainID, chainID)
	options.Set(server.FlagPruning, "nothing")
	factory := &startAppFactory{}
	factory.newApp(log.NewNopLogger(), dbm.NewMemDB(), nil, options)
	return factory.app
}

func TestGenesisValidateRunsTheMainnetChecks(t *testing.T) {
	_, err := runGenesisValidate(t, "trueopen-1", 1)
	require.ErrorContains(t, err, "consensus block max_gas", "the defaults have no limit")
	limits := cmttypes.BlockParams{MaxBytes: 4_000_000, MaxGas: 149_999_999}
	_, err = runGenesisValidate(t, "trueopen-1", 1, limits)
	require.ErrorContains(t, err, "got 149999999")
	limits.MaxGas = 200_000_000
	_, err = runGenesisValidate(t, "trueopen-1", 1, limits)
	require.ErrorContains(t, err, "must set hub beacon.vrf_required_from_height to 1")

	output, _ := runGenesisValidate(t, "trueopen-1", 500)
	require.Contains(t, output, "taken for an export")

	const testChain = "trueopen-localnet-1"
	output, err = runGenesisValidate(t, testChain, 1)
	require.NotContains(t, output, "taken for an export")
	requireChainNameResult(t, testChain, err)
}

func TestStartChecksTheGenesisChainName(t *testing.T) {
	const testChain = "trueopen-localnet-1"
	_, err := startTestApp(t, testChain).InitChain(&abci.RequestInitChain{
		ChainId: testChain, InitialHeight: 1, ConsensusParams: simtestutil.DefaultConsensusParams, AppStateBytes: []byte("{}"),
	})
	require.Error(t, err) // an empty genesis is refused in either build
	requireChainNameResult(t, testChain, err)
}

// requireChainNameResult expects the chain name refusal in a mainnet build only.
func requireChainNameResult(t *testing.T, chainID string, err error) {
	t.Helper()
	if nodeapp.CheckGenesisChainName(chainID) != nil {
		require.ErrorContains(t, err, "test chain name")
	} else if err != nil {
		require.NotContains(t, err.Error(), "test chain name")
	}
}
