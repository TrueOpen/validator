package cmd

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"cosmossdk.io/log"
	sdkmath "cosmossdk.io/math"
	abci "github.com/cometbft/cometbft/abci/types"
	dbm "github.com/cosmos/cosmos-db"
	"github.com/cosmos/cosmos-sdk/baseapp"
	"github.com/cosmos/cosmos-sdk/client/flags"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	simtestutil "github.com/cosmos/cosmos-sdk/testutil/sims"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"

	nodeapp "github.com/TrueOpen/node/app"
	custodytypes "github.com/TrueOpen/node/x/custody/types"
	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	tasktypes "github.com/TrueOpen/node/x/task/types"
)

func newAddress() string { return sdk.AccAddress(secp256k1.GenPrivKey().PubKey().Address()).String() }

func newEconomicsSeed() genesisSeed {
	economics := &genesisSeedEconomics{VotingPeriodSeconds: 7 * 24 * 60 * 60, MinDeposit: 1_000_000}
	for id := uint64(1); id <= 3; id++ {
		custody := genesisSeedCustody{ID: id, Threshold: 3}
		for range 5 {
			custody.MemberAddresses = append(custody.MemberAddresses, newAddress())
		}
		economics.Custodies = append(economics.Custodies, custody)
	}
	return genesisSeed{
		Version: genesisSeedVersion, AccountBalance: 5_000_000, Economics: economics,
		SlashingParams: genesisSeedSlashingParams{SlashFractionDoubleSign: "0.2"},
	}
}

// economicsDocument is a genesis file of chainID with one validator, and its operator.
func economicsDocument(t *testing.T, application *nodeapp.App, chainID string, start time.Time) (document []byte, validator string) {
	validators, err := simtestutil.CreateRandomValidatorSet()
	require.NoError(t, err)
	key := secp256k1.GenPrivKey()
	account := authtypes.NewBaseAccount(key.PubKey().Address().Bytes(), key.PubKey(), 0, 0)
	state, err := simtestutil.GenesisStateWithValSet(application.AppCodec(), application.DefaultGenesis(), validators,
		[]authtypes.GenesisAccount{account}, banktypes.Balance{
			Address: account.GetAddress().String(), Coins: sdk.NewCoins(sdk.NewCoin(sdk.DefaultBondDenom, sdkmath.NewInt(100_000_000_000_000))),
		})
	require.NoError(t, err)
	raw, err := json.Marshal(state)
	require.NoError(t, err)
	document, err = json.Marshal(map[string]any{
		"chain_id": chainID, "initial_height": "1", "genesis_time": start, "app_state": json.RawMessage(raw),
	})
	require.NoError(t, err)
	return document, sdk.AccAddress(validators.Validators[0].Address).String()
}

func newSeedApp(t *testing.T, chainID string) *nodeapp.App {
	database := dbm.NewMemDB()
	t.Cleanup(func() { _ = database.Close() })
	return nodeapp.New(log.NewNopLogger(), database, nil, true, simtestutil.AppOptionsMap{flags.FlagHome: t.TempDir()}, baseapp.SetChainID(chainID))
}

// A seed with the economics section starts a chain with the values of a mainnet, whose
// custody members can sign without holding a coin.
func TestGenesisSeedStartsAChainWithCustody(t *testing.T) {
	const chainID = "trueopen-testnet-2"
	start := time.Date(2027, 1, 1, 0, 10, 0, 0, time.UTC)
	application := newSeedApp(t, chainID)
	document, validator := economicsDocument(t, application, chainID, start)
	seed := newEconomicsSeed()
	seed.VrfKeys = []genesisSeedVrfKey{{
		ParticipantType: "PARTICIPANT_TYPE_VALIDATOR", OperatorAddress: validator, VrfPubkey: strings.Repeat("22", 32),
	}}
	seed.HubParams = json.RawMessage(`{"reward":{"min_claim_amount":{"atomic_units":"77"}}}`)
	seed.TaskParams = json.RawMessage(`{"session":{"session_min_prefund":{"atomic_units":"1050"}}}`)
	seed.Economics.TimelockParams = json.RawMessage(`{"delay_seconds":"3600"}`)
	seed.Economics.IssuanceParams = json.RawMessage(`{"mint_limit":{"atomic_units":"88"}}`)
	seeded, err := applyGenesisSeed(application.AppCodec(), document, seed)
	require.NoError(t, err)

	_, err = applyGenesisSeed(application.AppCodec(), seeded, seed)
	require.ErrorContains(t, err, "has these values already")

	var decoded struct {
		AppState json.RawMessage `json:"app_state"`
	}
	require.NoError(t, json.Unmarshal(seeded, &decoded))
	_, err = application.InitChain(&abci.RequestInitChain{
		ChainId: chainID, Time: start, InitialHeight: 1, ConsensusParams: simtestutil.DefaultConsensusParams, AppStateBytes: decoded.AppState,
	})
	require.NoError(t, err)
	ctx := application.GetContextForFinalizeBlock(nil)
	require.True(t, application.BankKeeper.GetSupply(ctx, shared.NativeDenom).IsZero())
	task, err := application.TaskKeeper.Params.Get(ctx)
	require.NoError(t, err)
	require.Less(t, task.Fee.FeeRuleVersion, tasktypes.TaskFeeRuleVersionV5)
	require.True(t, task.Verification.V1ProtocolEnabled)
	require.Equal(t, custodytypes.CustodyAddress(3).String(), task.Verification.CheatReviewAuthority)
	require.Equal(t, "1050", task.Session.SessionMinPrefund.AtomicUnits)
	hub, err := application.HubKeeper.Params.Get(ctx)
	require.NoError(t, err)
	require.Equal(t, hubtypes.HubParamsSchemaVersionV4, hub.SchemaVersion)
	require.False(t, hub.Phase0.NativeTokenEnabled)
	require.Equal(t, hubtypes.DefaultBusinessDenom, hub.Phase0.BusinessDenom)
	require.Equal(t, "77", hub.Reward.MinClaimAmount.AtomicUnits, "the seed's own values count")
	issuance, err := application.IssuanceKeeper.Params.Get(ctx)
	require.NoError(t, err)
	require.Equal(t, "88", issuance.MintLimit.AtomicUnits)
	require.Equal(t, "0", issuance.DailyMintLimit.AtomicUnits)
	timelock, err := application.TimelockKeeper.Params.Get(ctx)
	require.NoError(t, err)
	require.Equal(t, uint64(3_600), timelock.DelaySeconds)
	require.Equal(t, custodytypes.CustodyAddress(1).String(), timelock.CancellerAddress)
	for id := uint64(1); id <= 3; id++ {
		custody, err := application.CustodyKeeper.Custodies.Get(ctx, id)
		require.NoError(t, err)
		require.Equal(t, uint32(3), custody.Threshold)
		for _, member := range custody.MemberAddresses {
			address := sdk.MustAccAddressFromBech32(member)
			require.NotNil(t, application.AuthKeeper.GetAccount(ctx, address))
			require.True(t, application.BankKeeper.GetAllBalances(ctx, address).IsZero())
		}
	}
}

// The models of a mainnet can be ordered from its first day: governance would need its
// voting period and the wait of the timelock to give them an audit configuration.
func TestGenesisSeedModelsHaveTheirAuditConfiguration(t *testing.T) {
	const chainID = "trueopen-testnet-2"
	start := time.Date(2027, 1, 1, 0, 10, 0, 0, time.UTC)
	application := newSeedApp(t, chainID)
	document, validator := economicsDocument(t, application, chainID, start)
	seed := newEconomicsSeed()
	seed.VrfKeys = []genesisSeedVrfKey{{
		ParticipantType: "PARTICIPANT_TYPE_VALIDATOR", OperatorAddress: validator, VrfPubkey: strings.Repeat("22", 32),
	}}
	seed.AccountBalance = 0
	for _, repo := range []string{"owner/a", "owner/b", "owner/a"} {
		model := newGenesisSeedTestModel(newAddress())
		model.Profile.Source.RepoId, model.Profile.Source.SourceUri = repo, "hf://"+repo+"@"+model.Profile.Source.Revision
		model.Profile.RegistrationFee.Amount = 0
		model.AuditConfig = json.RawMessage(`{"floor_tier_amount":{"atomic_units":"0"},"v1_audit_material_supported":true}`)
		seed.Models = append(seed.Models, model)
	}
	seed.Models[1].AuditConfig = nil

	var read genesisSeedModel
	require.NoError(t, json.Unmarshal([]byte(`{"proposer_address":"p","profile_version":1,"audit_config":{"floor_tier_amount":{}}}`), &read))
	require.JSONEq(t, `{"floor_tier_amount":{}}`, string(read.AuditConfig), "a seed file has it next to the fields of the profile")

	refused := seed
	refused.Models = slices.Clone(seed.Models)
	refused.Models[0].AuditConfig = json.RawMessage(`{"model_id":"AQ=="}`)
	_, err := applyGenesisSeed(application.AppCodec(), document, refused)
	require.ErrorContains(t, err, "models[0].audit_config: leave model_id out")

	twice := seed
	second := seed.Models[0]
	second.Profile.PreviousProfileVersion = second.Profile.ProfileVersion
	second.Profile.ProfileVersion++
	second.AuditConfig = json.RawMessage(`{"floor_tier_amount":{"atomic_units":"1"},"v1_audit_material_supported":true}`)
	twice.Models = append(slices.Clone(seed.Models), second)
	_, err = applyGenesisSeed(application.AppCodec(), document, twice)
	require.ErrorContains(t, err, "models[3].audit_config: an earlier profile version of the model has one")

	seeded, err := applyGenesisSeed(application.AppCodec(), document, seed)
	require.NoError(t, err)
	var decoded struct {
		AppState json.RawMessage `json:"app_state"`
	}
	require.NoError(t, json.Unmarshal(seeded, &decoded))
	_, err = application.InitChain(&abci.RequestInitChain{
		ChainId: chainID, Time: start, InitialHeight: 1, ConsensusParams: simtestutil.DefaultConsensusParams, AppStateBytes: decoded.AppState,
	})
	require.NoError(t, err)
	ctx := application.GetContextForFinalizeBlock(nil)
	require.True(t, application.BankKeeper.GetSupply(ctx, hubtypes.DefaultBusinessDenom).IsZero(), "the first coin comes from the members")
	for i, model := range seed.Models {
		id, err := genesisSeedModelID(chainID, model)
		require.NoError(t, err)
		state, err := application.HubKeeper.GetModel(ctx, id)
		require.NoError(t, err)
		require.EqualValues(t, start.Unix(), state.StatusSinceTime)
		config, found, err := application.HubKeeper.GetModelAuditConfig(ctx, id)
		require.NoError(t, err)
		require.Equal(t, i != 1, found)
		if found {
			require.True(t, config.V1AuditMaterialSupported)
		}
	}
	shield, err := application.ShieldKeeper.Params.Get(ctx)
	require.NoError(t, err)
	require.True(t, shield.ShieldPaused)
}

// The same seed under a mainnet name is checked as that of a mainnet: it needs the rules
// for locked material and for faults of being late and the limits of the mints, and
// passes with them.
func TestGenesisSeedEconomicsAreThoseOfAMainnet(t *testing.T) {
	const chainID = "trueopen-1"
	application := newSeedApp(t, chainID)
	document, validator := economicsDocument(t, application, chainID, time.Date(2027, 1, 1, 0, 10, 0, 0, time.UTC))
	seed := newEconomicsSeed()
	seed.VrfKeys = []genesisSeedVrfKey{{
		ParticipantType: "PARTICIPANT_TYPE_VALIDATOR", OperatorAddress: validator, VrfPubkey: strings.Repeat("22", 32),
	}}
	_, err := applyGenesisSeed(application.AppCodec(), document, seed)
	require.ErrorContains(t, err, "verification.timeout_fault_rule must be 1")
	lock := nodeapp.MainnetTaskParams(tasktypes.DefaultTaskParams()).WithTimeoutFaultsRecorded().Verification
	seed.TaskParams, err = json.Marshal(map[string]any{"verification": map[string]any{
		"late_unsubmitted_rule": lock.LateUnsubmittedRule, "late_unsubmitted_slash_tier1_bps": lock.LateUnsubmittedSlashTier1Bps,
		"material_lock_rule": lock.MaterialLockRule, "material_no_progress_blocks": fmt.Sprint(lock.MaterialNoProgressBlocks),
		"escalation_extensions_max": lock.EscalationExtensionsMax, "material_fault_min_references": lock.MaterialFaultMinReferences,
		"must_audit_orders": lock.MustAuditOrders, "must_audit_orders_max": lock.MustAuditOrdersMax,
		"must_audit_decay_blocks": fmt.Sprint(lock.MustAuditDecayBlocks), "recheck_unpaid_orders": lock.RecheckUnpaidOrders,
		"recheck_max_order_age_blocks": fmt.Sprint(lock.RecheckMaxOrderAgeBlocks), "recheck_hold_max_blocks": fmt.Sprint(lock.RecheckHoldMaxBlocks),
		"recheck_unseated_reference_reports": lock.RecheckUnseatedReferenceReports,
		"timeout_fault_rule":                 lock.TimeoutFaultRule, "material_pause_blocks": fmt.Sprint(lock.MaterialPauseBlocks),
		"material_pause_window_blocks": fmt.Sprint(lock.MaterialPauseWindowBlocks), "material_pause_max_blocks": fmt.Sprint(lock.MaterialPauseMaxBlocks),
	}})
	require.NoError(t, err)
	_, err = applyGenesisSeed(application.AppCodec(), document, seed)
	require.ErrorContains(t, err, "mint_limit must be set")
	seed.Economics.IssuanceParams = json.RawMessage(`{"mint_limit":{"atomic_units":"1"},"daily_mint_limit":{"atomic_units":"2"}}`)
	_, err = applyGenesisSeed(application.AppCodec(), document, seed)
	require.NoError(t, err)

	// The rule on frozen pay comes from the seed as well.
	seed.HubParams = json.RawMessage(`{"no_bond":{"waived_bond":{"atomic_units":"1000000000"}}}`)
	_, err = applyGenesisSeed(application.AppCodec(), document, seed)
	require.ErrorContains(t, err, "no_bond must be left out")
	var group struct {
		Verification map[string]any `json:"verification"`
	}
	require.NoError(t, json.Unmarshal(seed.TaskParams, &group))
	freeze := nodeapp.MainnetFreezeParams(nodeapp.MainnetTaskParams(tasktypes.DefaultTaskParams())).Verification
	for name, value := range map[string]any{
		"withdraw_hold_max_blocks": fmt.Sprint(freeze.WithdrawHoldMaxBlocks), "penalty_lock_max_blocks": fmt.Sprint(freeze.PenaltyLockMaxBlocks),
		"freeze_rule": 1, "freeze_min_seconds": "216000", "freeze_max_seconds": "604800", "freeze_stop_dispatch_lead_seconds": "216000",
		"freeze_inflight_cap": 20, "freeze_block_gap_max_seconds": "60", "freeze_outage_credit_max_seconds": "172800",
		"freeze_sweep_orders_per_block": 256, "cheat_tombstone_at": 1, "settlement_review_seconds": "2592000",
		"settlement_review_warning_seconds": []string{"604800", "1814400"}, "settlement_review_authority": freeze.SettlementReviewAuthority,
	} {
		group.Verification[name] = value
	}
	seed.TaskParams, err = json.Marshal(group)
	require.NoError(t, err)
	_, err = applyGenesisSeed(application.AppCodec(), document, seed)
	require.NoError(t, err)
}

func TestGenesisSeedEconomicsRefusals(t *testing.T) {
	const chainID = "trueopen-testnet-2"
	application := newSeedApp(t, chainID)
	document, _ := economicsDocument(t, application, chainID, time.Date(2027, 1, 1, 0, 10, 0, 0, time.UTC))
	for want, change := range map[string]func(*genesisSeedEconomics){
		"custody 2 is listed twice": func(e *genesisSeedEconomics) { e.Custodies[0].ID = 2 },
		"need members":              func(e *genesisSeedEconomics) { e.Custodies = e.Custodies[:2] },
		"custody 3 has no members":  func(e *genesisSeedEconomics) { e.Custodies[2].ID = 4 },
		"voting_period_seconds":     func(e *genesisSeedEconomics) { e.VotingPeriodSeconds = 0 },
		"min_deposit positive":      func(e *genesisSeedEconomics) { e.MinDeposit = 0 },
		"decode timelock_params":    func(e *genesisSeedEconomics) { e.TimelockParams = json.RawMessage(`{"nothing":1}`) },
		"decode issuance_params":    func(e *genesisSeedEconomics) { e.IssuanceParams = json.RawMessage(`{"nothing":1}`) },
		"validate issuance genesis": func(e *genesisSeedEconomics) {
			e.IssuanceParams = json.RawMessage(`{"mint_limit":{"atomic_units":"01"}}`)
		},
		"validate timelock genesis: params": func(e *genesisSeedEconomics) { e.TimelockParams = json.RawMessage(`{"delay_seconds":"0"}`) },
	} {
		seed := newEconomicsSeed()
		change(seed.Economics)
		_, err := applyGenesisSeed(application.AppCodec(), document, seed)
		require.ErrorContains(t, err, want)
	}
}
