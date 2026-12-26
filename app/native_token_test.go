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
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"cosmossdk.io/log"
	sdkmath "cosmossdk.io/math"
	upgradetypes "cosmossdk.io/x/upgrade/types"
	hlwarptypes "github.com/bcp-innovations/hyperlane-cosmos/x/warp/types"
	abci "github.com/cometbft/cometbft/abci/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	dbm "github.com/cosmos/cosmos-db"
	"github.com/cosmos/cosmos-sdk/baseapp"
	"github.com/cosmos/cosmos-sdk/client/flags"
	simtestutil "github.com/cosmos/cosmos-sdk/testutil/sims"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	minttypes "github.com/cosmos/cosmos-sdk/x/mint/types"
	"github.com/stretchr/testify/require"

	custodytypes "github.com/TrueOpen/node/x/custody/types"
	emissiontypes "github.com/TrueOpen/node/x/emission/types"
	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	stakebooktypes "github.com/TrueOpen/node/x/stakebook/types"
	timelocktypes "github.com/TrueOpen/node/x/timelock/types"
)

var econModuleNames = []string{
	custodytypes.ModuleName, emissiontypes.ModuleName, stakebooktypes.ModuleName, timelocktypes.ModuleName,
}

// fundMintAccount puts coins of any denom on the mint account. The mint account
// itself may only create the bond, so they are created with the unguarded
// keeper on the bridge account and moved.
func fundMintAccount(tb testing.TB, app *App, ctx sdk.Context, coins sdk.Coins) {
	tb.Helper()
	guard, ok := app.BankKeeper.(MintGuardedBankKeeper)
	require.True(tb, ok)
	require.NoError(tb, guard.Keeper.MintCoins(ctx, hlwarptypes.ModuleName, coins))
	require.NoError(tb, app.BankKeeper.SendCoinsFromModuleToModule(ctx, hlwarptypes.ModuleName, minttypes.ModuleName, coins))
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

const nativeGenesisSupply = uint64(3_780_000_000) * emissiontypes.UTO1PerTO1

// nativeTokenGenesis is a chain whose business denom is uto1, with one row or
// more in every economic module.
func nativeTokenGenesis(t *testing.T, app *App) (map[string]json.RawMessage, []byte) {
	t.Helper()
	state, valHash := minimalGenesisMap(t, app)
	cdc := app.AppCodec()

	var hub hubtypes.GenesisState
	cdc.MustUnmarshalJSON(state[hubtypes.ModuleName], &hub)
	hub.Params.Phase0.BusinessDenom = shared.NativeDenom
	hub.Params.Phase0.NativeTokenEnabled = true
	hub.Params.Treasury.ModelProfileRegistrationFee = shared.NewAmount(0)
	hub.Params.Treasury.ProfileVersionUpdateFee = shared.NewAmount(0)
	state[hubtypes.ModuleName] = cdc.MustMarshalJSON(&hub)

	addressOf := func(b byte) string {
		raw := make([]byte, 20)
		raw[0] = b
		return sdk.AccAddress(raw).String()
	}
	amount := shared.NewAmount(7)
	model := make([]byte, 32)
	model[0] = 1

	emission := emissiontypes.DefaultGenesis()
	emission.MintLedger.GenesisMinted = shared.NewAmount(nativeGenesisSupply)
	emission.Bucket = emissiontypes.BucketState{
		Water: amount, SupplySideStandard: amount, BuilderSideStandard: amount, ValidatorFloor: amount, Day: 20_600, GenesisDay: 20_500,
	}
	emission.VestingGrants = []emissiontypes.VestingGrant{{
		Id: 1, Category: emissiontypes.VestingCategory_VESTING_CATEGORY_TEAM, BeneficiaryAddress: addressOf(1),
		Total: amount, StartTime: 1_800_000_000, CliffMonths: 12, LinearMonths: 36, Released: shared.NewAmount(0),
	}}
	emission.Whitelist = []emissiontypes.WhitelistEntry{{
		ModelId: model, ProfileVersion: 1, StandardSpecHash: model, MinPoolStake: amount, MinEntities: 3,
		CapMultiplierBps: 10_000, Status: emissiontypes.WhitelistStatus_WHITELIST_STATUS_ACTIVE, ReferenceUnitPrice: amount, ReferenceQuantity: 1,
	}}
	emission.PendingWhitelist = []emissiontypes.WhitelistEntry{emission.Whitelist[0]}
	emission.PendingWhitelist[0].EffectiveDay = 20_601
	emission.BuilderPayees = []emissiontypes.BuilderPayee{
		{Category: emissiontypes.BuilderCategory_BUILDER_CATEGORY_TEAM, PayeeAddress: addressOf(1)},
		{Category: emissiontypes.BuilderCategory_BUILDER_CATEGORY_INVESTOR, PayeeAddress: addressOf(2)},
		{Category: emissiontypes.BuilderCategory_BUILDER_CATEGORY_FOUNDATION, PayeeAddress: addressOf(3), PendingPayeeAddress: addressOf(4)},
	}
	emission.RewardBalances = []emissiontypes.RewardBalance{{
		Day: 20_590, PayeeAddress: addressOf(3), Role: emissiontypes.RewardRole_REWARD_ROLE_INFERENCE, Amount: amount, ClaimedAmount: amount,
	}}
	emission.RewardSweeps = []emissiontypes.RewardSweepState{{Kind: emissiontypes.RewardSweepKind_REWARD_SWEEP_KIND_MATURITY, Day: 20_590}}
	emission.ValidatorDayRewards = []emissiontypes.ValidatorDayReward{{
		Day: 20_600, ValidatorAddress: addressOf(8), CommissionBps: 500, SelfStake: amount, DelegatedTotal: amount, TotalShares: "7",
	}}
	emission.RewardClaimCursors = []emissiontypes.RewardClaimCursor{{DelegatorAddress: addressOf(9), ValidatorAddress: addressOf(8), NextMintedDay: 20_600, NextCashDay: 20_600}}
	emission.ValidatorCashPool = emissiontypes.ValidatorCashPoolState{Balance: amount}
	emission.ValidatorCashBalances = []emissiontypes.ValidatorCashBalance{{ValidatorAddress: addressOf(8), Amount: amount}}
	emission.SubsidyPayers = []emissiontypes.SubsidyPayer{{PayerAddress: addressOf(2), RegisteredHeight: 1}}
	emission.DayModelFlows = []emissiontypes.DayModelFlow{{
		Day: 20_600, ModelId: model, ProfileVersion: 1, Amount: amount, CountedAmount: amount, LowestPoolStake: amount, ModelCap: amount,
	}}
	emission.DayPayeeWeights = []emissiontypes.DayPayeeWeight{
		{Day: 20_600, ModelId: model, ProfileVersion: 1, PayeeAddress: addressOf(3), Role: emissiontypes.RewardRole_REWARD_ROLE_INFERENCE, Weight: 5},
		{Day: 20_600, ModelId: model, ProfileVersion: 1, PayeeAddress: addressOf(3), Role: emissiontypes.RewardRole_REWARD_ROLE_CHECKER, Weight: 6},
	}
	emission.DayDispatchFlows = []emissiontypes.DayDispatchFlow{{
		Day: 20_600, GatewayAddress: addressOf(4), ModelId: model, ProfileVersion: 1, WorkerAddress: addressOf(3), Amount: amount, ExcludedAmount: shared.NewAmount(0),
	}}
	emission.DayModelSamples = []emissiontypes.DayModelSamples{{Day: 20_600, ModelId: model, ProfileVersion: 1}}
	emission.DayPayerSamples = []emissiontypes.DayPayerSamples{{Day: 20_600, ModelId: model, ProfileVersion: 1, PayerAddress: addressOf(5), Count: 2}}
	zeroUnsetAmounts(reflect.ValueOf(emission))
	state[emissiontypes.ModuleName] = cdc.MustMarshalJSON(emission)

	stakebook := stakebooktypes.DefaultGenesis()
	stakebook.ChannelStakes = []stakebooktypes.ChannelStake{{ChannelAddress: addressOf(6), Real: amount, Bootstrap: shared.NewAmount(0)}}
	stakebook.PayerBindings = []stakebooktypes.PayerBinding{{PayerAddress: addressOf(5), ChannelAddress: addressOf(6), EffectiveDay: 20_600}}
	stakebook.PayerProposals = []stakebooktypes.PayerProposal{{PayerAddress: addressOf(7), ChannelAddress: addressOf(6), ProposedHeight: 1}}
	stakebook.ValidatorStakes = []stakebooktypes.ValidatorStake{{
		ValidatorAddress: addressOf(8), SelfReal: amount, SelfBootstrap: shared.NewAmount(0), DelegatedTotal: amount, TotalShares: "7", CommissionBps: 500,
	}}
	stakebook.Delegations = []stakebooktypes.Delegation{{DelegatorAddress: addressOf(9), ValidatorAddress: addressOf(8), Shares: "7"}}
	stakebook.AutoCompoundSettings = []stakebooktypes.AutoCompoundSetting{{Address: addressOf(8), Role: stakebooktypes.StakeRole_STAKE_ROLE_VALIDATOR, AutoCompoundBps: 100}}
	stakebook.DelegationCheckpoints = []stakebooktypes.DelegationCheckpoint{{DelegatorAddress: addressOf(9), ValidatorAddress: addressOf(8), EffectiveDay: 20_600, Shares: "7"}}
	stakebook.NextUnbondingId = 2
	stakebook.Redelegations = []stakebooktypes.RedelegationEntry{{
		Id: 1, DelegatorAddress: addressOf(9), SourceValidatorAddress: addressOf(7), DestinationValidatorAddress: addressOf(8), Amount: amount, DestinationShares: "7", StartTime: 1, MatureTime: 2,
	}}
	zero := shared.NewAmount(0)
	stakebook.VotingCheckpoints = []stakebooktypes.VotingCheckpoint{
		{Address: addressOf(6), Power: amount, Source: stakebooktypes.VotingPowerSource_VOTING_POWER_SOURCE_CHANNEL},
		{Address: addressOf(8), Power: amount, Source: stakebooktypes.VotingPowerSource_VOTING_POWER_SOURCE_VALIDATOR_SELF},
		{Address: addressOf(8), Power: amount, Source: stakebooktypes.VotingPowerSource_VOTING_POWER_SOURCE_DELEGATED_TO_VALIDATOR, Shares: "7"},
		{Address: addressOf(9), Power: zero, Source: stakebooktypes.VotingPowerSource_VOTING_POWER_SOURCE_DELEGATION, ValidatorAddress: addressOf(8), Shares: "7"},
	}
	stakebook.VotingTotalCheckpoints = []stakebooktypes.VotingTotalCheckpoint{{Power: shared.NewAmount(21)}}
	stakebook.ProposalVotes = []stakebooktypes.ProposalVoteState{{ProposalId: 1, Tier: stakebooktypes.VoteTier_VOTE_TIER_ROUTINE}}
	stakebook.ProposalValidatorVotes = []stakebooktypes.ProposalValidatorVoteState{{ProposalId: 1, ValidatorAddress: addressOf(8), OverriddenPower: amount}}
	zeroUnsetAmounts(reflect.ValueOf(stakebook))
	state[stakebooktypes.ModuleName] = cdc.MustMarshalJSON(stakebook)

	// The voting rows above belong to a proposal that is still open: the block
	// step drops the rows of one x/gov does not have.
	var gov govv1.GenesisState
	cdc.MustUnmarshalJSON(state[govtypes.ModuleName], &gov)
	start, end := time.Unix(1_700_000_000, 0).UTC(), time.Unix(4_000_000_000, 0).UTC()
	gov.StartingProposalId = 2
	gov.Proposals = append(gov.Proposals, &govv1.Proposal{
		Id: 1, Status: govv1.StatusVotingPeriod, SubmitTime: &start, DepositEndTime: &end, VotingStartTime: &start, VotingEndTime: &end,
		FinalTallyResult: &govv1.TallyResult{YesCount: "0", AbstainCount: "0", NoCount: "0", NoWithVetoCount: "0"},
		Title:            "open", Summary: "open", Proposer: addressOf(1),
	})
	state[govtypes.ModuleName] = cdc.MustMarshalJSON(&gov)

	members := []string{addressOf(1), addressOf(2)}
	sort.Strings(members)
	custody := custodytypes.DefaultGenesis()
	custody.Custodies = []custodytypes.Custody{{
		Id: 1, Address: custodytypes.CustodyAddress(1).String(), Name: "treasury", MemberAddresses: members, Threshold: 2, MemberVersion: 1,
		Limits: custodytypes.CustodyLimits{DailyLimit: amount, HotDailyLimit: shared.NewAmount(0), DelaySeconds: 172_800, ProposalLifetimeSeconds: 604_800},
	}}
	custody.Totals = []custodytypes.CustodyTotals{{CustodyId: 1, Received: amount, Paid: shared.NewAmount(0)}}
	state[custodytypes.ModuleName] = cdc.MustMarshalJSON(custody)

	addBankSupply(t, app, state, sdk.NewCoin(shared.NativeDenom, sdkmath.NewIntFromUint64(nativeGenesisSupply-7-21)), addressOf(1))
	addBankSupply(t, app, state, sdk.NewInt64Coin(shared.NativeDenom, 21), authtypes.NewModuleAddress(stakebooktypes.ModuleName).String())
	addBankSupply(t, app, state, sdk.NewInt64Coin(shared.NativeDenom, 7), authtypes.NewModuleAddress(emissiontypes.VestingModuleName).String())
	return state, valHash
}

// zeroUnsetAmounts writes "0" into every amount a fixture leaves out, because
// genesis refuses an empty one.
func zeroUnsetAmounts(value reflect.Value) {
	switch value.Kind() {
	case reflect.Pointer:
		if !value.IsNil() {
			zeroUnsetAmounts(value.Elem())
		}
	case reflect.Slice:
		for i := 0; i < value.Len(); i++ {
			zeroUnsetAmounts(value.Index(i))
		}
	case reflect.Struct:
		if amount, ok := value.Addr().Interface().(*shared.Amount); ok {
			if amount.AtomicUnits == "" {
				*amount = shared.NewAmount(0)
			}
			return
		}
		for i := 0; i < value.NumField(); i++ {
			zeroUnsetAmounts(value.Field(i))
		}
	}
}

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

// TestEconModulesExportAndReimport boots a chain, exports it, starts a second
// one from the export and compares what both export.
func TestEconModulesExportAndReimport(t *testing.T) {
	for name, build := range map[string]func(*testing.T, *App) (map[string]json.RawMessage, []byte){
		"idle without the native token": minimalGenesisMap,
		"with the native token":         nativeTokenGenesis,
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
			for _, module := range econModuleNames {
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
			for _, module := range econModuleNames {
				require.JSONEq(t, string(first[module]), string(second[module]), "%s does not survive an import", module)
			}
		})
	}
}

func TestNativeTokenGenesisIsRefusedWhenItDoesNotAddUp(t *testing.T) {
	coin := sdk.NewInt64Coin(shared.NativeDenom, 1)
	holder := sdk.AccAddress(make([]byte, 20)).String()
	for name, tc := range map[string]struct {
		native bool
		mutate func(*testing.T, *App, map[string]json.RawMessage)
		want   string
	}{
		"supply above the ledger": {true, func(t *testing.T, app *App, state map[string]json.RawMessage) {
			addBankSupply(t, app, state, coin, holder)
		}, "exceeds the minted total"},
		"vesting account over the grants": {true, func(t *testing.T, app *App, state map[string]json.RawMessage) {
			var gs emissiontypes.GenesisState
			app.AppCodec().MustUnmarshalJSON(state[emissiontypes.ModuleName], &gs)
			gs.VestingGrants[0].Total = shared.NewAmount(6)
			state[emissiontypes.ModuleName] = app.AppCodec().MustMarshalJSON(&gs)
		}, "the grants have 6 left to pay"},
		"no builder payees": {true, func(t *testing.T, app *App, state map[string]json.RawMessage) {
			var gs emissiontypes.GenesisState
			app.AppCodec().MustUnmarshalJSON(state[emissiontypes.ModuleName], &gs)
			gs.BuilderPayees = nil
			state[emissiontypes.ModuleName] = app.AppCodec().MustMarshalJSON(&gs)
		}, "builder_payees must hold one row"},
		"uto1 without the native token": {false, func(t *testing.T, app *App, state map[string]json.RawMessage) {
			addBankSupply(t, app, state, coin, holder)
		}, "native token is disabled"},
		"economic state without the native token": {false, func(t *testing.T, app *App, state map[string]json.RawMessage) {
			gs := emissiontypes.DefaultGenesis()
			gs.SubsidyPayers = []emissiontypes.SubsidyPayer{{PayerAddress: holder}}
			state[emissiontypes.ModuleName] = app.AppCodec().MustMarshalJSON(gs)
		}, "native token is disabled"},
	} {
		t.Run(name, func(t *testing.T) {
			app := newTestApp(t)
			build := minimalGenesisMap
			if tc.native {
				build = nativeTokenGenesis
			}
			state, _ := build(t, app)
			tc.mutate(t, app, state)
			require.ErrorContains(t, initChain(app, state), tc.want)
		})
	}
}

// TestOnlyTheIssuerMintsTheNativeToken tries every module account, including
// the three that hold the Minter permission.
func TestOnlyTheIssuerMintsTheNativeToken(t *testing.T) {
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
		require.ErrorContains(t, tryMint(emissiontypes.ModuleName, denom), "may not mint")
	}
	require.ErrorContains(t, tryMint(hlwarptypes.ModuleName, shared.ConsensusBondDenom), "may not mint")
	mixed := sdk.NewCoins(sdk.NewInt64Coin(shared.ConsensusBondDenom, 1), sdk.NewInt64Coin(shared.NativeDenom, 1))
	require.ErrorContains(t, app.BankKeeper.MintCoins(ctx, minttypes.ModuleName, mixed), "may not mint uto1")
	require.True(t, app.BankKeeper.GetSupply(ctx, shared.NativeDenom).IsZero())

	derived := app.BankKeeper.WithMintCoinsRestriction(func(context.Context, sdk.Coins) error { return nil })
	require.Error(t, derived.MintCoins(ctx, emissiontypes.ModuleName, coin(shared.NativeDenom)),
		"a keeper derived from the guard must not mint")
}

// TestMintCoinsHasNoUnlistedCaller keeps the set of code that creates coins
// closed: a new call site has to be added here on purpose.
func TestMintCoinsHasNoUnlistedCaller(t *testing.T) {
	allowed := map[string]bool{
		"app/native_token_bank.go": true, // the guard and the uto1 issuer
		"app/bridge/bank_guard.go": true, // the bridge
		"app/governance_wiring.go": true, // the bond of a new validator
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

// TestEconModulesUpgradeAddsTheStores runs the upgrade on a database that has
// never had the four stores.
func TestEconModulesUpgradeAddsTheStores(t *testing.T) {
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
	for _, module := range econModuleNames {
		ctx.KVStore(seed.GetKey(upgradetypes.StoreKey)).Delete(append([]byte{upgradetypes.VersionMapByte}, []byte(module)...))
	}
	_, err = seed.Commit()
	require.NoError(t, err)
	require.NoError(t, db.Close())
	for _, module := range econModuleNames {
		stripStoreFromPebbleCommits(t, dataDir, 1, module)
	}

	t.Setenv(ScheduleUpgradeEnv, EconModulesUpgradeName+"@2")
	db, err = dbm.NewPebbleDB("application", dataDir, nil)
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	app := New(log.NewNopLogger(), db, nil, true, opts, baseapp.SetChainID(chainID))
	commitFirstBlocks(t, app, valHash, 2)

	after := upgradeCtxForChain(app, chainID)
	done, err := app.UpgradeKeeper.GetDoneHeight(after, EconModulesUpgradeName)
	require.NoError(t, err)
	require.Equal(t, int64(2), done)
	versions, err := app.UpgradeKeeper.GetModuleVersionMap(after)
	require.NoError(t, err)
	for _, module := range econModuleNames {
		require.Equal(t, uint64(1), versions[module], module)
	}
	require.NoError(t, app.ensureNativeTokenState(after))
	params, err := app.StakebookKeeper.Params.Get(after)
	require.NoError(t, err)
	require.Equal(t, stakebooktypes.DefaultParams(), params)
	require.NotNil(t, app.AuthKeeper.GetModuleAddress(emissiontypes.ModuleName))
}

// TestVestingPaysFromTheBank runs the whole release of a grant on the bank of
// the application, with one change of beneficiary.
func TestVestingPaysFromTheBank(t *testing.T) {
	app := newTestApp(t)
	state, valHash := nativeTokenGenesis(t, app)
	require.NoError(t, initChain(app, state))
	commitFirstBlocks(t, app, valHash, 1)
	at := func(unix int64) sdk.Context {
		return app.NewContextLegacy(true, cmtproto.Header{Height: 2, ChainID: SimAppChainID, Time: time.Unix(unix, 0).UTC()})
	}
	holder := func(b byte) sdk.AccAddress { raw := make([]byte, 20); raw[0] = b; return raw }
	vesting := app.AuthKeeper.GetModuleAddress(emissiontypes.VestingModuleName)
	const late = int64(1_800_000_000) + 60*31*86_400

	ctx := at(1_800_000_000)
	amount, err := app.EmissionKeeper.ClaimVestedFor(ctx, holder(1), 1)
	require.NoError(t, err)
	require.Zero(t, amount)
	require.NoError(t, app.EmissionKeeper.ProposeBeneficiaryFor(ctx, holder(1), 1, holder(200)))
	require.NoError(t, app.EmissionKeeper.AcceptBeneficiaryFor(ctx, holder(200), 1))
	ctx = ctx.WithBlockTime(at(late).BlockTime())
	_, err = app.EmissionKeeper.ClaimVestedFor(ctx, holder(1), 1)
	require.ErrorIs(t, err, emissiontypes.ErrNotBeneficiary)
	amount, err = app.EmissionKeeper.ClaimVestedFor(ctx, holder(200), 1)
	require.NoError(t, err)
	require.Equal(t, uint64(7), amount)
	require.Equal(t, int64(7), app.BankKeeper.GetBalance(ctx, holder(200), shared.NativeDenom).Amount.Int64())
	require.True(t, app.BankKeeper.GetBalance(ctx, vesting, shared.NativeDenom).IsZero())
}
