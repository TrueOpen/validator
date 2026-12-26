package app

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"

	"github.com/cosmos/cosmos-sdk/codec"
	sdk "github.com/cosmos/cosmos-sdk/types"
	genutiltypes "github.com/cosmos/cosmos-sdk/x/genutil/types"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shieldtypes "github.com/TrueOpen/node/x/shield/types"
)

// developmentAddresses are accounts whose keys are not secret or are shared with
// test networks: the ones in config/*_genesis_seed.json, and the first ten
// accounts of the public "test test ... junk" mnemonic that Ethereum tools ship.
var developmentAddresses = append([]string{
	// faucet of both seed files
	"trueopen1pveu8re8vr7u3l7cgvgal4fcmf0pkygektmq28",
	// Builders, localnet then testnet
	"trueopen1zxpnl7qm588xhfr4vnh6sunjarl0t83lzhseks",
	"trueopen1668vt9fpa97h65c76kskhah0ep6kk39zsv4y05",
	"trueopen1s7xj7hqja40mxgksz8ec3g4rf30ahxddlpd832",
	"trueopen1dhszhs56j2lsv03thry07xwffr6qtrqcz5yqyc",
	"trueopen10n2x854ssp04l70xfr9askcdmun2087htyee2x",
	"trueopen18urhfdqydxyl0yteggzf7598rkj7t2pssfy6ld",
	// GPU nodes, in both
	"trueopen1j5me037hs26kmqz7xy6s5f0y224trsphlqjfd2",
	"trueopen13f2wj4cc90la25k5dljj4ktukp7chremmddxqv",
	"trueopen1q8fazf4duvmw5as74kgyyezdxdewahzydav3vl",
	"trueopen1zz29gdunukh0dsckd5kmete0hmnu6d0ta55vgj",
}, publicMnemonicAddresses()...)

func publicMnemonicAddresses() []string {
	out := make([]string, 0, 10)
	for _, raw := range []string{
		"f39fd6e51aad88f6f4ce6ab8827279cfffb92266",
		"70997970c51812dc3a010c7d01b50e0d17dc79c8",
		"3c44cdddb6a900fa2b585dd299e03d12fa4293bc",
		"90f79bf6eb2c4f870365e785982e1f101e93b906",
		"15d34aaf54267db7d7c367839aaf71a00a2c6a65",
		"9965507d1a55bcc2695c58ba16fb37d819b0a4dc",
		"976ea74026e726554db657fa54763abd0c3a0aa9",
		"14dc79964da2c08b23698b3d3cc7ca32193d9955",
		"23618e81e3f5cdf7f54c3d65f7fbc0abf5b21e8f",
		"a0ee7a142d267c1f36714e4a8f75612f20a79720",
	} {
		address, err := hex.DecodeString(raw)
		if err != nil {
			panic(err)
		}
		out = append(out, sdk.MustBech32ifyAddressBytes(AccountAddressPrefix, address))
	}
	return out
}

// CheckGenesisChainName refuses to start a chain under a test or testnet name
// with a binary built with `-tags mainnet`. Every mainnet safeguard is chosen by
// the chain name, so a mainnet genesis with such a name would skip all of them.
//
// Only a genesis is refused: a node of a running test chain keeps working.
func CheckGenesisChainName(chainID string) error {
	return checkGenesisChainName(mainnetBuild, chainID)
}

func checkGenesisChainName(mainnetBuild bool, chainID string) error {
	if !mainnetBuild || shieldtypes.RequiresMainnetSafeguards(chainID) {
		return nil
	}
	return fmt.Errorf("chain %q has a test chain name, which turns the mainnet safeguards off, and this is a mainnet build: "+
		"correct the chain-id, or use a binary built without -tags mainnet", chainID)
}

// RequireGenesisChainName makes InitChain run CheckGenesisChainName.
func (app *App) RequireGenesisChainName() { app.checkGenesisChainName = true }

// CheckMainnetGenesis refuses a fresh mainnet genesis that still carries
// development settings. It does nothing on a test chain or the public testnet.
//
// An export that is imported again is not checked: anyone can send coins to a
// development address on a running chain, and that must not stop the chain from
// being restored. It starts at a later height and carries no genesis
// transactions.
func CheckMainnetGenesis(cdc codec.JSONCodec, chainID string, initialHeight int64, appState json.RawMessage) error {
	if !shieldtypes.RequiresMainnetSafeguards(chainID) {
		return nil
	}
	var modules map[string]json.RawMessage
	if err := json.Unmarshal(appState, &modules); err != nil {
		return fmt.Errorf("decode genesis app_state: %w", err)
	}
	var genutil struct {
		GenTxs []json.RawMessage `json:"gen_txs"`
	}
	if raw, ok := modules[genutiltypes.ModuleName]; ok {
		if err := json.Unmarshal(raw, &genutil); err != nil {
			return fmt.Errorf("decode genutil genesis: %w", err)
		}
	}
	if initialHeight > 1 && len(genutil.GenTxs) == 0 {
		return nil
	}
	for _, address := range developmentAddresses {
		raw, err := sdk.GetFromBech32(address, AccountAddressPrefix)
		if err != nil {
			return fmt.Errorf("development address %s: %w", address, err)
		}
		// A validator appears under its operator prefix.
		for _, form := range []string{address, sdk.MustBech32ifyAddressBytes(AccountAddressPrefix+"valoper", raw)} {
			if bytes.Contains(appState, []byte(form)) {
				return fmt.Errorf("genesis of chain %q contains the development address %s", chainID, form)
			}
		}
	}

	var hub hubtypes.GenesisState
	if err := cdc.UnmarshalJSON(modules[hubtypes.ModuleName], &hub); err != nil {
		return fmt.Errorf("decode hub genesis: %w", err)
	}
	if from := hub.Params.Beacon.VrfRequiredFromHeight; from != 1 {
		return fmt.Errorf("genesis of chain %q must set hub beacon.vrf_required_from_height to 1, got %d", chainID, from)
	}
	return nil
}
