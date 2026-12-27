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
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	dbm "github.com/cosmos/cosmos-db"
	"github.com/cosmos/cosmos-sdk/baseapp"
	simtestutil "github.com/cosmos/cosmos-sdk/testutil/sims"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/require"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
)

func TestCheckMainnetGenesis(t *testing.T) {
	cdc := bootAppMinimal(t).appCodec
	state := func(vrfFrom uint64, extra string) json.RawMessage {
		genesis := newMainnetGenesis()
		genesis.hub.Params.Beacon.VrfRequiredFromHeight = vrfFrom
		sections := genesis.sections(cdc)
		sections["other"] = json.RawMessage(`{"a":["` + extra + `"]}`)
		out, err := json.Marshal(sections)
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

func TestCheckMainnetBlockLimits(t *testing.T) {
	const gas, size = 200_000_000, 4_000_000
	require.GreaterOrEqual(t, uint64(mainnetMinBlockGas), hubtypes.RecommendedV1MaxBypassGasPerBlock+hubtypes.RecommendedV1MaxCustodyBypassGasPerBlock,
		"a block has room for every exempt transaction")
	fresh, exported := json.RawMessage(`{}`), json.RawMessage(`{"genutil":{"gen_txs":[]}}`)
	require.NoError(t, CheckMainnetBlockLimits("trueopen-1", 1, fresh, size, gas))
	for want, limits := range map[string][2]int64{
		"max_gas of chain \"trueopen-1\" must be 150000000 to 250000000, got 149999999": {size, 149_999_999},
		"got 250000001": {size, 250_000_001},
		"got -1":        {size, -1},
		"max_bytes of chain \"trueopen-1\" must be 4000000 to 8388608, got 3999999": {3_999_999, gas},
		"got 22020096": {22_020_096, gas},
	} {
		require.ErrorContains(t, CheckMainnetBlockLimits("trueopen-1", 1, fresh, limits[0], limits[1]), want)
		require.NoError(t, CheckMainnetBlockLimits("trueopen-testnet-1", 1, fresh, limits[0], limits[1]))
		require.NoError(t, CheckMainnetBlockLimits("trueopen-1", 500, exported, limits[0], limits[1]), "a running chain has its own limits")
	}
	require.Error(t, CheckMainnetBlockLimits("trueopen-1", 500, json.RawMessage(`{"genutil":{"gen_txs":[{}]}}`), size, -1))
}

// InitChain and the validate command both ask.
func TestInitChainChecksTheBlockLimits(t *testing.T) {
	db := dbm.NewMemDB()
	t.Cleanup(func() { _ = db.Close() })
	app := New(log.NewNopLogger(), db, nil, true, smokeAppOptions(), baseapp.SetChainID(mainnetTestChainID))
	genesis := newMainnetGenesis()
	raw, err := json.Marshal(genesis.sections(app.appCodec))
	require.NoError(t, err)
	for _, params := range []*cmtproto.ConsensusParams{nil, simtestutil.DefaultConsensusParams} {
		_, err = app.InitChain(&abci.RequestInitChain{ChainId: mainnetTestChainID, InitialHeight: 1, ConsensusParams: params, AppStateBytes: raw})
		require.ErrorContains(t, err, "consensus block max_")
	}
}
