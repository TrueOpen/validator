package cmd

import (
	"encoding/json"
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
	custodykeeper "github.com/TrueOpen/node/x/custody/keeper"
	custodytypes "github.com/TrueOpen/node/x/custody/types"
	emissiontypes "github.com/TrueOpen/node/x/emission/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	stakebooktypes "github.com/TrueOpen/node/x/stakebook/types"
	tasktypes "github.com/TrueOpen/node/x/task/types"
)

func newAddress() string { return sdk.AccAddress(secp256k1.GenPrivKey().PubKey().Address()).String() }

func newEconomicsSeed() genesisSeed {
	economics := &genesisSeedEconomics{
		LiquidityTO1: 250_000_000, ExchangeTO1: 210_000_000, BootstrapPoolTO1: 300_000_000,
		MaxOrderAmount: 50_000_000_000, VotingPeriodSeconds: 7 * 24 * 60 * 60, MinDeposit: 1_000_000,
		Whitelist: []genesisSeedWhitelistEntry{{
			Provider: "HUGGINGFACE", RepoID: "test/model", ProposerAddress: newAddress(), ProfileVersion: 1,
			StandardSpecHash: "0x1111111111111111111111111111111111111111111111111111111111111111",
			MinPoolStakeTO1:  1_000_000, MinEntities: 3, CapMultiplierBps: 10_000,
			ReferenceUnitPrice: 1_000_000, ReferenceQuantity: 10_000_000,
		}},
	}
	for id := uint64(1); id <= 5; id++ {
		custody := genesisSeedCustody{ID: id, Threshold: 3}
		size := 5
		if id > 3 {
			size, custody.Threshold = 3, 2
		}
		for range size {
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

// A seed with the economics section starts a chain whose supply is the genesis issue,
// whatever the seed gives to others.
func TestGenesisSeedStartsAChainWithTheNativeToken(t *testing.T) {
	const chainID = "trueopen-testnet-2"
	start := time.Date(2027, 1, 1, 0, 10, 0, 0, time.UTC)
	application := newSeedApp(t, chainID)
	document, validator := economicsDocument(t, application, chainID, start)
	seed := newEconomicsSeed()
	const given = uint64(7_000_000_000_000)
	seed.FaucetAccounts = []genesisSeedFaucetAccount{{Address: newAddress(), Balance: given}}
	seed.HubParams = json.RawMessage(`{"reward":{"order_value_bucket_boundaries":[{"atomic_units":"1050000000"}]}}`)
	seed.VrfKeys = []genesisSeedVrfKey{{
		ParticipantType: "PARTICIPANT_TYPE_VALIDATOR", OperatorAddress: validator, VrfPubkey: strings.Repeat("22", 32),
	}}
	seed.TaskParams = json.RawMessage(`{"session":{"session_min_prefund":{"atomic_units":"1050000000"}}}`)
	seed.Economics.TimelockParams = json.RawMessage(`{"delay_seconds":"3600"}`)
	seeded, err := applyGenesisSeed(application.AppCodec(), document, seed)
	require.NoError(t, err)

	_, err = applyGenesisSeed(application.AppCodec(), seeded, seed)
	require.ErrorContains(t, err, "has the native token already")

	var decoded struct {
		AppState json.RawMessage `json:"app_state"`
	}
	require.NoError(t, json.Unmarshal(seeded, &decoded))
	_, err = application.InitChain(&abci.RequestInitChain{
		ChainId: chainID, Time: start, InitialHeight: 1, ConsensusParams: simtestutil.DefaultConsensusParams, AppStateBytes: decoded.AppState,
	})
	require.NoError(t, err)
	ctx := application.GetContextForFinalizeBlock(nil)
	require.Equal(t, "3780000000000000", application.BankKeeper.GetSupply(ctx, shared.NativeDenom).Amount.String())
	held := func(address sdk.AccAddress) uint64 {
		return application.BankKeeper.GetBalance(ctx, address, shared.NativeDenom).Amount.Uint64()
	}
	require.Equal(t, uint64(250_000_000_000_000), held(custodytypes.CustodyAddress(1)))
	require.Equal(t, uint64(500_000_000_000_000)-given, held(custodytypes.CustodyAddress(3)), "the foundation pays for the faucet")
	require.Equal(t, uint64(300_000_000_000_000), held(authtypes.NewModuleAddress(stakebooktypes.BootstrapPoolModuleName)))
	task, err := application.TaskKeeper.Params.Get(ctx)
	require.NoError(t, err)
	require.Equal(t, tasktypes.TaskFeeRuleVersionV5, task.Fee.FeeRuleVersion)
	require.True(t, task.Verification.V1ProtocolEnabled)
	require.Equal(t, "1050000000", task.Session.SessionMinPrefund.AtomicUnits)
	require.Zero(t, task.Verification.MaterialLockRule)
	hub, err := application.HubKeeper.Params.Get(ctx)
	require.NoError(t, err)
	require.Equal(t, "1050000000", hub.Reward.OrderValueBucketBoundaries[0].AtomicUnits, "the seed's own values are in uto1")
	day, err := application.EmissionKeeper.GenesisDay(ctx)
	require.NoError(t, err)
	require.Equal(t, uint64(start.Unix()/86_400), day)
	requireCustodyHandsOver(t, application, ctx)
}

// requireCustodyHandsOver moves the grant of the investors and the payments of the
// foundation to custody 5, by the members of the accounts.
func requireCustodyHandsOver(t *testing.T, application *nodeapp.App, ctx sdk.Context) {
	server := custodykeeper.NewMsgServerImpl(application.CustodyKeeper)
	act := func(id uint64, send func(member string) (uint64, error)) {
		custody, err := application.CustodyKeeper.Custodies.Get(ctx, id)
		require.NoError(t, err)
		proposed, err := send(custody.MemberAddresses[0])
		require.NoError(t, err)
		proposal, err := application.CustodyKeeper.Proposals.Get(ctx, proposed)
		require.NoError(t, err)
		for _, member := range custody.MemberAddresses[1:custody.Threshold] {
			_, err = server.CustodyApprove(ctx, &custodytypes.MsgCustodyApprove{MemberAddress: member, ProposalId: proposed, CustodyId: id, ActionHash: proposal.ActionHash})
			require.NoError(t, err)
		}
	}
	const (
		propose = custodytypes.CustodyBeneficiaryStep_CUSTODY_BENEFICIARY_STEP_PROPOSE
		accept  = custodytypes.CustodyBeneficiaryStep_CUSTODY_BENEFICIARY_STEP_ACCEPT
		grant   = uint64(2)
	)
	beneficiary := func(id uint64, step custodytypes.CustodyBeneficiaryStep, next string) {
		act(id, func(member string) (uint64, error) {
			response, err := server.CustodyBeneficiary(ctx, &custodytypes.MsgCustodyBeneficiary{MemberAddress: member, CustodyId: id, GrantId: grant, Step: step, NewBeneficiaryAddress: next})
			if err != nil {
				return 0, err
			}
			return response.ProposalId, nil
		})
	}
	payee := func(id uint64, step custodytypes.CustodyBeneficiaryStep, next string) {
		act(id, func(member string) (uint64, error) {
			response, err := server.CustodyBuilderPayee(ctx, &custodytypes.MsgCustodyBuilderPayee{
				MemberAddress: member, CustodyId: id, Category: custodytypes.CustodyBuilderCategory_CUSTODY_BUILDER_CATEGORY_FOUNDATION, Step: step, NewPayeeAddress: next,
			})
			if err != nil {
				return 0, err
			}
			return response.ProposalId, nil
		})
	}
	next := custodytypes.CustodyAddress(5).String()
	beneficiary(4, propose, next)
	payee(3, propose, next)
	ctx = ctx.WithBlockTime(ctx.BlockTime().Add(time.Duration(custodytypes.MinDelaySeconds) * time.Second))
	require.NoError(t, application.CustodyKeeper.EndBlocker(ctx))
	ctx = ctx.WithBlockTime(ctx.BlockTime().Add(time.Duration(emissiontypes.PresetBeneficiaryChangeDelay) * time.Second))
	beneficiary(5, accept, "")
	payee(5, accept, "")

	moved, err := application.EmissionKeeper.VestingGrants.Get(ctx, grant)
	require.NoError(t, err)
	require.Equal(t, next, moved.BeneficiaryAddress)
	paid, err := application.EmissionKeeper.BuilderPayees.Get(ctx, uint32(emissiontypes.BuilderCategory_BUILDER_CATEGORY_FOUNDATION))
	require.NoError(t, err)
	require.Equal(t, next, paid.PayeeAddress)
}

// The same seed under a mainnet name is checked as that of a mainnet, which cannot start
// yet with fee rule 5, nor with either rule for locked material.
func TestGenesisSeedEconomicsAreThoseOfAMainnet(t *testing.T) {
	const chainID = "trueopen-1"
	application := newSeedApp(t, chainID)
	document, _ := economicsDocument(t, application, chainID, time.Date(2027, 1, 1, 0, 10, 0, 0, time.UTC))
	for override, want := range map[string]string{
		`{}`: "fee rule 5 is not ready",
		`{"fee":{"fee_rule_version":"3","gateway_fee_bps":0,"validator_fee_bps":0,"renewal_window_seconds":"0","immediate_exposure_bps":0,"renewal_max_amount":{"atomic_units":""}}}`: "verification.material_lock_rule must be 1",
	} {
		seed := newEconomicsSeed()
		seed.TaskParams = json.RawMessage(override)
		_, err := applyGenesisSeed(application.AppCodec(), document, seed)
		require.ErrorContains(t, err, want)
	}
}

func TestGenesisSeedEconomicsRefusals(t *testing.T) {
	const chainID = "trueopen-testnet-2"
	application := newSeedApp(t, chainID)
	document, _ := economicsDocument(t, application, chainID, time.Date(2027, 1, 1, 0, 10, 0, 0, time.UTC))
	for want, change := range map[string]func(*genesisSeedEconomics){
		"foundation's part":                 func(e *genesisSeedEconomics) { e.LiquidityTO1 = 1_260_000_001 },
		"more than there can be":            func(e *genesisSeedEconomics) { e.ExchangeTO1 = 1 << 63 },
		"custody 2 is listed twice":         func(e *genesisSeedEconomics) { e.Custodies[0].ID = 2 },
		"need members":                      func(e *genesisSeedEconomics) { e.Custodies = e.Custodies[:4] },
		"custody 5 has no members":          func(e *genesisSeedEconomics) { e.Custodies[4].ID = 6 },
		"voting_period_seconds":             func(e *genesisSeedEconomics) { e.VotingPeriodSeconds = 0 },
		"min_deposit positive":              func(e *genesisSeedEconomics) { e.MinDeposit = 0 },
		"whitelist[0]":                      func(e *genesisSeedEconomics) { e.Whitelist[0].MinEntities = 0 },
		"an order of the reference price":   func(e *genesisSeedEconomics) { e.Whitelist[0].ReferenceUnitPrice = 1 },
		"decode timelock_params":            func(e *genesisSeedEconomics) { e.TimelockParams = json.RawMessage(`{"nothing":1}`) },
		"validate timelock genesis: params": func(e *genesisSeedEconomics) { e.TimelockParams = json.RawMessage(`{"delay_seconds":"0"}`) },
	} {
		seed := newEconomicsSeed()
		change(seed.Economics)
		_, err := applyGenesisSeed(application.AppCodec(), document, seed)
		require.ErrorContains(t, err, want)
	}
}
