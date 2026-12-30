package app

import (
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"cosmossdk.io/log"
	upgradetypes "cosmossdk.io/x/upgrade/types"
	hlwarptypes "github.com/bcp-innovations/hyperlane-cosmos/x/warp/types"
	abci "github.com/cometbft/cometbft/abci/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	dbm "github.com/cosmos/cosmos-db"
	"github.com/cosmos/cosmos-sdk/baseapp"
	"github.com/cosmos/cosmos-sdk/client/flags"
	simtestutil "github.com/cosmos/cosmos-sdk/testutil/sims"
	sdk "github.com/cosmos/cosmos-sdk/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	minttypes "github.com/cosmos/cosmos-sdk/x/mint/types"
	"github.com/stretchr/testify/require"

	custodytypes "github.com/TrueOpen/node/x/custody/types"
	hubtypes "github.com/TrueOpen/node/x/hub/types"
	issuancetypes "github.com/TrueOpen/node/x/issuance/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	tasktypes "github.com/TrueOpen/node/x/task/types"
	timelocktypes "github.com/TrueOpen/node/x/timelock/types"
)

var usdcModuleNames = []string{custodytypes.ModuleName, issuancetypes.ModuleName, timelocktypes.ModuleName}

// fundMintAccount puts coins of any denom on the mint account. The mint account
// itself may only create the bond, so they are created with the unguarded
// keeper on the bridge account and moved.
func fundMintAccount(tb testing.TB, app *App, ctx sdk.Context, coins sdk.Coins) {
	tb.Helper()
	guard, ok := app.BankKeeper.(MintGuardedBankKeeper)
	require.True(tb, ok)
	require.NoError(tb, guard.Keeper.MintCoins(ctx, hlwarptypes.ModuleName, coins))
	require.NoError(tb, app.BankKeeper.SendCoinsFromModuleToModule(ctx, hlwarptypes.ModuleName, minttypes.ModuleName, coins))

	// No record says where these coins come from, so count them as there from the start.
	totals, err := app.IssuanceKeeper.Totals.Get(ctx)
	require.NoError(tb, err)
	opening, err := shared.ParseAmount(totals.OpeningSupply)
	require.NoError(tb, err)
	totals.OpeningSupply = shared.NewAmount(opening + coins.AmountOf(hubtypes.DefaultBusinessDenom).Uint64())
	require.NoError(tb, app.IssuanceKeeper.Totals.Set(ctx, totals))
}

func newTestApp(t *testing.T) *App {
	t.Helper()
	db := dbm.NewMemDB()
	t.Cleanup(func() { _ = db.Close() })
	return New(log.NewNopLogger(), db, nil, true, smokeAppOptions(), baseapp.SetChainID(SimAppChainID))
}

// initChain also turns the panic of a module InitGenesis into an error.
func initChain(app *App, state map[string]json.RawMessage) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("panic: %v", recovered)
		}
	}()
	bz, err := json.Marshal(state)
	if err != nil {
		return err
	}
	_, err = app.InitChain(&abci.RequestInitChain{
		ChainId: SimAppChainID, Validators: []abci.ValidatorUpdate{},
		ConsensusParams: simtestutil.DefaultConsensusParams, AppStateBytes: bz,
	})
	return err
}

func minimalGenesisMap(t *testing.T, app *App) (map[string]json.RawMessage, []byte) {
	t.Helper()
	raw, valHash := buildMinimalGenesis(t, app)
	state := map[string]json.RawMessage{}
	require.NoError(t, json.Unmarshal(raw, &state))
	return state, valHash
}

// custodyGenesis is a chain at Hub parameter schema version 4 with one custody account
// that holds 7 uusdc. testAccount(1) and testAccount(2) are its members.
func custodyGenesis(t *testing.T, app *App) (map[string]json.RawMessage, []byte) {
	t.Helper()
	state, valHash := minimalGenesisMap(t, app)
	cdc := app.AppCodec()
	var hub hubtypes.GenesisState
	cdc.MustUnmarshalJSON(state[hubtypes.ModuleName], &hub)
	economics := proposedEconomics()
	hub.Params.SchemaVersion, hub.Params.Economics = hubtypes.HubParamsSchemaVersionV4, &economics
	state[hubtypes.ModuleName] = cdc.MustMarshalJSON(&hub)

	members := []string{testAccount(1).String(), testAccount(2).String()}
	sort.Strings(members)
	custody := custodytypes.DefaultGenesis()
	custody.Custodies = []custodytypes.Custody{{
		Id: 1, Address: custodytypes.CustodyAddress(1).String(), Name: "treasury", MemberAddresses: members, Threshold: 2, MemberVersion: 1,
		Limits: custodytypes.CustodyLimits{
			DailyLimit: shared.NewAmount(7), HotDailyLimit: shared.NewAmount(0), DelaySeconds: 172_800, ProposalLifetimeSeconds: 604_800,
		},
	}}
	custody.Totals = []custodytypes.CustodyTotals{{CustodyId: 1, Received: shared.NewAmount(7), Paid: shared.NewAmount(0)}}
	state[custodytypes.ModuleName] = cdc.MustMarshalJSON(custody)

	addBankSupply(t, app, state, sdk.NewInt64Coin(hubtypes.DefaultBusinessDenom, 1_000_000_000), testAccount(1).String())
	addBankSupply(t, app, state, sdk.NewInt64Coin(hubtypes.DefaultBusinessDenom, 7), custodytypes.CustodyAddress(1).String())
	issuance := issuancetypes.DefaultGenesis()
	issuance.Totals.OpeningSupply = shared.NewAmount(1_000_000_007)
	state[issuancetypes.ModuleName] = cdc.MustMarshalJSON(issuance)
	return state, valHash
}

// custodyChain is a running chain with the state of custodyGenesis.
func custodyChain(t *testing.T) (*App, sdk.Context) {
	t.Helper()
	app := newTestApp(t)
	state, valHash := custodyGenesis(t, app)
	require.NoError(t, initChain(app, state))
	commitFirstBlocks(t, app, valHash, 1)
	return app, app.NewUncachedContext(false, cmtproto.Header{ChainID: SimAppChainID, Height: 2, Time: time.Unix(1_800_000_000, 0).UTC()})
}

func testAccount(b byte) sdk.AccAddress { return append(sdk.AccAddress{b}, make([]byte, 19)...) }

func addBankSupply(t *testing.T, app *App, state map[string]json.RawMessage, coin sdk.Coin, holder string) {
	t.Helper()
	var bank banktypes.GenesisState
	app.AppCodec().MustUnmarshalJSON(state[banktypes.ModuleName], &bank)
	bank.Balances = append(bank.Balances, banktypes.Balance{Address: holder, Coins: sdk.NewCoins(coin)})
	bank.Supply = bank.Supply.Add(coin)
	state[banktypes.ModuleName] = app.AppCodec().MustMarshalJSON(&bank)
}

func commitFirstBlocks(t *testing.T, app *App, valHash []byte, blocks int) {
	t.Helper()
	for i := 0; i < blocks; i++ {
		height := app.LastBlockHeight() + 1
		_, err := app.FinalizeBlock(&abci.RequestFinalizeBlock{Height: height, Hash: testFinalizeBlockHash(height), NextValidatorsHash: valHash})
		require.NoError(t, err)
		_, err = app.Commit()
		require.NoError(t, err)
	}
}

// TestCustodyExportAndReimport boots a chain, exports it, starts a second
// one from the export and compares what both export.
func TestCustodyExportAndReimport(t *testing.T) {
	for name, build := range map[string]func(*testing.T, *App) (map[string]json.RawMessage, []byte){
		"no custody account":  minimalGenesisMap,
		"one custody account": custodyGenesis,
	} {
		t.Run(name, func(t *testing.T) {
			source := newTestApp(t)
			state, valHash := build(t, source)
			require.NoError(t, initChain(source, state))
			commitFirstBlocks(t, source, valHash, 3)
			exported, err := source.ExportAppStateAndValidators(false, nil, nil)
			require.NoError(t, err)
			first := map[string]json.RawMessage{}
			require.NoError(t, json.Unmarshal(exported.AppState, &first))
			for _, module := range usdcModuleNames {
				require.JSONEq(t, string(state[module]), string(first[module]), "%s changed between genesis and export", module)
			}

			target := newTestApp(t)
			_, err = target.InitChain(&abci.RequestInitChain{
				ChainId: SimAppChainID, Validators: []abci.ValidatorUpdate{}, InitialHeight: exported.Height,
				ConsensusParams: simtestutil.DefaultConsensusParams, AppStateBytes: exported.AppState,
			})
			require.NoError(t, err)
			_, err = target.FinalizeBlock(&abci.RequestFinalizeBlock{Height: exported.Height, Hash: testFinalizeBlockHash(exported.Height), NextValidatorsHash: valHash})
			require.NoError(t, err)
			_, err = target.Commit()
			require.NoError(t, err)
			again, err := target.ExportAppStateAndValidators(false, nil, nil)
			require.NoError(t, err)
			second := map[string]json.RawMessage{}
			require.NoError(t, json.Unmarshal(again.AppState, &second))
			for _, module := range usdcModuleNames {
				require.JSONEq(t, string(first[module]), string(second[module]), "%s does not survive an import", module)
			}
		})
	}
}

// The first block of such a chain would run without the modules its state asks for.
func TestAGenesisWithTheNativeTokenIsRefused(t *testing.T) {
	for name, tc := range map[string]struct {
		mutate func(*testing.T, *App, map[string]json.RawMessage)
		want   string
	}{
		"the switch": {func(t *testing.T, app *App, state map[string]json.RawMessage) {
			var gs hubtypes.GenesisState
			app.AppCodec().MustUnmarshalJSON(state[hubtypes.ModuleName], &gs)
			gs.Params.Phase0.NativeTokenEnabled, gs.Params.Phase0.BusinessDenom = true, shared.NativeDenom
			gs.Params.Treasury.ModelProfileRegistrationFee = shared.NewAmount(0)
			gs.Params.Treasury.ProfileVersionUpdateFee = shared.NewAmount(0)
			state[hubtypes.ModuleName] = app.AppCodec().MustMarshalJSON(&gs)
			// No coin of that denom exists; the issuance records must say so too, or they
			// are what refuses the genesis.
			state[issuancetypes.ModuleName] = app.AppCodec().MustMarshalJSON(issuancetypes.DefaultGenesis())
		}, "which have no native token"},
		"its coins": {func(t *testing.T, app *App, state map[string]json.RawMessage) {
			addBankSupply(t, app, state, sdk.NewInt64Coin(shared.NativeDenom, 1), testAccount(1).String())
		}, "there are 1uto1"},
		"its fee rule": {func(t *testing.T, app *App, state map[string]json.RawMessage) {
			setV1Tasks(t, app, state)
			var gs tasktypes.GenesisState
			app.AppCodec().MustUnmarshalJSON(state[tasktypes.ModuleName], &gs)
			gs.Params = gs.Params.WithFeeRuleV5()
			state[tasktypes.ModuleName] = app.AppCodec().MustMarshalJSON(&gs)
		}, "economic hook Quota is not bound"},
	} {
		t.Run(name, func(t *testing.T) {
			app := newTestApp(t)
			state, _ := custodyGenesis(t, app)
			tc.mutate(t, app, state)
			require.ErrorContains(t, initChain(app, state), tc.want)
		})
	}
}

// TestNobodyMintsTheNativeToken tries every module account, including those that hold
// the Minter permission.
func TestNobodyMintsTheNativeToken(t *testing.T) {
	app := bootAppMinimal(t)
	ctx := app.NewContextLegacy(true, cmtproto.Header{Height: 2, ChainID: SimAppChainID})
	coin := func(denom string) sdk.Coins { return sdk.NewCoins(sdk.NewInt64Coin(denom, 5)) }
	tryMint := func(module, denom string) (err error) {
		defer func() {
			if recovered := recover(); recovered != nil {
				err = fmt.Errorf("panic: %v", recovered)
			}
		}()
		return app.BankKeeper.MintCoins(ctx, module, coin(denom))
	}

	for module := range GetMaccPerms() {
		require.ErrorContains(t, tryMint(module, shared.NativeDenom), "may not mint", "module %s", module)
	}
	require.NoError(t, tryMint(minttypes.ModuleName, shared.ConsensusBondDenom))
	for _, denom := range []string{hubtypes.DefaultBusinessDenom, "other"} {
		require.ErrorContains(t, tryMint(minttypes.ModuleName, denom), "may not mint")
	}
	require.ErrorContains(t, tryMint(hlwarptypes.ModuleName, shared.ConsensusBondDenom), "may not mint")
	require.NoError(t, tryMint(issuancetypes.ModuleName, hubtypes.DefaultBusinessDenom))
	for _, denom := range []string{shared.ConsensusBondDenom, "other"} {
		require.ErrorContains(t, tryMint(issuancetypes.ModuleName, denom), "may not mint")
	}
	mixed := sdk.NewCoins(sdk.NewInt64Coin(shared.ConsensusBondDenom, 1), sdk.NewInt64Coin(shared.NativeDenom, 1))
	require.ErrorContains(t, app.BankKeeper.MintCoins(ctx, minttypes.ModuleName, mixed), "may not mint uto1")
	require.True(t, app.BankKeeper.GetSupply(ctx, shared.NativeDenom).IsZero())

	derived := app.BankKeeper.WithMintCoinsRestriction(func(context.Context, sdk.Coins) error { return nil })
	require.Error(t, derived.MintCoins(ctx, minttypes.ModuleName, coin(shared.ConsensusBondDenom)),
		"a keeper derived from the guard must not mint")
}

// TestMintCoinsHasNoUnlistedCaller keeps the set of code that creates coins
// closed: a new call site has to be added here on purpose.
func TestMintCoinsHasNoUnlistedCaller(t *testing.T) {
	allowed := map[string]bool{
		"app/mint_guard.go":        true, // the guard
		"app/bridge/bank_guard.go": true, // the bridge
		"app/governance_wiring.go": true, // the bond of a new validator
		"x/issuance/keeper/issue.go": true, // the issuer
		"cmd/noded/cmd/testnet.go": true, // the bond of an in-place testnet
	}
	require.NoError(t, filepath.WalkDir("..", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		name := strings.TrimPrefix(filepath.ToSlash(path), "../")
		ast.Inspect(file, func(node ast.Node) bool {
			if selector, ok := node.(*ast.SelectorExpr); ok && selector.Sel.Name == "MintCoins" {
				require.True(t, allowed[name], "%s mints coins", name)
			}
			return true
		})
		return nil
	}))
}

// TestUsdcModulesUpgradeAddsTheStores runs the upgrade on a database that has
// never had the three stores.
func TestUsdcModulesUpgradeAddsTheStores(t *testing.T) {
	const chainID = "trueopen-localnet-1"
	home := t.TempDir()
	dataDir := filepath.Join(home, "data")
	opts := smokeAppOptions()
	opts[flags.FlagHome] = home
	db, err := dbm.NewPebbleDB("application", dataDir, nil)
	require.NoError(t, err)
	seed := New(log.NewNopLogger(), db, nil, true, opts, baseapp.SetChainID(chainID))
	raw, valHash := buildMinimalGenesis(t, seed)
	_, err = seed.InitChain(&abci.RequestInitChain{
		ChainId: chainID, Validators: []abci.ValidatorUpdate{}, ConsensusParams: simtestutil.DefaultConsensusParams, AppStateBytes: raw,
	})
	require.NoError(t, err)
	_, err = seed.FinalizeBlock(&abci.RequestFinalizeBlock{Height: 1, Hash: testFinalizeBlockHash(1), NextValidatorsHash: valHash})
	require.NoError(t, err)
	ctx := seed.NewUncachedContext(false, cmtproto.Header{Height: 1, ChainID: chainID})
	before, err := seed.HubKeeper.Params.Get(ctx)
	require.NoError(t, err)
	require.Less(t, before.SchemaVersion, hubtypes.HubParamsSchemaVersionV4)
	for _, module := range usdcModuleNames {
		ctx.KVStore(seed.GetKey(upgradetypes.StoreKey)).Delete(append([]byte{upgradetypes.VersionMapByte}, []byte(module)...))
	}
	_, err = seed.Commit()
	require.NoError(t, err)
	require.NoError(t, db.Close())
	for _, module := range usdcModuleNames {
		stripStoreFromPebbleCommits(t, dataDir, 1, module)
	}

	t.Setenv(ScheduleUpgradeEnv, UsdcModulesUpgradeName+"@2")
	db, err = dbm.NewPebbleDB("application", dataDir, nil)
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	app := New(log.NewNopLogger(), db, nil, true, opts, baseapp.SetChainID(chainID))
	commitFirstBlocks(t, app, valHash, 2)

	after := upgradeCtxForChain(app, chainID)
	done, err := app.UpgradeKeeper.GetDoneHeight(after, UsdcModulesUpgradeName)
	require.NoError(t, err)
	require.Equal(t, int64(2), done)
	versions, err := app.UpgradeKeeper.GetModuleVersionMap(after)
	require.NoError(t, err)
	for _, module := range usdcModuleNames {
		require.Equal(t, uint64(1), versions[module], module)
	}
	require.NoError(t, app.ensureNoNativeToken(after))
	params, err := app.HubKeeper.Params.Get(after)
	require.NoError(t, err)
	require.Equal(t, hubtypes.HubParamsSchemaVersionV4, params.SchemaVersion)
	require.False(t, params.Phase0.NativeTokenEnabled)
	require.Equal(t, before.Treasury.ModelProfileRegistrationFee, params.Treasury.ModelProfileRegistrationFee)
}
