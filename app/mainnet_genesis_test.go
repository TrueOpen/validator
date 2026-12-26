package app

import (
	"bytes"
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"

	"cosmossdk.io/log"
	abci "github.com/cometbft/cometbft/abci/types"
	dbm "github.com/cosmos/cosmos-db"
	"github.com/cosmos/cosmos-sdk/baseapp"
	simtestutil "github.com/cosmos/cosmos-sdk/testutil/sims"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/require"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	timelocktypes "github.com/TrueOpen/node/x/timelock/types"
)

func TestCheckMainnetGenesis(t *testing.T) {
	cdc := bootAppMinimal(t).appCodec
	state := func(vrfFrom uint64, extra string) json.RawMessage {
		hub := hubtypes.DefaultGenesis()
		hub.Params.Beacon.VrfRequiredFromHeight = vrfFrom
		raw, err := cdc.MarshalJSON(hub)
		require.NoError(t, err)
		timelock := timelocktypes.DefaultGenesis()
		timelock.Params.CancellerAddress = sdk.AccAddress(bytes.Repeat([]byte{7}, 20)).String()
		delay, err := cdc.MarshalJSON(timelock)
		require.NoError(t, err)
		out, err := json.Marshal(map[string]json.RawMessage{hubtypes.ModuleName: raw, timelocktypes.ModuleName: delay, "other": json.RawMessage(`{"a":["` + extra + `"]}`)})
		require.NoError(t, err)
		return out
	}
	check := func(chainID string, height int64, raw json.RawMessage) error {
		return CheckMainnetGenesis(cdc, chainID, height, raw)
	}

	require.NoError(t, check("trueopen-1", 1, state(1, "")))
	require.ErrorContains(t, check("trueopen-1", 1, state(0, "")), "vrf_required_from_height")
	require.ErrorContains(t, check("trueopen-1", 0, state(2, "")), "vrf_required_from_height")
	for _, address := range developmentAddresses {
		require.ErrorContains(t, check("trueopen-1", 1, state(1, address)), address)
		raw, err := sdk.GetFromBech32(address, AccountAddressPrefix)
		require.NoError(t, err)
		operator := sdk.MustBech32ifyAddressBytes(AccountAddressPrefix+"valoper", raw)
		require.ErrorContains(t, check("trueopen-1", 1, state(1, operator)), operator)

		checksummed := common.BytesToAddress(raw).Hex()
		require.ErrorContains(t, check("trueopen-1", 1, state(1, checksummed)), strings.ToLower(checksummed[2:]))

		for _, chainID := range []string{"trueopen-testnet-1", "trueopen-localnet-1", "trueopen-test-1"} {
			require.NoError(t, check(chainID, 1, state(0, address)))
		}
		// Coins sent to a development address must not stop a restore.
		require.NoError(t, check("trueopen-1", 500, state(1, address)))
		require.True(t, SkipsMainnetGenesisCheck("trueopen-1", 500, state(1, address)))
	}

	// A new chain may also start at a later height; its genesis transactions
	// tell it from an export.
	fresh := bytes.Replace(state(0, ""), []byte("{"), []byte(`{"genutil":{"gen_txs":[{}]},`), 1)
	require.ErrorContains(t, check("trueopen-1", 500, fresh), "vrf_required_from_height")
	require.False(t, SkipsMainnetGenesisCheck("trueopen-1", 500, fresh))
	require.False(t, SkipsMainnetGenesisCheck("trueopen-testnet-1", 500, state(0, "")))
}

// InitChain itself must run the check, not only the function.
func TestInitChainRunsTheMainnetGenesisCheck(t *testing.T) {
	const chainID = "trueopen-1"
	application := New(log.NewNopLogger(), dbm.NewMemDB(), nil, true, smokeAppOptions(), baseapp.SetChainID(chainID))
	state, err := json.Marshal(application.DefaultGenesis())
	require.NoError(t, err)
	_, err = application.InitChain(&abci.RequestInitChain{
		ChainId: chainID, InitialHeight: 1, ConsensusParams: simtestutil.DefaultConsensusParams, AppStateBytes: state,
	})
	require.ErrorContains(t, err, "must set hub beacon.vrf_required_from_height to 1")
}

func TestCheckGenesisChainName(t *testing.T) {
	testNames := []string{"trueopen-testnet-1", "trueopen-test-1", "trueopen-devnet-1", "trueopen-localnet-1", "trueopen-e2e-1", "testing", "localnet"}
	for _, chainID := range testNames {
		require.NoError(t, checkGenesisChainName(false, chainID))
		require.ErrorContains(t, checkGenesisChainName(true, chainID), "test chain name")
	}
	for _, chainID := range []string{"trueopen-1", "trueopen-testnett-1", "trueopen"} {
		require.NoError(t, checkGenesisChainName(true, chainID))
	}
}

// `noded start` asks for the check in InitChain. An app that does not, as in the
// other tests of this repository, may use a test name in either build.
func TestInitChainChecksTheGenesisChainName(t *testing.T) {
	const chainID = "trueopen-localnet-1"
	application := New(log.NewNopLogger(), dbm.NewMemDB(), nil, true, smokeAppOptions(), baseapp.SetChainID(chainID))
	application.RequireGenesisChainName()
	_, err := application.InitChain(&abci.RequestInitChain{
		ChainId: chainID, InitialHeight: 1, ConsensusParams: simtestutil.DefaultConsensusParams, AppStateBytes: []byte("{}"),
	})
	require.Error(t, err) // an empty genesis is refused either way
	if mainnetBuild {
		require.ErrorContains(t, err, "test chain name")
	} else {
		require.NotContains(t, err.Error(), "test chain name")
	}
}

// A new address in a seed file must also be listed as a development address.
func TestSeedFileAddressesAreDevelopmentAddresses(t *testing.T) {
	for _, path := range []string{"../config/localnet_genesis_seed.json", "../config/testnet_genesis_seed.json"} {
		raw, err := os.ReadFile(path)
		require.NoError(t, err)
		found := regexp.MustCompile(`trueopen1[02-9ac-hj-np-z]{38}`).FindAllString(string(raw), -1)
		require.NotEmpty(t, found)
		for _, address := range found {
			require.Contains(t, developmentAddresses, address, path)
		}
	}
}
