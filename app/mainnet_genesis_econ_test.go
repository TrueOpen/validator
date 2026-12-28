package app

import (
	"bytes"
	"encoding/json"
	"math"
	"slices"
	"testing"
	"time"

	sdkmath "cosmossdk.io/math"
	"github.com/cosmos/cosmos-sdk/codec"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	slashingtypes "github.com/cosmos/cosmos-sdk/x/slashing/types"
	"github.com/stretchr/testify/require"

	custodytypes "github.com/TrueOpen/node/x/custody/types"
	emissiontypes "github.com/TrueOpen/node/x/emission/types"
	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	stakebooktypes "github.com/TrueOpen/node/x/stakebook/types"
	tasktypes "github.com/TrueOpen/node/x/task/types"
	timelocktypes "github.com/TrueOpen/node/x/timelock/types"
)

// mainnetGenesis is the least a genesis of a chain with real value must say.
type mainnetGenesis struct {
	hub       *hubtypes.GenesisState
	task      *tasktypes.GenesisState
	timelock  *timelocktypes.GenesisState
	emission  *emissiontypes.GenesisState
	stakebook *stakebooktypes.GenesisState
	custody   *custodytypes.GenesisState
	auth      *authtypes.GenesisState
	bank      *banktypes.GenesisState
	slashing  *slashingtypes.GenesisState
	gov       *govv1.GenesisState
}

func newMainnetGenesis() mainnetGenesis {
	const to1 = emissiontypes.UTO1PerTO1
	g := mainnetGenesis{
		hub: hubtypes.DefaultGenesis(), task: tasktypes.DefaultGenesis(), timelock: timelocktypes.DefaultGenesis(),
		emission: emissiontypes.DefaultGenesis(), stakebook: stakebooktypes.DefaultGenesis(), custody: custodytypes.DefaultGenesis(),
		auth: authtypes.DefaultGenesisState(), bank: banktypes.DefaultGenesisState(), slashing: slashingtypes.DefaultGenesisState(), gov: govv1.DefaultGenesisState(),
	}
	g.hub.TxPolicy = &hubtypes.TxPolicyState{Version: 1, Params: hubtypes.RecommendedTxPolicyParams()}
	g.hub.Params = g.hub.Params.WithV1C3Recommended()
	params := &g.hub.Params
	params.Beacon.VrfRequiredFromHeight = 1
	params.Phase0.BusinessDenom, params.Phase0.NativeTokenEnabled = shared.NativeDenom, true
	economics := proposedEconomics()
	params.SchemaVersion, params.Economics = hubtypes.HubParamsSchemaVersionV4, &economics
	params.Treasury.ModelProfileRegistrationFee = shared.NewAmount(1_000 * to1)
	params.Service.WorkerQuotaPeriodValueBpsOfBond = 0
	params.Service.ServiceUnbondingPeriodBlocks, params.Service.RecordRetentionBlocks = 3_628_800, 3_628_800
	params.Service.StopDispatchOnUnbondRequest, params.Service.UnbondRequiresNoOpenTasks, params.Service.MinValidatorSeparation = true, true, true
	params.DispatchWeight.StakelessAdmission = false
	for i, bond := range []uint64{120_000, 180_000, 250_000, 300_000, 300_000} {
		params.Service.WorkerBondFloorByTier = append(params.Service.WorkerBondFloorByTier, hubtypes.WorkerBondFloorV1{ResourceTier: uint32(i + 1), MinBond: shared.NewAmount(bond * to1)})
	}
	params.Builder.BuilderFaultRetentionBlocks = 3_628_800
	g.slashing.Params.SlashFractionDowntime = sdkmath.LegacyZeroDec()
	g.slashing.Params.SlashFractionDoubleSign = sdkmath.LegacyNewDecWithPrec(20, 2)
	g.emission.Bucket = emissiontypes.BucketState{
		Water: shared.NewAmount(0), SupplySideStandard: shared.NewAmount(13_440_000 * to1), BuilderSideStandard: shared.NewAmount(3_780_000 * to1),
		ValidatorFloor: shared.NewAmount(300_000 * to1), Day: 20_832, GenesisDay: 20_833,
	}
	g.task.Params = g.task.Params.WithV1Recommended(1)
	g.task.Params.Evidence.MaxEvidenceRetentionBlocks = 216_000
	g.task.Params.Dispatch.DispatchChallengeWindowBlocks = 7_200
	g.task.Params.Dispatch.DispatchChallengeResponseBlocks = 1_800
	g.task.Params.Verification.BatchSettlementPeriodBlocks = 216_000
	g.task.Params = g.task.Params.WithRecommendedMaterialLock()
	g.task.Params.Verification.CheatRollingWindowBlocks = 6_480_000
	g.task.Params.Dispatch.DispatchCompensationClaimWindowBlocks = 7_200
	g.task.Params.Dispatch.DispatchCompensationRebuttalBlocks = 1_800
	g.stakebook.Params.ValidatorVotesNeedMajority = true
	for i, limit := range []uint64{300_000, 30_000_000, 30_000_000, 150_000_000} { // GPU, validator, gateway, channel
		g.stakebook.Params.BootstrapRoleCaps[i].PerAddressCap = shared.NewAmount(limit * to1)
	}
	g.stakebook.Params.BootstrapRoleCaps[0].PerClusterCap = shared.NewAmount(10_000_000 * to1)
	g.timelock.Params.CancellerAddress = custodytypes.CustodyAddress(1).String()
	g.emission.Params.OperatorDailyRewardBpsOfBond = emissiontypes.RecommendedOperatorDailyRewardBpsOfBond
	g.emission.Params.MaxOrderAmount = shared.NewAmount(50_000_000_000)
	g.emission.MintLedger.GenesisMinted = shared.NewAmount(nativeGenesisSupply)
	grant := func(category emissiontypes.VestingCategory, total uint64, cliff uint32) emissiontypes.VestingGrant {
		beneficiary := custodytypes.CustodyAddress(4)
		if category == emissiontypes.VestingCategory_VESTING_CATEGORY_TEAM {
			beneficiary = custodytypes.CustodyAddress(5)
		}
		return emissiontypes.VestingGrant{Category: category, BeneficiaryAddress: beneficiary.String(), Total: shared.NewAmount(total * to1), Released: shared.NewAmount(0), CliffMonths: cliff, LinearMonths: 24}
	}
	g.emission.VestingGrants = []emissiontypes.VestingGrant{
		grant(emissiontypes.VestingCategory_VESTING_CATEGORY_TEAM, 1_220_000_000, 12),
		grant(emissiontypes.VestingCategory_VESTING_CATEGORY_TEAM, 40_000_000, 12),
		grant(emissiontypes.VestingCategory_VESTING_CATEGORY_INVESTOR, 1_260_000_000, 6),
	}
	var members []string
	for i := range byte(5) {
		members = append(members, sdk.AccAddress(bytes.Repeat([]byte{i + 20}, 20)).String())
	}
	*params = params.WithCustodyFeeBypass()
	setAccounts(&g, append(members, sdk.AccAddress(bytes.Repeat([]byte{8}, 20)).String())...)
	actions := map[uint64][]custodytypes.CustodyActionKind{
		1: {
			custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_TRANSFER, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_ALLOCATE_BOOTSTRAP, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_RECALL_BOOTSTRAP,
			custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_CANCEL_TIMELOCKED, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_REVIEW_PENALTIES, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_ACCEPT_CANCELLER, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_VETO_EMERGENCY,
		},
		2: {custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_TRANSFER, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_CANCEL_TIMELOCKED, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_ACCEPT_CANCELLER, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_VETO_EMERGENCY},
		3: {custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_TRANSFER, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_ALLOCATE_BOOTSTRAP, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_RECALL_BOOTSTRAP, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_BUILDER_PAYEE, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_REVIEW_PENALTIES, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_PROPOSE_EMERGENCY, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_WITHDRAW_EMERGENCY},
		4: {custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_TRANSFER, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_CLAIM_VESTED, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_BENEFICIARY, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_BUILDER_PAYEE},
		5: {custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_TRANSFER, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_CLAIM_VESTED, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_BENEFICIARY, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_BUILDER_PAYEE},
	}
	g.stakebook.Params.BootstrapOperatorAddress = custodytypes.CustodyAddress(3).String()
	g.task.Params.Verification.CheatReviewAuthority = custodytypes.CustodyAddress(3).String()
	g.emission.BuilderPayees = []emissiontypes.BuilderPayee{{
		Category: emissiontypes.BuilderCategory_BUILDER_CATEGORY_FOUNDATION, PayeeAddress: custodytypes.CustodyAddress(3).String(),
	}}
	g.stakebook.BootstrapPool.Available = shared.NewAmount(300_000_000 * to1)
	for id, amount := range map[uint64]uint64{1: 250_000_000 * to1, 2: 210_000_000 * to1, 3: 500_000_000 * to1, 4: 0, 5: 0} {
		address := custodytypes.CustodyAddress(id).String()
		g.custody.Custodies = append(g.custody.Custodies, custodytypes.Custody{
			Id: id, Address: address, MemberAddresses: members, Threshold: 3, AllowedActions: actions[id],
		})
		if amount != 0 {
			g.custody.Totals = append(g.custody.Totals, custodytypes.CustodyTotals{CustodyId: id, Received: shared.NewAmount(amount), Paid: shared.NewAmount(0)})
			g.bank.Balances = append(g.bank.Balances, banktypes.Balance{Address: address, Coins: sdk.NewCoins(sdk.NewCoin(shared.NativeDenom, sdkmath.NewIntFromUint64(amount)))})
		}
	}
	week := 7 * 24 * time.Hour
	g.gov.Params.VotingPeriod, g.gov.Params.Quorum = &week, "0.15"
	g.gov.Params.MinDeposit = sdk.NewCoins(sdk.NewInt64Coin(shared.NativeDenom, 1_000_000))
	g.gov.Params.ExpeditedMinDeposit = sdk.NewCoins(sdk.NewCoin(shared.NativeDenom, sdkmath.NewIntFromUint64(emissiontypes.MaxSupply+1)))
	return g
}

func (g mainnetGenesis) sections(cdc codec.JSONCodec) map[string]json.RawMessage {
	return map[string]json.RawMessage{
		hubtypes.ModuleName: cdc.MustMarshalJSON(g.hub), tasktypes.ModuleName: cdc.MustMarshalJSON(g.task),
		timelocktypes.ModuleName: cdc.MustMarshalJSON(g.timelock), emissiontypes.ModuleName: cdc.MustMarshalJSON(g.emission),
		stakebooktypes.ModuleName: cdc.MustMarshalJSON(g.stakebook), custodytypes.ModuleName: cdc.MustMarshalJSON(g.custody),
		authtypes.ModuleName: cdc.MustMarshalJSON(g.auth), banktypes.ModuleName: cdc.MustMarshalJSON(g.bank), slashingtypes.ModuleName: cdc.MustMarshalJSON(g.slashing),
		govtypes.ModuleName: cdc.MustMarshalJSON(g.gov),
	}
}

// The other tests of a mainnet genesis are about the chain that may start.
var materialLockShipped = materialLockReady

func init() { materialLockReady = true }

func TestNoMainnetStartsBeforeTheRecheckOfUnpaidOrders(t *testing.T) {
	require.False(t, materialLockShipped, "set it only together with the recheck")
	params := newMainnetGenesis().task.Params
	require.NoError(t, checkMainnetTaskParams(params))
	materialLockReady = false
	t.Cleanup(func() { materialLockReady = true })
	require.ErrorContains(t, checkMainnetTaskParams(params), "until this program has the parameters for the recheck of unpaid orders")
}

func TestCheckMainnetGenesisOfTheEconomicModules(t *testing.T) {
	cdc := newTestApp(t).appCodec
	check := func(chainID string, change func(*mainnetGenesis), drop ...string) error {
		genesis := newMainnetGenesis()
		change(&genesis)
		sections := genesis.sections(cdc)
		for _, name := range drop {
			delete(sections, name)
		}
		raw, err := json.Marshal(sections)
		require.NoError(t, err)
		return CheckMainnetGenesis(cdc, chainID, 1, raw)
	}
	same := func(*mainnetGenesis) {}
	require.NoError(t, check("trueopen-1", same))
	for name := range newMainnetGenesis().sections(cdc) {
		if name != hubtypes.ModuleName {
			require.ErrorContains(t, check("trueopen-1", same, name), "has no "+name+" section")
		}
	}
	one := shared.NewAmount(1)
	setHot := func(g *mainnetGenesis, daily uint64) {
		limits := &custodyOf(g, 2).Limits
		limits.HotOperatorAddress, limits.HotDailyLimit = sdk.AccAddress(bytes.Repeat([]byte{9}, 20)).String(), shared.NewAmount(daily)
		setAccounts(g, append(slices.Clone(custodyOf(g, 2).MemberAddresses), limits.HotOperatorAddress)...)
	}
	require.NoError(t, check("trueopen-1", func(g *mainnetGenesis) {
		for i := range g.custody.Custodies {
			g.custody.Custodies[i].Limits.UnlimitedDaily = true
		}
	}), "the members need no daily limit")
	require.NoError(t, check("trueopen-1", func(g *mainnetGenesis) {
		g.stakebook.BootstrapPool.Available = shared.NewAmount(800_000_000 * emissiontypes.UTO1PerTO1)
		setCustody(g, 3, 0, true)
	}), "the genesis file splits the foundation's part")
	require.NoError(t, check("trueopen-1", func(g *mainnetGenesis) { setHot(g, 50_000_000*emissiontypes.UTO1PerTO1) }))
	oneKey := sdk.AccAddress(bytes.Repeat([]byte{8}, 20)).String()
	for want, change := range map[string]func(*mainnetGenesis){
		"canceller_address": func(g *mainnetGenesis) { g.timelock.Params.CancellerAddress = "" },
		"timelock canceller_address must be a custody account": func(g *mainnetGenesis) { g.timelock.Params.CancellerAddress = oneKey },
		"must be allowed to CUSTODY_ACTION_KIND_ACCEPT_CANCELLER": func(g *mainnetGenesis) {
			disallow(g, 1, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_ACCEPT_CANCELLER)
		},
		"no change of the timelock canceller": func(g *mainnetGenesis) { g.timelock.PendingCancellerAddress = custodytypes.CustodyAddress(2).String() },
		"must be allowed to CUSTODY_ACTION_KIND_VETO_EMERGENCY": func(g *mainnetGenesis) {
			disallow(g, 1, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_VETO_EMERGENCY)
		},
		"custody 3 must exist and be allowed to CUSTODY_ACTION_KIND_PROPOSE_EMERGENCY": func(g *mainnetGenesis) {
			disallow(g, 3, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_PROPOSE_EMERGENCY)
		},
		"custody 3 must exist and be allowed to CUSTODY_ACTION_KIND_WITHDRAW_EMERGENCY": func(g *mainnetGenesis) {
			disallow(g, 3, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_WITHDRAW_EMERGENCY)
		},
		"must be allowed to CUSTODY_ACTION_KIND_CANCEL_TIMELOCKED": func(g *mainnetGenesis) {
			disallow(g, 1, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_CANCEL_TIMELOCKED)
		},
		"delay_seconds": func(g *mainnetGenesis) { g.timelock.Params.DelaySeconds = timelocktypes.MainnetMinDelaySeconds - 1 },
		"infer_timeout_pause fields must be zero": func(g *mainnetGenesis) {
			v := &g.task.Params.Verification
			v.InferTimeoutPauseFree, v.InferTimeoutPauseWindowBlocks, v.InferTimeoutPauseBlocks = 2, 9_000, 1_500
		},
		"fee rule 5 is not ready":                               func(g *mainnetGenesis) { g.task.Params = g.task.Params.WithFeeRuleV5() },
		"got 7199 and 1800":                                     func(g *mainnetGenesis) { g.task.Params.Dispatch.DispatchChallengeWindowBlocks-- },
		"got 7200 and 1799":                                     func(g *mainnetGenesis) { g.task.Params.Dispatch.DispatchChallengeResponseBlocks-- },
		"batch_settlement_period_blocks":                        func(g *mainnetGenesis) { g.task.Params.Verification.BatchSettlementPeriodBlocks-- },
		"native_token_enabled must be true":                     func(g *mainnetGenesis) { g.hub.Params.Phase0.NativeTokenEnabled = false },
		"with the economics group":                              func(g *mainnetGenesis) { g.hub.Params.SchemaVersion, g.hub.Params.Economics = 3, nil },
		"model_profile_registration_fee must be 1000000000uto1": func(g *mainnetGenesis) { g.hub.Params.Treasury.ModelProfileRegistrationFee = one },
		"worker_quota_period_value_bps_of_bond":                 func(g *mainnetGenesis) { g.hub.Params.Service.WorkerQuotaPeriodValueBpsOfBond = 1 },
		"nothing frozen":                                        func(g *mainnetGenesis) { g.stakebook.BootstrapPool.Frozen = one },
		"validator_votes_need_majority must be true":            func(g *mainnetGenesis) { g.stakebook.Params.ValidatorVotesNeedMajority = false },
		"stake_voting_active must be false":                     func(g *mainnetGenesis) { g.stakebook.StakeVotingActive = true },
		"stake_voting_since_time 0":                             func(g *mainnetGenesis) { g.stakebook.StakeVotingSinceTime = 1 },
		"stake_voting_activation_days must be at least 14":      func(g *mainnetGenesis) { g.stakebook.Params.StakeVotingActivationDays = 13 },
		"params: bootstrap_role_caps must be":                   func(g *mainnetGenesis) { g.stakebook.Params.BootstrapRoleCaps[2].PerAddressCap = shared.NewAmount(0) },
		"operator_daily_reward_bps_of_bond must be 500":         func(g *mainnetGenesis) { g.emission.Params.OperatorDailyRewardBpsOfBond++ },
		"operator_daily_reward_bps_of_bond must be 500, got 0":  func(g *mainnetGenesis) { g.emission.Params.OperatorDailyRewardBpsOfBond = 0 },
		"slash_fraction_double_sign": func(g *mainnetGenesis) {
			g.slashing.Params.SlashFractionDoubleSign = sdkmath.LegacyNewDecWithPrec(199, 3)
		},
		"12 cliff and 24 linear months": func(g *mainnetGenesis) { g.emission.VestingGrants[0].CliffMonths = 11 },
		"must start unreleased":         func(g *mainnetGenesis) { g.emission.VestingGrants[2].Released = one },
		"tx_policy.params.rule_version": func(g *mainnetGenesis) { g.hub.TxPolicy = nil },
		"business_denom must be uto1":   func(g *mainnetGenesis) { g.hub.Params.Phase0.BusinessDenom = "uusdc" },
		"per_cluster_cap of a GPU node must be 10000000000000uto1, got 0": func(g *mainnetGenesis) {
			g.stakebook.Params.BootstrapRoleCaps[0].PerClusterCap = shared.NewAmount(0)
		},
		"per_cluster_cap of a GPU node must be 10000000000000uto1, got 9": func(g *mainnetGenesis) {
			g.stakebook.Params.BootstrapRoleCaps[0].PerClusterCap = shared.NewAmount(9_999_999_999_999)
		},
		"max_order_amount":                     func(g *mainnetGenesis) { g.emission.Params.MaxOrderAmount = shared.NewAmount(0) },
		"the overflow vault and day_clawbacks": func(g *mainnetGenesis) { g.emission.DayClawbacks = []emissiontypes.DayClawback{{}} },
		"penalty_rules must be empty": func(g *mainnetGenesis) {
			g.task.PenaltyRules = &tasktypes.PenaltyRulesGenesisState{DayStartHeights: []tasktypes.DayStartHeightState{{Day: 1, Height: 1}}}
		},
		"bridge.bootstrap must not be armed": func(g *mainnetGenesis) {
			g.hub.Bridge.Bootstrap.Mode = hubtypes.BridgeBootstrapModeV1_BRIDGE_BOOTSTRAP_MODE_V1_ARMED
		},
		"service address of a gateway": func(g *mainnetGenesis) {
			g.hub.Builders = []hubtypes.BuilderState{{CurrentServiceAddress: sdk.AccAddress(bytes.Repeat([]byte{7}, 20)).String()}}
		},
		"service address of a GPU node": func(g *mainnetGenesis) {
			g.hub.CortexNodes = []hubtypes.CortexNodeState{{CurrentServiceAddress: sdk.AccAddress(bytes.Repeat([]byte{7}, 20)).String()}}
		},
		"whitelist entry 0": func(g *mainnetGenesis) {
			g.emission.PendingWhitelist = []emissiontypes.WhitelistEntry{{ReferenceUnitPrice: one, ReferenceQuantity: 1}}
		},
		"whitelist entry 1": func(g *mainnetGenesis) {
			g.emission.Whitelist = []emissiontypes.WhitelistEntry{
				{ReferenceUnitPrice: shared.NewAmount(1_000_000), ReferenceQuantity: emissiontypes.MinReferenceOrder},
				{ReferenceUnitPrice: one, ReferenceQuantity: 1},
			}
		},
		"CATEGORY_TEAM must add up to":                           func(g *mainnetGenesis) { g.emission.VestingGrants = g.emission.VestingGrants[1:] },
		"CATEGORY_INVESTOR must add up to":                       func(g *mainnetGenesis) { g.emission.VestingGrants[2].Total = one },
		"owes no rewards":                                        func(g *mainnetGenesis) { g.emission.ValidatorCashPool.Balance = one },
		"custody 1 holds 1uto1":                                  func(g *mainnetGenesis) { setCustody(g, 1, 1, false) },
		"custody 1 must have no hot operator":                    func(g *mainnetGenesis) { custodyOf(g, 1).Limits.HotOperatorAddress = oneKey },
		"custody 4 must have no hot operator":                    func(g *mainnetGenesis) { custodyOf(g, 4).Limits.HotOperatorAddress = oneKey },
		"custody 1 holds tokens and must be allowed to TRANSFER": func(g *mainnetGenesis) { custodyOf(g, 1).AllowedActions = custodyOf(g, 1).AllowedActions[1:] },
		"custody 2 holds tokens and must be allowed to TRANSFER": func(g *mainnetGenesis) { custodyOf(g, 2).AllowedActions = nil },
		"beneficiary_address: custody 4 must be allowed to CUSTODY_ACTION_KIND_TRANSFER": func(g *mainnetGenesis) {
			disallow(g, 4, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_TRANSFER)
		},
		"FOUNDATION: custody 6 must be allowed to CUSTODY_ACTION_KIND_TRANSFER": func(g *mainnetGenesis) {
			account := *custodyOf(g, 5)
			account.Id, account.Address, account.AllowedActions = 6, custodytypes.CustodyAddress(6).String(), nil
			g.custody.Custodies = append(g.custody.Custodies, account)
			g.emission.BuilderPayees[0].PayeeAddress = account.Address
		},
		"custody 2: hot_daily_limit must be in [1, 50000000000000] on chain \"trueopen-1\", got 0":              func(g *mainnetGenesis) { setHot(g, 0) },
		"custody 2: hot_daily_limit must be in [1, 50000000000000] on chain \"trueopen-1\", got 50000000000001": func(g *mainnetGenesis) { setHot(g, 50_000_000*emissiontypes.UTO1PerTO1+1) },
		"the foundation's part, got 960000000000001uto1":                                                        func(g *mainnetGenesis) { g.stakebook.BootstrapPool.Available = one },
		"the foundation's part, got 760000000000001uto1":                                                        func(g *mainnetGenesis) { setCustody(g, 3, 1, true) },
		"custody 1, 2 and 3 must exist":                                                                         func(g *mainnetGenesis) { *custodyOf(g, 2) = *custodyOf(g, 4) },
		"custody 4 is not the foundation's and must hold nothing": func(g *mainnetGenesis) {
			g.stakebook.BootstrapPool.Available = shared.NewAmount(299_999_999 * emissiontypes.UTO1PerTO1)
			moved := shared.NewAmount(emissiontypes.UTO1PerTO1)
			address := custodytypes.CustodyAddress(4).String()
			g.custody.Totals = append(g.custody.Totals, custodytypes.CustodyTotals{CustodyId: 4, Received: moved, Paid: shared.NewAmount(0)})
			g.bank.Balances = append(g.bank.Balances, banktypes.Balance{Address: address, Coins: sdk.NewCoins(sdk.NewInt64Coin(shared.NativeDenom, int64(emissiontypes.UTO1PerTO1)))})
		},
		"has paid before":                          func(g *mainnetGenesis) { g.custody.Totals[0].Paid = one },
		"cheat_review_authority must be a custody": func(g *mainnetGenesis) { g.task.Params.Verification.CheatReviewAuthority = "" },
		"has no custody proposals":                 func(g *mainnetGenesis) { g.custody.Proposals = []custodytypes.CustodyProposal{{Id: 1}} },
		"no used daily limits":                     func(g *mainnetGenesis) { g.custody.DayUsages = []custodytypes.CustodyDayUsage{{CustodyId: 1}} },
		"cheat_review_authority must be a custody account of this genesis, got \"" + oneKey: func(g *mainnetGenesis) {
			g.task.Params.Verification.CheatReviewAuthority = oneKey
		},
		"bootstrap_operator_address must be a custody": func(g *mainnetGenesis) { g.stakebook.Params.BootstrapOperatorAddress = oneKey },
		"must be allowed to CUSTODY_ACTION_KIND_ALLOCATE_BOOTSTRAP": func(g *mainnetGenesis) {
			disallow(g, 3, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_ALLOCATE_BOOTSTRAP)
		},
		"must be allowed to CUSTODY_ACTION_KIND_RECALL_BOOTSTRAP": func(g *mainnetGenesis) {
			disallow(g, 3, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_RECALL_BOOTSTRAP)
		},
		"must be allowed to CUSTODY_ACTION_KIND_REVIEW_PENALTIES": func(g *mainnetGenesis) {
			disallow(g, 3, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_REVIEW_PENALTIES)
		},
		"must be allowed to CUSTODY_ACTION_KIND_CLAIM_VESTED": func(g *mainnetGenesis) { custodyOf(g, 4).AllowedActions = custodyOf(g, 4).AllowedActions[:1] },
		"must be allowed to CUSTODY_ACTION_KIND_BENEFICIARY": func(g *mainnetGenesis) {
			disallow(g, 5, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_BENEFICIARY)
		},
		"must be allowed to CUSTODY_ACTION_KIND_BUILDER_PAYEE": func(g *mainnetGenesis) {
			disallow(g, 3, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_BUILDER_PAYEE)
		},
		"vesting_grants[1].beneficiary_address must be a custody": func(g *mainnetGenesis) { g.emission.VestingGrants[1].BeneficiaryAddress = oneKey },
		"no change of beneficiary under way":                      func(g *mainnetGenesis) { g.emission.VestingGrants[0].PendingBeneficiaryAddress = oneKey },
		"FOUNDATION must be a custody":                            func(g *mainnetGenesis) { g.emission.BuilderPayees[0].PayeeAddress = oneKey },
		"no change of payee under way":                            func(g *mainnetGenesis) { g.emission.BuilderPayees[0].PendingPayeeAddress = oneKey },
		"custody 4: threshold must be at least 3 for 5 members":   func(g *mainnetGenesis) { custodyOf(g, 4).Threshold = 2 },
		"verification.cheat_review_authority: at least two custody accounts of the foundation must be allowed to [CUSTODY_ACTION_KIND_REVIEW_PENALTIES], got 1": func(g *mainnetGenesis) {
			// An account of the investors does not count.
			custodyOf(g, 4).AllowedActions = append(slices.Clone(custodyOf(g, 4).AllowedActions), custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_REVIEW_PENALTIES)
			disallow(g, 1, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_REVIEW_PENALTIES)
		},
		"timelock canceller_address: at least two custody accounts of the foundation must be allowed to [CUSTODY_ACTION_KIND_CANCEL_TIMELOCKED CUSTODY_ACTION_KIND_VETO_EMERGENCY CUSTODY_ACTION_KIND_ACCEPT_CANCELLER], got 1": func(g *mainnetGenesis) {
			disallow(g, 2, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_CANCEL_TIMELOCKED)
		},
		"bootstrap_operator_address: at least two custody accounts of the foundation must be allowed to [CUSTODY_ACTION_KIND_ALLOCATE_BOOTSTRAP CUSTODY_ACTION_KIND_RECALL_BOOTSTRAP], got 1": func(g *mainnetGenesis) {
			disallow(g, 1, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_RECALL_BOOTSTRAP)
		},
		"custody 3: an account needs at least 5 members": func(g *mainnetGenesis) {
			custodyOf(g, 3).MemberAddresses = custodyOf(g, 3).MemberAddresses[:4]
		},
		"custody 5: an account needs at least 3 members": func(g *mainnetGenesis) {
			custodyOf(g, 5).MemberAddresses, custodyOf(g, 5).Threshold = custodyOf(g, 5).MemberAddresses[:2], 2
		},
		"the builder payee of BUILDER_CATEGORY_FOUNDATION: custody 4 is of the team or the investors": func(g *mainnetGenesis) {
			g.emission.BuilderPayees[0].PayeeAddress = custodytypes.CustodyAddress(4).String()
		},
		"timelock canceller_address: custody 5 is of the team or the investors": func(g *mainnetGenesis) {
			custodyOf(g, 5).AllowedActions = custodyOf(g, 1).AllowedActions
			g.timelock.Params.CancellerAddress = custodytypes.CustodyAddress(5).String()
		},
		"v1_protocol_enabled must be true":        func(g *mainnetGenesis) { g.task.Params.Verification.V1ProtocolEnabled = false },
		"task schema_version must be at least 3":  func(g *mainnetGenesis) { g.task.Params.SchemaVersion = 2 },
		"max_evidence_retention_blocks must be 2": func(g *mainnetGenesis) { g.task.Params.Evidence.MaxEvidenceRetentionBlocks-- },
		"material_lock_rule must be 1":            func(g *mainnetGenesis) { g.task.Params.Verification.MaterialLockRule = 0 },
		"must be [500 2000 10000], got [500 1999": func(g *mainnetGenesis) { g.task.Params.Verification.TransitionCheatSlashTier2Bps-- },
		"builder_fault_retention_blocks must be":  func(g *mainnetGenesis) { g.hub.Params.Builder.BuilderFaultRetentionBlocks-- },
		"cheat_rolling_window_blocks must be 648": func(g *mainnetGenesis) { g.task.Params.Verification.CheatRollingWindowBlocks-- },
		"a compensation needs 7200 blocks":        func(g *mainnetGenesis) { g.task.Params.Dispatch.DispatchCompensationClaimWindowBlocks-- },
		"and 1800 to object":                      func(g *mainnetGenesis) { g.task.Params.Dispatch.DispatchCompensationRebuttalBlocks-- },
		"pays nothing for tier 3": func(g *mainnetGenesis) {
			g.task.Params.Dispatch.PrefillCompensationByModelTier[2].Amount = shared.NewAmount(0)
		},
		"pays nothing for tier 5": func(g *mainnetGenesis) {
			rows := &g.task.Params.Dispatch.PrefillCompensationByModelTier
			*rows = (*rows)[:4]
		},
		"builder_compensation_account_min_balance": func(g *mainnetGenesis) {
			g.task.Params.Dispatch.BuilderCompensationAccountMinBalance = shared.NewAmount(0)
		},
		"service_unbonding_period_blocks": func(g *mainnetGenesis) { g.hub.Params.Service.ServiceUnbondingPeriodBlocks-- },
		"treasury_annual_spend_cap": func(g *mainnetGenesis) {
			g.hub.Params.Economics.TreasuryAnnualSpendCap = shared.NewAmount(210_000_000*emissiontypes.UTO1PerTO1 + 1)
		},
		"overflow_annual_spend_cap":            func(g *mainnetGenesis) { g.emission.Params.OverflowAnnualSpendCap = one },
		"slash_fraction_downtime":              func(g *mainnetGenesis) { g.slashing.Params.SlashFractionDowntime = sdkmath.LegacyNewDecWithPrec(1, 4) },
		"needs an account in the auth genesis": func(g *mainnetGenesis) { setAccounts(g, custodyOf(g, 1).MemberAddresses[:4]...) },
		"custody 2: " + oneKey + " needs an account": func(g *mainnetGenesis) {
			custodyOf(g, 2).Limits.HotOperatorAddress, custodyOf(g, 2).Limits.HotDailyLimit = oneKey, one
			setAccounts(g, custodyOf(g, 1).MemberAddresses...)
		},
		"fee_bypass_type_urls must contain /custody.v1.MsgCustodyApprove": func(g *mainnetGenesis) {
			urls := g.hub.Params.Phase0.FeeBypassTypeUrls
			g.hub.Params.Phase0.FeeBypassTypeUrls = slices.DeleteFunc(slices.Clone(urls), func(url string) bool { return url == "/custody.v1.MsgCustodyApprove" })
		},
		"a new chain has no proposals":    func(g *mainnetGenesis) { g.gov.Proposals = []*govv1.Proposal{{Id: 1}} },
		": min_deposit must be":           func(g *mainnetGenesis) { g.gov.Params.MinDeposit = sdk.NewCoins(sdk.NewInt64Coin("uusdc", 1)) },
		"expedited_min_deposit must be a": func(g *mainnetGenesis) { g.gov.Params.ExpeditedMinDeposit = sdk.NewCoins(sdk.NewInt64Coin("uusdc", 1)) },
		"turns expedited proposals off": func(g *mainnetGenesis) {
			g.gov.Params.ExpeditedMinDeposit = sdk.NewCoins(sdk.NewCoin(shared.NativeDenom, sdkmath.NewIntFromUint64(emissiontypes.MaxSupply)))
		},
		"must add up to less than 336h0m0s": func(g *mainnetGenesis) {
			five := 5 * 24 * time.Hour // with 7 days and 48 hours it is 14 days
			g.gov.Params.MaxDepositPeriod = &five
		},
		"max_deposit_period 336h0m0s":                                     func(g *mainnetGenesis) { long := 14 * 24 * time.Hour; g.gov.Params.MaxDepositPeriod = &long },
		"the timelock of 432000s":                                         func(g *mainnetGenesis) { g.timelock.Params.DelaySeconds = 5 * 24 * 60 * 60 },
		"gov genesis of chain \"trueopen-1\": the parameters are missing": func(g *mainnetGenesis) { g.gov.Params.MaxDepositPeriod = nil },
		"voting_period must be":                                           func(g *mainnetGenesis) { *g.gov.Params.VotingPeriod -= time.Second },
		"got 0.149":                                                       func(g *mainnetGenesis) { g.gov.Params.Quorum = "0.149" },
		"got 0.334":                                                       func(g *mainnetGenesis) { g.gov.Params.Quorum = "0.334" },
		"threshold must be":                                               func(g *mainnetGenesis) { g.gov.Params.Threshold = "0.499" },
	} {
		require.ErrorContains(t, check("trueopen-1", change), want)
		require.NoError(t, check("trueopen-testnet-1", change), "a chain without real value may do as it likes")
	}
	require.NoError(t, check("trueopen-1", func(g *mainnetGenesis) {
		for _, id := range []uint64{4, 5} {
			custodyOf(g, id).MemberAddresses, custodyOf(g, id).Threshold = custodyOf(g, id).MemberAddresses[:3], 2
		}
	}), "two of three is enough for the investors and the team")
	for name, change := range map[string]func([]hubtypes.WorkerBondFloorV1) []hubtypes.WorkerBondFloorV1{
		"no bond":         func([]hubtypes.WorkerBondFloorV1) []hubtypes.WorkerBondFloorV1 { return nil },
		"a tier less":     func(f []hubtypes.WorkerBondFloorV1) []hubtypes.WorkerBondFloorV1 { return f[:4] },
		"a wrong amount":  func(f []hubtypes.WorkerBondFloorV1) []hubtypes.WorkerBondFloorV1 { f[1].MinBond = one; return f },
		"the wrong tiers": func(f []hubtypes.WorkerBondFloorV1) []hubtypes.WorkerBondFloorV1 { f[4].ResourceTier = 4; return f },
	} {
		require.ErrorContains(t, check("trueopen-1", func(g *mainnetGenesis) {
			g.hub.Params.Service.WorkerBondFloorByTier = change(g.hub.Params.Service.WorkerBondFloorByTier)
		}), "service.worker_bond_floor_by_tier must be", name)
	}
	for name, change := range map[string]func(*emissiontypes.BucketState){
		"supply side":    func(b *emissiontypes.BucketState) { b.SupplySideStandard = one },
		"builder side":   func(b *emissiontypes.BucketState) { b.BuilderSideStandard = one },
		"floor":          func(b *emissiontypes.BucketState) { b.ValidatorFloor = one },
		"water":          func(b *emissiontypes.BucketState) { b.Water = one },
		"no genesis day": func(b *emissiontypes.BucketState) { b.GenesisDay = 0 },
		"day before 0":   func(b *emissiontypes.BucketState) { b.GenesisDay, b.Day = 0, math.MaxUint64 },
		"last day":       func(b *emissiontypes.BucketState) { b.Day++ },
	} {
		require.ErrorContains(t, check("trueopen-1", func(g *mainnetGenesis) { change(&g.emission.Bucket) }), "the bucket must be empty", name)
	}
	require.NoError(t, check("trueopen-1", func(g *mainnetGenesis) { g.emission.Params.RewardFlowBpsOfBond = 2_500 }), "the constant, written out")
	require.NoError(t, check("trueopen-1", func(g *mainnetGenesis) { g.stakebook.Params.StakeVotingActivationDays = 30 }))
	for want, change := range map[string]func(*emissiontypes.EmissionParamsV1){
		"emission_rate_ppm must be 330000, got 329999": func(p *emissiontypes.EmissionParamsV1) { p.EmissionRatePpm-- },
		"gateway_split_parts must be 2, got 3":         func(p *emissiontypes.EmissionParamsV1) { p.GatewaySplitParts++ },
		"claim_expiry_days must be 90":                 func(p *emissiontypes.EmissionParamsV1) { p.ClaimExpiryDays-- },
		"validator_equal_share_bps must be 5000":       func(p *emissiontypes.EmissionParamsV1) { p.ValidatorEqualShareBps-- },
		"concentration_multiple_bps must be 30000":     func(p *emissiontypes.EmissionParamsV1) { p.ConcentrationMultipleBps++ },
		"reward_flow_bps_of_bond must be 0, got 2501":  func(p *emissiontypes.EmissionParamsV1) { p.RewardFlowBpsOfBond = 2_501 },
	} {
		require.ErrorContains(t, check("trueopen-1", func(g *mainnetGenesis) { change(&g.emission.Params) }), want)
	}
	for want, change := range map[string]func(*stakebooktypes.StakebookParamsV1){
		"stake_voting_activation_total must be": func(p *stakebooktypes.StakebookParamsV1) { p.StakeVotingActivationTotal = one },
		"routine_tier must be":                  func(p *stakebooktypes.StakebookParamsV1) { p.RoutineTier.QuorumBps-- },
		"high_tier must be": func(p *stakebooktypes.StakebookParamsV1) {
			p.HighTier.ThresholdNumerator, p.HighTier.ThresholdDenominator = 1, 2
		},
		"channel_stake_multiple must be 15":  func(p *stakebooktypes.StakebookParamsV1) { p.ChannelStakeMultiple-- },
		"fee_over_quota_bps must be 2100":    func(p *stakebooktypes.StakebookParamsV1) { p.FeeOverQuotaBps++ },
		"delegation_cap_multiple must be 10": func(p *stakebooktypes.StakebookParamsV1) { p.DelegationCapMultiple++ },
		"frozen_releases_role_cap must be":   func(p *stakebooktypes.StakebookParamsV1) { p.FrozenReleasesRoleCap = true },
	} {
		require.ErrorContains(t, check("trueopen-1", func(g *mainnetGenesis) { change(&g.stakebook.Params) }), want)
		require.NoError(t, check("trueopen-testnet-1", func(g *mainnetGenesis) { change(&g.stakebook.Params) }))
	}
	for name, change := range map[string]func(*emissiontypes.GenesisState){
		"day":    func(e *emissiontypes.GenesisState) { e.DayRecords = make([]emissiontypes.DayRecord, 1) },
		"debt":   func(e *emissiontypes.GenesisState) { e.RewardDebts = make([]emissiontypes.RewardDebt, 1) },
		"params": func(e *emissiontypes.GenesisState) { next := e.Params; e.NextParams = &next },
	} {
		require.ErrorContains(t, check("trueopen-1", func(g *mainnetGenesis) { change(g.emission) }), "no rows of days", name)
	}
	for _, change := range []func(*emissiontypes.MintLedger){
		func(l *emissiontypes.MintLedger) { l.GenesisMinted = shared.NewAmount(nativeGenesisSupply - 1) },
		func(l *emissiontypes.MintLedger) { l.SupplySideMinted = one },
		func(l *emissiontypes.MintLedger) { l.BuilderSideMinted = one },
	} {
		require.ErrorContains(t, check("trueopen-1", func(g *mainnetGenesis) { change(&g.emission.MintLedger) }), "and nothing else")
	}
}

func setAccounts(g *mainnetGenesis, addresses ...string) {
	var accounts authtypes.GenesisAccounts
	for _, address := range addresses {
		accounts = append(accounts, authtypes.NewBaseAccountWithAddress(sdk.MustAccAddressFromBech32(address)))
	}
	packed, err := authtypes.PackAccounts(accounts)
	if err != nil {
		panic(err)
	}
	g.auth.Accounts = packed
}

func custodyOf(g *mainnetGenesis, id uint64) *custodytypes.Custody {
	i := slices.IndexFunc(g.custody.Custodies, func(c custodytypes.Custody) bool { return c.Id == id })
	return &g.custody.Custodies[i]
}

// setCustody changes the balance of a custody account, and its totals too if booked.
func setCustody(g *mainnetGenesis, id, amount uint64, booked bool) {
	address := custodytypes.CustodyAddress(id).String()
	for i := range g.bank.Balances {
		if g.bank.Balances[i].Address == address {
			g.bank.Balances[i].Coins = sdk.NewCoins(sdk.NewCoin(shared.NativeDenom, sdkmath.NewIntFromUint64(amount)))
		}
	}
	for i := range g.custody.Totals {
		if booked && g.custody.Totals[i].CustodyId == id {
			g.custody.Totals[i].Received = shared.NewAmount(amount)
		}
	}
}

// One coin less than the ledger is a burn on a running chain and a mistake on a
// new one.
func TestNewChainNeedsTheWholeMintedSupply(t *testing.T) {
	app := newTestApp(t)
	state, _ := nativeTokenGenesis(t, app)
	var emission emissiontypes.GenesisState
	app.AppCodec().MustUnmarshalJSON(state[emissiontypes.ModuleName], &emission)
	emission.MintLedger.GenesisMinted = shared.NewAmount(nativeGenesisSupply + 1)
	state[emissiontypes.ModuleName] = app.AppCodec().MustMarshalJSON(&emission)
	require.ErrorContains(t, initChain(app, state), "is not the minted total")

	app = newTestApp(t)
	addBankSupply(t, app, state, sdk.NewCoin(shared.NativeDenom, sdkmath.OneInt()), sdk.AccAddress(bytes.Repeat([]byte{9}, 20)).String())
	require.NoError(t, initChain(app, state))
}

// An export is restored without the checks of a new chain, but never with a fee
// rule this binary must not run.
func TestCheckMainnetGenesisHoldsAnExportToItsFeeRule(t *testing.T) {
	cdc := newTestApp(t).appCodec
	check := func(chainID string, change func(*mainnetGenesis)) error {
		genesis := newMainnetGenesis()
		genesis.hub.Params.Phase0.NativeTokenEnabled = false // refused on a new chain
		change(&genesis)
		raw, err := json.Marshal(genesis.sections(cdc))
		require.NoError(t, err)
		require.True(t, chainID != "trueopen-1" || SkipsMainnetGenesisCheck(chainID, 500, raw))
		return CheckMainnetGenesis(cdc, chainID, 500, raw)
	}
	rule5 := func(g *mainnetGenesis) { g.task.Params = g.task.Params.WithFeeRuleV5() }
	require.NoError(t, check("trueopen-1", func(*mainnetGenesis) {}))
	require.ErrorContains(t, check("trueopen-1", rule5), "fee rule 5 is not ready")
	require.NoError(t, check("trueopen-testnet-1", rule5))
}

// disallow takes an action away from a custody account.
func disallow(g *mainnetGenesis, id uint64, action custodytypes.CustodyActionKind) {
	account := custodyOf(g, id)
	account.AllowedActions = slices.DeleteFunc(slices.Clone(account.AllowedActions), func(kind custodytypes.CustodyActionKind) bool { return kind == action })
}

// The checks compare with the defaults of the modules. These are the numbers of the final
// document, written out, so that a changed default does not change what a mainnet needs.
func TestTheDecidedValuesOfAMainnet(t *testing.T) {
	to1 := func(amount uint64) shared.Amount { return shared.NewAmount(amount * emissiontypes.UTO1PerTO1) }
	stake := stakebooktypes.DefaultParams()
	require.Equal(t, to1(210_000_000), stake.StakeVotingActivationTotal)
	require.Equal(t, stakebooktypes.VoteTierParams{QuorumBps: 1_500, ThresholdNumerator: 1, ThresholdDenominator: 2}, stake.RoutineTier)
	require.Equal(t, stakebooktypes.VoteTierParams{QuorumBps: 2_500, ThresholdNumerator: 2, ThresholdDenominator: 3}, stake.HighTier)
	require.Equal(t, []uint32{15, 600, 2_100, 100, 10, 500, 1_000}, []uint32{
		stake.ChannelStakeMultiple, stake.FeeInQuotaBps, stake.FeeOverQuotaBps, stake.OperatorThresholdMultiple,
		stake.DelegationCapMultiple, stake.MinCommissionBps, stake.MaxCommissionBps,
	})
	require.Equal(t, to1(300_000), stake.SingleCardAverageBond)
	require.False(t, stake.FrozenReleasesRoleCap)
	for i, limit := range []uint64{315_000_000, 120_000_000, 90_000_000, 525_000_000} { // GPU, validator, gateway, channel
		require.Equal(t, to1(limit), stake.BootstrapRoleCaps[i].Cap)
	}
	emission := emissiontypes.DefaultParams()
	require.Equal(t, []uint32{330_000, 29, 2, 2, 60, 10, 7, 90, 30_000, 5_000}, []uint32{
		emission.EmissionRatePpm, emission.GpuSplitParts, emission.ValidatorSplitParts, emission.GatewaySplitParts, emission.BucketCapDays,
		emission.ReliefMultiple, emission.RewardDelayDays, emission.ClaimExpiryDays, emission.ConcentrationMultipleBps, emission.ValidatorEqualShareBps,
	})
}
