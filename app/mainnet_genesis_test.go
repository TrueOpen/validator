package app

import (
	"bytes"
	"encoding/json"
	"os"
	"regexp"
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
)

func TestCheckMainnetGenesis(t *testing.T) {
	cdc := bootAppMinimal(t).appCodec
	state := func(vrfFrom uint64, extra string) json.RawMessage {
		hub := hubtypes.DefaultGenesis()
		hub.Params.Beacon.VrfRequiredFromHeight = vrfFrom
		raw, err := cdc.MarshalJSON(hub)
		require.NoError(t, err)
		out, err := json.Marshal(map[string]json.RawMessage{hubtypes.ModuleName: raw, "other": json.RawMessage(`{"a":["` + extra + `"]}`)})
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

		for _, chainID := range []string{"trueopen-testnet-1", "trueopen-localnet-1", "trueopen-test-1"} {
			require.NoError(t, check(chainID, 1, state(0, address)))
		}
		// Coins sent to a development address must not stop a restore.
		require.NoError(t, check("trueopen-1", 500, state(1, address)))
	}

	// A new chain may also start at a later height; its genesis transactions
	// tell it from an export.
	fresh := bytes.Replace(state(0, ""), []byte("{"), []byte(`{"genutil":{"gen_txs":[{}]},`), 1)
	require.ErrorContains(t, check("trueopen-1", 500, fresh), "vrf_required_from_height")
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
