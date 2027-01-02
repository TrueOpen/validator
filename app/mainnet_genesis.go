package app

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/cosmos/cosmos-sdk/codec"
	sdk "github.com/cosmos/cosmos-sdk/types"
	genutiltypes "github.com/cosmos/cosmos-sdk/x/genutil/types"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shieldtypes "github.com/TrueOpen/node/x/shield/types"
)

// developmentAddresses are accounts whose keys are not secret or are shared with
// test networks: the ones in config/*_genesis_seed.json, and the first ten
// accounts of the public "test test ... junk" mnemonic that Ethereum tools ship.
//
// Once mainnet runs, do not add an address that its genesis contains: a new node
// that syncs from the first block runs InitChain again and would refuse it.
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
	// every account in the genesis of the public testnet, trueopen-testnet-1
	"trueopen12wjsd505skkgmj9ck3u2ezkgzxwcvz6299lt4u",
	"trueopen13ewt3nm9hst58s7k2z30x7lp2qt5k8yp7wd9n5",
	"trueopen13fj8lle73sw8se2j6aqpyj4v3p9wl3l9mu4trv",
	"trueopen150w073m4pxrpsm07ztlesgxh03sr5xr20v2mhm",
	"trueopen152zn6qdzyge52t2jcqj2ykgew9nr6vsefwvm6k",
	"trueopen158d5qd4utrlj32y7rx4dvytzz4x3fsj69cdqdw",
	"trueopen16ggnnftcvve7r4dfpvnc7krx2qe585rtp4ssxx",
	"trueopen17v252c9lrvmzgrucxdageq489cfsa25veyk8z5",
	"trueopen19hmq66ct0uq6fvyh3swvup4cjjd3csmx95nsy7",
	"trueopen1c4cua204erav47wnzcxrjs3v8yj3lrhc70766a",
	"trueopen1c52k80avs326v4ul5udmpw8y7m9vvwc4pelf26",
	"trueopen1cnaemg5uwgu3spa6798xqgn0ydxh4xekxt402e",
	"trueopen1dksclkuhnqd2fqj2jcsfq6k0mhqglyx4az9rgk",
	"trueopen1esmemmfaqg30xstn078psfpzjqravgjjy932nm",
	"trueopen1f4pksfuwqpujp36g3lqm5032zjkngfyeh3eud7",
	"trueopen1g9xlv6pu2yn4m39qz8f3effl6d0cy83eep9m82",
	"trueopen1jq52n0um8lm3d68e3xg60gmd33plygcxfkqz3l",
	"trueopen1k9uq5gc0fp40x3g89ls6x3uksza6dr6w64gfkp",
	"trueopen1ldlfvxqsayu48qe87xjgxd2vaxp45v62g5258c",
	"trueopen1lkywvjhspjfe2wuuzeyprpkmu6mgezdaxfcxsk",
	"trueopen1nfrt28cxh9hgk0uqlde4yyjavu5u372uvcd2qj",
	"trueopen1pjjpez8p08n7xvlqep57a04nep7x3wl5jxpzmp",
	"trueopen1pvxuklc5mm6pyf2rhddh6mwwm6073pmxvr4jps",
	"trueopen1q8v9gjh290xqh09p5yd558qa5l2tl76kswj0ms",
	"trueopen1q9svsvw385fdchxaqdg7najtzygvzx3k5f74xj",
	"trueopen1sspzmuggm5j5afemjd8eexym30wt7vhknxnxdm",
	"trueopen1w6cs40vm98prz2sttw6yeay9dvnpyjg9pxhvj3",
	"trueopen1zcmzy3n3ve7lhenkh2q3gwlcp7w8c8zewp5uu5",
	"trueopen1zf9uhzpsk53yhgjf2hm5cydkddtxf8dwxynlcy",
	"trueopen1zle2jqyafmgrh8f7usj3hty8axy98n40t0fhcv",
	"trueopen1zmnp37tsvm62jkqdgwj5dmnnvpgfh745guq6fj",
	"trueopen1zvu7fv746e8xst25p73vy530l9nuv8v9fv5zaw",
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
// Of an export that is imported again at its own height only the fee rule is
// checked: anyone can send coins to a development address on a running chain, and
// that must not stop the chain from being restored. An export made with --for-zero-height looks like
// a new chain and is checked.
func CheckMainnetGenesis(cdc codec.JSONCodec, chainID string, initialHeight int64, appState json.RawMessage) error {
	if !shieldtypes.RequiresMainnetSafeguards(chainID) {
		return nil
	}
	var modules map[string]json.RawMessage
	if err := json.Unmarshal(appState, &modules); err != nil {
		return fmt.Errorf("decode genesis app_state: %w", err)
	}
	exported, err := isExportedGenesis(initialHeight, modules)
	if err != nil {
		return err
	}
	if exported {
		return checkExportedFeeRule(cdc, chainID, modules)
	}
	lower := bytes.ToLower(appState)
	for _, address := range slices.Concat(developmentAddresses, testnetCustodyAddresses()) {
		raw, err := sdk.GetFromBech32(address, AccountAddressPrefix)
		if err != nil {
			return fmt.Errorf("development address %s: %w", address, err)
		}
		// A validator appears under its operator prefix, a bridge signer in hex.
		for _, form := range []string{address, sdk.MustBech32ifyAddressBytes(AccountAddressPrefix+"valoper", raw), hex.EncodeToString(raw)} {
			if bytes.Contains(lower, []byte(form)) {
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
	return checkMainnetEconomicGenesis(cdc, chainID, modules, hub)
}

// What one block of a new mainnet may hold. In one block the exempt transactions of
// gateways and GPU nodes ask for up to 120 million gas and those of custody members
// for 30 million, so less gas would keep out what they owe the chain. No load test has
// covered blocks above the upper values; without a limit a few heavy transactions hold
// up the blocks.
const (
	mainnetMinBlockGas   = int64(150_000_000)
	mainnetMaxBlockGas   = int64(250_000_000)
	mainnetMinBlockBytes = int64(4_000_000)
	mainnetMaxBlockBytes = int64(8 << 20)
)

// CheckMainnetBlockLimits refuses a new mainnet whose blocks are too small for the
// messages the chain depends on, or have no limit. The limits are not in the
// app_state. A running chain sets them by governance, so an export is not checked.
func CheckMainnetBlockLimits(chainID string, initialHeight int64, appState json.RawMessage, maxBytes, maxGas int64) error {
	if !shieldtypes.RequiresMainnetSafeguards(chainID) || SkipsMainnetGenesisCheck(chainID, initialHeight, appState) {
		return nil
	}
	if maxGas < mainnetMinBlockGas || maxGas > mainnetMaxBlockGas {
		return fmt.Errorf("consensus block max_gas of chain %q must be %d to %d, got %d", chainID, mainnetMinBlockGas, mainnetMaxBlockGas, maxGas)
	}
	if maxBytes < mainnetMinBlockBytes || maxBytes > mainnetMaxBlockBytes {
		return fmt.Errorf("consensus block max_bytes of chain %q must be %d to %d, got %d", chainID, mainnetMinBlockBytes, mainnetMaxBlockBytes, maxBytes)
	}
	return nil
}

// isExportedGenesis reports whether a genesis continues a running chain: it starts
// at a later height and carries no genesis transactions.
func isExportedGenesis(initialHeight int64, modules map[string]json.RawMessage) (bool, error) {
	if initialHeight <= 1 {
		return false, nil
	}
	var genutil struct {
		GenTxs []json.RawMessage `json:"gen_txs"`
	}
	if raw, ok := modules[genutiltypes.ModuleName]; ok {
		if err := json.Unmarshal(raw, &genutil); err != nil {
			return false, fmt.Errorf("decode genutil genesis: %w", err)
		}
	}
	return len(genutil.GenTxs) == 0, nil
}

// SkipsMainnetGenesisCheck reports whether CheckMainnetGenesis takes the genesis of
// a mainnet chain for an export and so checks only its fee rule.
func SkipsMainnetGenesisCheck(chainID string, initialHeight int64, appState json.RawMessage) bool {
	var modules map[string]json.RawMessage
	if !shieldtypes.RequiresMainnetSafeguards(chainID) || json.Unmarshal(appState, &modules) != nil {
		return false
	}
	exported, err := isExportedGenesis(initialHeight, modules)
	return err == nil && exported
}
