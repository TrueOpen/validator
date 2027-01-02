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

	hlwarptypes "github.com/bcp-innovations/hyperlane-cosmos/x/warp/types"

	custodytypes "github.com/TrueOpen/node/x/custody/types"
	hubtypes "github.com/TrueOpen/node/x/hub/types"
	issuancetypes "github.com/TrueOpen/node/x/issuance/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	shieldtypes "github.com/TrueOpen/node/x/shield/types"
	tasktypes "github.com/TrueOpen/node/x/task/types"
	timelocktypes "github.com/TrueOpen/node/x/timelock/types"
)

// mainnetGenesis is the least a genesis of a chain with real value must say.
type mainnetGenesis struct {
	hub      *hubtypes.GenesisState
	task     *tasktypes.GenesisState
	timelock *timelocktypes.GenesisState
	custody  *custodytypes.GenesisState
	auth     *authtypes.GenesisState
	bank     *banktypes.GenesisState
	slashing *slashingtypes.GenesisState
	gov      *govv1.GenesisState
	issuance *issuancetypes.GenesisState
	shield   *shieldtypes.GenesisState
}

func newMainnetGenesis() mainnetGenesis {
	g := mainnetGenesis{
		hub: hubtypes.DefaultGenesis(), task: tasktypes.DefaultGenesis(), timelock: timelocktypes.DefaultGenesis(),
		custody: custodytypes.DefaultGenesis(),
		auth:    authtypes.DefaultGenesisState(), bank: banktypes.DefaultGenesisState(), slashing: slashingtypes.DefaultGenesisState(), gov: govv1.DefaultGenesisState(), shield: shieldtypes.DefaultGenesis(),
		issuance: issuancetypes.DefaultGenesis(),
	}
	g.issuance.Params.MintLimit, g.issuance.Params.DailyMintLimit = shared.NewAmount(1), shared.NewAmount(1)
	g.shield.Params.ShieldPaused = true
	g.hub.TxPolicy = &hubtypes.TxPolicyState{Version: 1, Params: hubtypes.RecommendedTxPolicyParams()}
	g.hub.Params = g.hub.Params.WithV1C3Recommended()
	params := &g.hub.Params
	params.Beacon.VrfRequiredFromHeight = 1
	economics := proposedEconomics()
	params.SchemaVersion, params.Economics = hubtypes.HubParamsSchemaVersionV4, &economics
	params.MaxEndBlockStepFailureSeconds = 432_000
	params.Service.WorkerQuotaPeriodValueBpsOfBond = 0
	params.Service.ServiceUnbondingPeriodBlocks, params.Service.RecordRetentionBlocks = 3_628_800, 3_628_800
	params.Service.StopDispatchOnUnbondRequest, params.Service.UnbondRequiresNoOpenTasks, params.Service.MinValidatorSeparation = true, true, true
	for i, bond := range []uint64{120, 180, 250, 300, 300} {
		params.Service.WorkerBondFloorByTier = append(params.Service.WorkerBondFloorByTier, hubtypes.WorkerBondFloorV1{ResourceTier: uint32(i + 1), MinBond: shared.NewAmount(bond * 1_000_000)})
	}
	params.Builder.BuilderFaultRetentionBlocks = 3_628_800
	g.slashing.Params.SlashFractionDowntime = sdkmath.LegacyZeroDec()
	g.slashing.Params.SlashFractionDoubleSign = sdkmath.LegacyNewDecWithPrec(20, 2)
	g.task.Params = g.task.Params.WithV1Recommended(2)
	g.task.Params.Verification.AnchorAuditMode, g.task.Params.Verification.AnchorPanelSize, g.task.Params.Verification.AnchorPanelThreshold = 2, 3, 2
	g.task.Params.Verification.AnchorPanelVoteWindowBlocks, g.task.Params.Verification.AnchorPublicationWindowBlocks = 1_200, 1_200
	g.task.Params.Evidence.MaxEvidenceRetentionBlocks = 259_200
	g.task.Params.Dispatch.DispatchChallengeWindowBlocks = 7_200
	g.task.Params.Dispatch.DispatchChallengeResponseBlocks = 1_800
	g.task.Params.Verification.BatchSettlementPeriodBlocks = 216_000
	g.task.Params = g.task.Params.WithRecommendedMaterialLock().WithTimeoutFaultsRecorded()
	setWindows(g.task)
	g.task.Params.Dispatch.DispatchCompensationClaimWindowBlocks = 7_200
	g.task.Params.Dispatch.DispatchCompensationRebuttalBlocks = 1_800
	g.timelock.Params.CancellerAddress = custodytypes.CustodyAddress(1).String()
	var members []string
	for i := range byte(5) {
		members = append(members, sdk.AccAddress(bytes.Repeat([]byte{i + 20}, 20)).String())
	}
	*params = params.WithCustodyFeeBypass()
	setAccounts(&g, append(members, sdk.AccAddress(bytes.Repeat([]byte{8}, 20)).String())...)
	g.task.Params.Verification.CheatReviewAuthority = custodytypes.CustodyAddress(3).String()
	for id := uint64(1); id <= 3; id++ {
		amount := id * 1_000_000
		address := custodytypes.CustodyAddress(id).String()
		g.custody.Custodies = append(g.custody.Custodies, custodytypes.Custody{
			Id: id, Address: address, MemberAddresses: members, Threshold: 3, AllowedActions: mainnetCustodyActions[id],
		})
		g.custody.Totals = append(g.custody.Totals, custodytypes.CustodyTotals{CustodyId: id, Received: shared.NewAmount(amount), Paid: shared.NewAmount(0)})
		g.bank.Balances = append(g.bank.Balances, banktypes.Balance{Address: address, Coins: sdk.NewCoins(sdk.NewCoin(hubtypes.DefaultBusinessDenom, sdkmath.NewIntFromUint64(amount)))})
	}
	week := 7 * 24 * time.Hour
	g.gov.Params.VotingPeriod = &week
	g.gov.Params.MinDeposit = sdk.NewCoins(sdk.NewInt64Coin(hubtypes.DefaultBusinessDenom, 1_000_000))
	g.gov.Params.ExpeditedMinDeposit = sdk.NewCoins(sdk.NewCoin(hubtypes.DefaultBusinessDenom, sdkmath.NewIntFromUint64(math.MaxUint64).AddRaw(1)))
	return g
}

func setWindows(task *tasktypes.GenesisState) {
	v := &task.Params.Verification
	v.BatchPublicationWindowBlocks, v.ProbeRefusalWindowBlocks = 259_200, 259_200
	v.CheatRollingWindowBlocks, v.GrayWatchBlocks, v.VerifierMissWindowBlocks = 7_776_000, 7_776_000, 7_776_000
	v.VerifierWrongVoteWindowBlocks = 23_328_000
	v.ReferenceWindowBlocks, v.MaxAuditLifecycleBlocks, v.RecheckHoldMaxBlocks, v.RecheckMaxOrderAgeBlocks = 76_000, 275_000, 275_000, 750_200
	task.Params.Cleanup.TaskTerminalSummaryRetentionBlocks = 300_000
}

func (g mainnetGenesis) sections(cdc codec.JSONCodec) map[string]json.RawMessage {
	return map[string]json.RawMessage{
		hubtypes.ModuleName: cdc.MustMarshalJSON(g.hub), tasktypes.ModuleName: cdc.MustMarshalJSON(g.task),
		timelocktypes.ModuleName: cdc.MustMarshalJSON(g.timelock), custodytypes.ModuleName: cdc.MustMarshalJSON(g.custody),
		authtypes.ModuleName: cdc.MustMarshalJSON(g.auth), banktypes.ModuleName: cdc.MustMarshalJSON(g.bank), slashingtypes.ModuleName: cdc.MustMarshalJSON(g.slashing),
		govtypes.ModuleName: cdc.MustMarshalJSON(g.gov), issuancetypes.ModuleName: cdc.MustMarshalJSON(g.issuance),
		shieldtypes.ModuleName: cdc.MustMarshalJSON(g.shield),
	}
}

// A mainnet starts with the rule for material the Worker commits to and with the rechecks
// it needs. Without the rechecks it does not.
func TestMainnetNeedsTheRecheckOfUnpaidOrders(t *testing.T) {
	cdc := newTestApp(t).appCodec
	check := func(change func(*tasktypes.VerificationParamsV1)) error {
		g := newMainnetGenesis()
		change(&g.task.Params.Verification)
		raw, err := json.Marshal(g.sections(cdc))
		require.NoError(t, err)
		return CheckMainnetGenesis(cdc, "trueopen-1", 1, raw)
	}
	require.NoError(t, check(func(*tasktypes.VerificationParamsV1) {}))
	require.ErrorContains(t, check(func(v *tasktypes.VerificationParamsV1) { v.RecheckUnpaidOrders = 0 }), "recheck_unpaid_orders")
	require.ErrorContains(t, check(func(v *tasktypes.VerificationParamsV1) { v.MustAuditOrders = 0 }), "must_audit_orders")
	require.ErrorContains(t, check(func(v *tasktypes.VerificationParamsV1) { v.MaterialLockRule = tasktypes.MaterialLockRuleBuilder }), "material_lock_rule")
}

func TestMainnetGenesisNodesKeepTheMaterialOfUnsampledOrders(t *testing.T) {
	const (
		none     = hubtypes.ServiceRoleLockV1_SERVICE_ROLE_LOCK_V1_UNSPECIFIED
		worker   = hubtypes.ServiceRoleLockV1_SERVICE_ROLE_LOCK_V1_WORKER
		verifier = hubtypes.ServiceRoleLockV1_SERVICE_ROLE_LOCK_V1_VERIFIER
	)
	add := func(hub *hubtypes.GenesisState, operator string, role hubtypes.ServiceRoleLockV1, material string) {
		// Every node has another endpoint first, whose version does not count.
		endpoints := []hubtypes.ServiceEndpointV1{{EndpointKind: hubtypes.ServiceEndpointKind_SERVICE_ENDPOINT_KIND_HEALTH_HTTPS, ProtocolVersion: "v1"}}
		if material != "" {
			endpoints = append(endpoints, hubtypes.ServiceEndpointV1{EndpointKind: hubtypes.ServiceEndpointKind_SERVICE_ENDPOINT_KIND_WORKER_MATERIAL, ProtocolVersion: material})
		}
		hub.CortexNodes = append(hub.CortexNodes, hubtypes.CortexNodeState{OperatorAddress: operator})
		hub.ServiceBonds = append(hub.ServiceBonds, hubtypes.ServiceBondState{OperatorAddress: operator, RoleLock: role})
		hub.ServiceDescriptors = append(hub.ServiceDescriptors, hubtypes.ServiceDescriptorState{
			ParticipantType: shared.ParticipantType_PARTICIPANT_TYPE_CORTEX, OperatorAddress: operator, Endpoints: endpoints,
		})
	}
	require.NoError(t, checkMainnetMaterialEndpoints(hubtypes.GenesisState{}))
	for _, c := range []struct {
		role     hubtypes.ServiceRoleLockV1
		material string
		ok       bool
	}{
		{worker, "v2", true}, {worker, "v1", false}, {worker, "", false},
		{verifier, "v2", true}, {verifier, "v1", true}, {verifier, "", true},
		{none, "v2", true}, {none, "v1", false}, {none, "", true},
	} {
		var hub hubtypes.GenesisState
		add(&hub, "good", worker, "v2")
		add(&hub, "node", c.role, c.material)
		err := checkMainnetMaterialEndpoints(hub)
		if c.ok {
			require.NoError(t, err, "%s %q", c.role, c.material)
		} else {
			require.ErrorContains(t, err, "GPU node node needs a material endpoint with protocol_version v2", "%s %q", c.role, c.material)
		}
	}
	// A Worker without any descriptor, and a gateway, whose endpoints do not matter here.
	require.ErrorContains(t, checkMainnetMaterialEndpoints(hubtypes.GenesisState{
		CortexNodes:  []hubtypes.CortexNodeState{{OperatorAddress: "node"}},
		ServiceBonds: []hubtypes.ServiceBondState{{OperatorAddress: "node", RoleLock: worker}},
	}), "GPU node node needs a material endpoint")
	require.NoError(t, checkMainnetMaterialEndpoints(hubtypes.GenesisState{ServiceDescriptors: []hubtypes.ServiceDescriptorState{{
		ParticipantType: shared.ParticipantType_PARTICIPANT_TYPE_BUILDER, OperatorAddress: "gateway",
	}}}))
	// The endpoint of a gateway does not stand in for that of a GPU node with the same address.
	var both hubtypes.GenesisState
	add(&both, "node", worker, "")
	add(&both, "node", worker, "v2")
	both.ServiceDescriptors[1].ParticipantType = shared.ParticipantType_PARTICIPANT_TYPE_BUILDER
	require.ErrorContains(t, checkMainnetMaterialEndpoints(both), "GPU node node needs a material endpoint")

	// The check is part of that of the whole genesis.
	cdc := newTestApp(t).appCodec
	g := newMainnetGenesis()
	add(g.hub, "node", none, "v1")
	raw, err := json.Marshal(g.sections(cdc))
	require.NoError(t, err)
	require.ErrorContains(t, CheckMainnetGenesis(cdc, "trueopen-1", 1, raw), "GPU node node needs a material endpoint")
}

func TestCheckMainnetGenesisOfTheModules(t *testing.T) {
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
	require.NoError(t, check("trueopen-1", func(g *mainnetGenesis) {
		v := &g.task.Params.Verification
		v.MaterialPauseBlocks, v.MaterialPauseWindowBlocks, v.MaterialPauseMaxBlocks = 0, 0, 0
	}), "late material need not stop a Worker")
	for name := range newMainnetGenesis().sections(cdc) {
		if name != hubtypes.ModuleName {
			require.ErrorContains(t, check("trueopen-1", same, name), "has no "+name+" section")
		}
	}
	one := shared.NewAmount(1)
	require.NoError(t, check("trueopen-1", func(g *mainnetGenesis) {
		for i := range g.custody.Custodies {
			g.custody.Custodies[i].Limits.UnlimitedDaily = true
		}
	}), "the members need no daily limit")
	require.NoError(t, check("trueopen-1", func(g *mainnetGenesis) {
		g.custody.Totals, g.bank.Balances = nil, nil
	}), "a chain may start without any coin")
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
		"delay_seconds":                            func(g *mainnetGenesis) { g.timelock.Params.DelaySeconds = timelocktypes.MainnetMinDelaySeconds - 1 },
		"fee rule 5 needs the native token":        func(g *mainnetGenesis) { g.task.Params = g.task.Params.WithFeeRuleV5() },
		"model_revenue_bps must be 0, got 1 and 0": func(g *mainnetGenesis) { g.task.Params.Fee.RoutingFeeBps = 1 },
		"model_revenue_bps must be 0, got 0 and 1": func(g *mainnetGenesis) { g.task.Params.Fee.ModelRevenueBps = 1 },
		"timeout_fault_rule must be": func(g *mainnetGenesis) {
			v := &g.task.Params.Verification
			v.TimeoutFaultRule, v.MaterialPauseBlocks, v.MaterialPauseWindowBlocks, v.MaterialPauseMaxBlocks = 0, 0, 0, 0
		},
		"got 7199 and 1800":                     func(g *mainnetGenesis) { g.task.Params.Dispatch.DispatchChallengeWindowBlocks-- },
		"got 7200 and 1799":                     func(g *mainnetGenesis) { g.task.Params.Dispatch.DispatchChallengeResponseBlocks-- },
		"batch_settlement_period_blocks":        func(g *mainnetGenesis) { g.task.Params.Verification.BatchSettlementPeriodBlocks-- },
		"native_token_enabled must be false":    func(g *mainnetGenesis) { g.hub.Params.Phase0.NativeTokenEnabled = true },
		"with the economics group":              func(g *mainnetGenesis) { g.hub.Params.SchemaVersion, g.hub.Params.Economics = 3, nil },
		"worker_quota_period_value_bps_of_bond": func(g *mainnetGenesis) { g.hub.Params.Service.WorkerQuotaPeriodValueBpsOfBond = 1 },
		"infer_timeout_pause fields must be zero": func(g *mainnetGenesis) {
			v := &g.task.Params.Verification
			v.InferTimeoutPauseFree, v.InferTimeoutPauseWindowBlocks, v.InferTimeoutPauseBlocks = 2, 9_000, 1_500
		},
		"objective_fault_ladder_kinds must be 0": func(g *mainnetGenesis) { g.task.Params.Verification.ObjectiveFaultLadderKinds = 1 },
		"penalty_rules must be empty": func(g *mainnetGenesis) {
			g.task.PenaltyRules = &tasktypes.PenaltyRulesGenesisState{DayStartHeights: []tasktypes.DayStartHeightState{{Day: 1, Height: 1}}}
		},
		"fault_pauses must be empty": func(g *mainnetGenesis) {
			g.task.FaultPauses = &tasktypes.FaultPauseGenesisState{Pauses: []tasktypes.FaultPauseState{{}}}
		},
		"slash_fraction_double_sign": func(g *mainnetGenesis) {
			g.slashing.Params.SlashFractionDoubleSign = sdkmath.LegacyNewDecWithPrec(199, 3)
		},
		"tx_policy.params.rule_version":        func(g *mainnetGenesis) { g.hub.TxPolicy = nil },
		"min_distinct_vrf_proposers must be 2": func(g *mainnetGenesis) { g.task.Params.Verification.MinDistinctVrfProposers = 1 },
		"nobody checks an image":               func(g *mainnetGenesis) { g.task.Params.Verification.AnchorAuditMode = 1 },
		"shield_paused must be true":           func(g *mainnetGenesis) { g.shield.Params.ShieldPaused = false },
		"seconds must be at least 432000":      func(g *mainnetGenesis) { g.hub.Params.MaxEndBlockStepFailureSeconds = 0 },
		"fix it, got 431999":                   func(g *mainnetGenesis) { g.hub.Params.MaxEndBlockStepFailureSeconds-- },
		"business_denom must be uusdc":         func(g *mainnetGenesis) { g.hub.Params.Phase0.BusinessDenom = "uto1" },
		"the gas price must be 1/200, got 21/4": func(g *mainnetGenesis) {
			g.hub.TxPolicy.Params.MinGasPriceNumerator, g.hub.TxPolicy.Params.MinGasPriceDenominator = 21, 4
		},
		"bridge must be left as in a default genesis": func(g *mainnetGenesis) {
			g.hub.Bridge.Bootstrap.Mode = hubtypes.BridgeBootstrapModeV1_BRIDGE_BOOTSTRAP_MODE_V1_ARMED
		},
		"service address of a gateway": func(g *mainnetGenesis) {
			g.hub.Builders = []hubtypes.BuilderState{{CurrentServiceAddress: sdk.AccAddress(bytes.Repeat([]byte{7}, 20)).String()}}
		},
		"service address of a GPU node": func(g *mainnetGenesis) {
			g.hub.CortexNodes = []hubtypes.CortexNodeState{{CurrentServiceAddress: sdk.AccAddress(bytes.Repeat([]byte{7}, 20)).String()}}
		},
		"custody 1 holds 1uusdc":                                func(g *mainnetGenesis) { setCustody(g, 1, 1, false) },
		"custody 1 must have no hot operator":                   func(g *mainnetGenesis) { custodyOf(g, 1).Limits.HotOperatorAddress = oneKey },
		"custody 1 holds coins and must be allowed to TRANSFER": func(g *mainnetGenesis) { custodyOf(g, 1).AllowedActions = custodyOf(g, 1).AllowedActions[1:] },
		"custody 2 holds coins and must be allowed to TRANSFER": func(g *mainnetGenesis) { custodyOf(g, 2).AllowedActions = nil },
		"has paid before":                                       func(g *mainnetGenesis) { g.custody.Totals[0].Paid = one },
		"cheat_review_authority must be a custody":              func(g *mainnetGenesis) { g.task.Params.Verification.CheatReviewAuthority = "" },
		"has no custody proposals":                              func(g *mainnetGenesis) { g.custody.Proposals = []custodytypes.CustodyProposal{{Id: 1}} },
		"no used daily limits":                                  func(g *mainnetGenesis) { g.custody.DayUsages = []custodytypes.CustodyDayUsage{{CustodyId: 1}} },
		"cheat_review_authority must be a custody account of this genesis, got \"" + oneKey: func(g *mainnetGenesis) {
			g.task.Params.Verification.CheatReviewAuthority = oneKey
		},
		"must be allowed to CUSTODY_ACTION_KIND_REVIEW_PENALTIES": func(g *mainnetGenesis) {
			disallow(g, 3, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_REVIEW_PENALTIES)
		},
		"custody 3 must be allowed to CUSTODY_ACTION_KIND_RESOLVE_SETTLEMENT_REVIEW": func(g *mainnetGenesis) {
			disallow(g, 3, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_RESOLVE_SETTLEMENT_REVIEW)
		},
		"custody 3 must be allowed to CUSTODY_ACTION_KIND_RESOLVE_CONVICTION_REVIEW": func(g *mainnetGenesis) {
			disallow(g, 3, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_RESOLVE_CONVICTION_REVIEW)
		},
		"custody 3 must be allowed to CUSTODY_ACTION_KIND_DISMISS_FREEZE_CAUSE": func(g *mainnetGenesis) {
			disallow(g, 3, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_DISMISS_FREEZE_CAUSE)
		},
		"custody 2: threshold must be at least 3 for 5 members": func(g *mainnetGenesis) { custodyOf(g, 2).Threshold = 2 },
		"verification.cheat_review_authority: at least two custody accounts must be allowed to [CUSTODY_ACTION_KIND_REVIEW_PENALTIES CUSTODY_ACTION_KIND_RESOLVE_CONVICTION_REVIEW CUSTODY_ACTION_KIND_DISMISS_FREEZE_CAUSE CUSTODY_ACTION_KIND_RESOLVE_SETTLEMENT_REVIEW], got 1": func(g *mainnetGenesis) {
			disallow(g, 1, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_REVIEW_PENALTIES)
		},
		"timelock canceller_address: at least two custody accounts must be allowed to [CUSTODY_ACTION_KIND_CANCEL_TIMELOCKED CUSTODY_ACTION_KIND_VETO_EMERGENCY CUSTODY_ACTION_KIND_ACCEPT_CANCELLER], got 1": func(g *mainnetGenesis) {
			disallow(g, 2, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_CANCEL_TIMELOCKED)
		},
		"custody 3: an account needs at least 5 members": func(g *mainnetGenesis) {
			custodyOf(g, 3).MemberAddresses = custodyOf(g, 3).MemberAddresses[:4]
		},
		"v1_protocol_enabled must be true":                 func(g *mainnetGenesis) { g.task.Params.Verification.V1ProtocolEnabled = false },
		"task schema_version must be at least 3":           func(g *mainnetGenesis) { g.task.Params.SchemaVersion = 2 },
		"max_evidence_retention_blocks must be at least 2": func(g *mainnetGenesis) { g.task.Params.Evidence.MaxEvidenceRetentionBlocks-- },
		"material_lock_rule must be 1":                     func(g *mainnetGenesis) { g.task.Params.Verification.MaterialLockRule = 0 },
		"must be [500 2000 10000], got [500 1999":          func(g *mainnetGenesis) { g.task.Params.Verification.TransitionCheatSlashTier2Bps-- },
		"builder_fault_retention_blocks must be":           func(g *mainnetGenesis) { g.hub.Params.Builder.BuilderFaultRetentionBlocks-- },
		"cheat_rolling_window_blocks must be at least 777": func(g *mainnetGenesis) { g.task.Params.Verification.CheatRollingWindowBlocks-- },
		"a compensation needs 7200 blocks":                 func(g *mainnetGenesis) { g.task.Params.Dispatch.DispatchCompensationClaimWindowBlocks-- },
		"and 1800 to object":                               func(g *mainnetGenesis) { g.task.Params.Dispatch.DispatchCompensationRebuttalBlocks-- },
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
			g.hub.Params.Economics.TreasuryAnnualSpendCap = shared.NewAmount(0)
		},
		"the chain has no native token, but there are 1uto1": func(g *mainnetGenesis) {
			g.bank.Balances = append(g.bank.Balances, banktypes.Balance{Address: oneKey, Coins: sdk.NewCoins(sdk.NewInt64Coin(shared.NativeDenom, 1))})
		},
		"but there are 2uto1":                  func(g *mainnetGenesis) { g.bank.Supply = sdk.NewCoins(sdk.NewInt64Coin(shared.NativeDenom, 2)) },
		"slash_fraction_downtime":              func(g *mainnetGenesis) { g.slashing.Params.SlashFractionDowntime = sdkmath.LegacyNewDecWithPrec(1, 4) },
		"needs an account in the auth genesis": func(g *mainnetGenesis) { setAccounts(g, custodyOf(g, 1).MemberAddresses[:4]...) },
		"fee_bypass_type_urls must contain /custody.v1.MsgCustodyApprove": func(g *mainnetGenesis) {
			urls := g.hub.Params.Phase0.FeeBypassTypeUrls
			g.hub.Params.Phase0.FeeBypassTypeUrls = slices.DeleteFunc(slices.Clone(urls), func(url string) bool { return url == "/custody.v1.MsgCustodyApprove" })
		},
		": mint_limit must be set":       func(g *mainnetGenesis) { g.issuance.Params.MintLimit = shared.NewAmount(0) },
		": daily_mint_limit must be set": func(g *mainnetGenesis) { g.issuance.Params.DailyMintLimit = shared.NewAmount(0) },
		": mint_limit: amount":           func(g *mainnetGenesis) { g.issuance.Params.MintLimit = shared.Amount{} },
		": daily_mint_limit: amount":     func(g *mainnetGenesis) { g.issuance.Params.DailyMintLimit = shared.Amount{} },
		"custody 1 must exist and be allowed to CUSTODY_ACTION_KIND_MINT": func(g *mainnetGenesis) {
			disallow(g, 1, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_MINT)
		},
		"custody 1 must exist and be allowed to CUSTODY_ACTION_KIND_REMINT": func(g *mainnetGenesis) {
			disallow(g, 1, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_REMINT)
		},
		"custody 1 must exist and be allowed to CUSTODY_ACTION_KIND_RESUME_ISSUANCE": func(g *mainnetGenesis) {
			disallow(g, 1, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_RESUME_ISSUANCE)
		},
		"custody 1 must exist and be allowed to CUSTODY_ACTION_KIND_SET_ISSUANCE_PARAMS": func(g *mainnetGenesis) {
			disallow(g, 1, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_SET_ISSUANCE_PARAMS)
		},
		"a new chain has no proposals": func(g *mainnetGenesis) { g.gov.Proposals = []*govv1.Proposal{{Id: 1}} },
		": min_deposit must be": func(g *mainnetGenesis) {
			g.gov.Params.MinDeposit = sdk.NewCoins(sdk.NewInt64Coin(shared.NativeDenom, 1))
		},
		"expedited_min_deposit must be a": func(g *mainnetGenesis) {
			g.gov.Params.ExpeditedMinDeposit = sdk.NewCoins(sdk.NewInt64Coin(shared.NativeDenom, 1))
		},
		"turns expedited proposals off": func(g *mainnetGenesis) {
			g.gov.Params.ExpeditedMinDeposit = sdk.NewCoins(sdk.NewCoin(hubtypes.DefaultBusinessDenom, sdkmath.NewIntFromUint64(math.MaxUint64)))
		},
		"gov genesis of chain \"trueopen-1\": the parameters are missing": func(g *mainnetGenesis) { g.gov.Params.VotingPeriod = nil },
		"quorum must be":        func(g *mainnetGenesis) { g.gov.Params.Quorum = "0.333" },
		"voting_period must be": func(g *mainnetGenesis) { *g.gov.Params.VotingPeriod -= time.Second },
		"threshold must be":     func(g *mainnetGenesis) { g.gov.Params.Threshold = "0.499" },
	} {
		require.ErrorContains(t, check("trueopen-1", change), want)
		require.NoError(t, check("trueopen-testnet-1", change), "a chain without real value may do as it likes")
	}
	for name, change := range map[string]func([]hubtypes.WorkerBondFloorV1) []hubtypes.WorkerBondFloorV1{
		"no bond":     func([]hubtypes.WorkerBondFloorV1) []hubtypes.WorkerBondFloorV1 { return nil },
		"a tier less": func(f []hubtypes.WorkerBondFloorV1) []hubtypes.WorkerBondFloorV1 { return f[:4] },
		"a tier for nothing": func(f []hubtypes.WorkerBondFloorV1) []hubtypes.WorkerBondFloorV1 {
			f[1].MinBond = shared.NewAmount(0)
			return f
		},
		"the wrong tiers": func(f []hubtypes.WorkerBondFloorV1) []hubtypes.WorkerBondFloorV1 { f[4].ResourceTier = 4; return f },
	} {
		require.ErrorContains(t, check("trueopen-1", func(g *mainnetGenesis) {
			g.hub.Params.Service.WorkerBondFloorByTier = change(g.hub.Params.Service.WorkerBondFloorByTier)
		}), "service.worker_bond_floor_by_tier asks for no bond", name)
	}
	for _, name := range []string{"emission", "stakebook"} {
		sections := newMainnetGenesis().sections(cdc)
		sections[name] = json.RawMessage(`{}`)
		raw, err := json.Marshal(sections)
		require.NoError(t, err)
		require.ErrorContains(t, CheckMainnetGenesis(cdc, "trueopen-1", 1, raw), "has a section "+name)
	}
	for _, state := range []hlwarptypes.GenesisState{{Tokens: make([]hlwarptypes.HypToken, 1)}, {RemoteRouters: make([]hlwarptypes.GenesisRemoteRouterWrapper, 1)}} {
		sections := newMainnetGenesis().sections(cdc)
		sections[hlwarptypes.ModuleName] = cdc.MustMarshalJSON(&state)
		raw, err := json.Marshal(sections)
		require.NoError(t, err)
		require.ErrorContains(t, CheckMainnetGenesis(cdc, "trueopen-1", 1, raw), "warp genesis must have no tokens")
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
			g.bank.Balances[i].Coins = sdk.NewCoins(sdk.NewCoin(hubtypes.DefaultBusinessDenom, sdkmath.NewIntFromUint64(amount)))
		}
	}
	for i := range g.custody.Totals {
		if booked && g.custody.Totals[i].CustodyId == id {
			g.custody.Totals[i].Received = shared.NewAmount(amount)
		}
	}
}

// An export is restored without the checks of a new chain, but never with a fee
// rule this binary must not run.
func TestCheckMainnetGenesisHoldsAnExportToItsFeeRule(t *testing.T) {
	cdc := newTestApp(t).appCodec
	check := func(chainID string, change func(*mainnetGenesis)) error {
		genesis := newMainnetGenesis()
		genesis.hub.Params.Phase0.NativeTokenEnabled = true // refused on a new chain
		change(&genesis)
		raw, err := json.Marshal(genesis.sections(cdc))
		require.NoError(t, err)
		require.True(t, chainID != "trueopen-1" || SkipsMainnetGenesisCheck(chainID, 500, raw))
		return CheckMainnetGenesis(cdc, chainID, 500, raw)
	}
	rule5 := func(g *mainnetGenesis) { g.task.Params = g.task.Params.WithFeeRuleV5() }
	require.NoError(t, check("trueopen-1", func(*mainnetGenesis) {}))
	require.ErrorContains(t, check("trueopen-1", rule5), "fee rule 5 needs the native token")
	require.NoError(t, check("trueopen-testnet-1", rule5))
}

// disallow takes an action away from a custody account.
func disallow(g *mainnetGenesis, id uint64, action custodytypes.CustodyActionKind) {
	account := custodyOf(g, id)
	account.AllowedActions = slices.DeleteFunc(slices.Clone(account.AllowedActions), func(kind custodytypes.CustodyActionKind) bool { return kind == action })
}

// The test keys of the public testnet must not sign for anything on a mainnet.
func TestNoMainnetGenesisWithATestnetCustodyKey(t *testing.T) {
	cdc := newTestApp(t).appCodec
	keys := testnetCustodyAddresses()
	require.Len(t, keys, 15)
	for _, key := range keys {
		genesis := newMainnetGenesis()
		members := slices.Clone(genesis.custody.Custodies[0].MemberAddresses)
		members[0] = key
		slices.Sort(members)
		genesis.custody.Custodies[0].MemberAddresses = members
		raw, err := json.Marshal(genesis.sections(cdc))
		require.NoError(t, err)
		require.ErrorContains(t, CheckMainnetGenesis(cdc, "trueopen-1", 1, raw), "contains the development address "+key)
		require.NoError(t, CheckMainnetGenesis(cdc, "trueopen-testnet-2", 1, raw))
	}
}

// A mainnet starts with the rule on frozen pay whole or not at all, and without the rule no
// GPU node gets in without a bond.
func TestMainnetFreezeRuleIsWholeOrOff(t *testing.T) {
	cdc := newTestApp(t).appCodec
	waive := func(g *mainnetGenesis) {
		g.hub.Params.NoBond = &hubtypes.NoBondParamsV1{WaivedBond: shared.NewAmount(1_000_000_000)}
	}
	check := func(freeze bool, change func(*mainnetGenesis, *tasktypes.VerificationParamsV1)) error {
		g := newMainnetGenesis()
		if freeze {
			g.task.Params = MainnetFreezeParams(g.task.Params)
		}
		change(&g, &g.task.Params.Verification)
		raw, err := json.Marshal(g.sections(cdc))
		require.NoError(t, err)
		return CheckMainnetGenesis(cdc, "trueopen-1", 1, raw)
	}
	require.NoError(t, check(false, func(*mainnetGenesis, *tasktypes.VerificationParamsV1) {}))
	require.NoError(t, check(true, func(*mainnetGenesis, *tasktypes.VerificationParamsV1) {}))
	require.NoError(t, check(true, func(g *mainnetGenesis, _ *tasktypes.VerificationParamsV1) { waive(g) }))
	require.ErrorContains(t, check(false, func(g *mainnetGenesis, _ *tasktypes.VerificationParamsV1) { waive(g) }), "no_bond must be left out")
	require.ErrorContains(t, check(true, func(g *mainnetGenesis, v *tasktypes.VerificationParamsV1) { waive(g); v.CheatTombstoneAt = 2 }), "no_bond must be left out")
	for want, change := range map[string]func(*tasktypes.VerificationParamsV1){
		"freeze_min_seconds":                func(v *tasktypes.VerificationParamsV1) { v.FreezeMinSeconds-- },
		"freeze_max_seconds":                func(v *tasktypes.VerificationParamsV1) { v.FreezeMaxSeconds++ },
		"freeze_stop_dispatch_lead_seconds": func(v *tasktypes.VerificationParamsV1) { v.FreezeStopDispatchLeadSeconds-- },
		"freeze_block_gap_max_seconds":      func(v *tasktypes.VerificationParamsV1) { v.FreezeBlockGapMaxSeconds++ },
		"freeze_outage_credit_max_seconds":  func(v *tasktypes.VerificationParamsV1) { v.FreezeOutageCreditMaxSeconds-- },
		"settlement_review_seconds":         func(v *tasktypes.VerificationParamsV1) { v.SettlementReviewSeconds++ },
		"settlement_review_warning_seconds": func(v *tasktypes.VerificationParamsV1) {
			v.SettlementReviewWarningSeconds = v.SettlementReviewWarningSeconds[:1]
		},
		"withdraw_hold_max_blocks": func(v *tasktypes.VerificationParamsV1) { v.WithdrawHoldMaxBlocks-- },
		"penalty_lock_max_blocks":  func(v *tasktypes.VerificationParamsV1) { v.PenaltyLockMaxBlocks-- },
		"settlement_review_authority": func(v *tasktypes.VerificationParamsV1) {
			v.SettlementReviewAuthority = custodytypes.CustodyAddress(2).String()
		},
	} {
		require.ErrorContains(t, check(true, func(_ *mainnetGenesis, v *tasktypes.VerificationParamsV1) { change(v) }), want)
	}
}

// A mainnet pauses after every kind of repeated fault or after none, and never after orders
// that were not finished.
func TestMainnetFaultPausesAreWholeOrOff(t *testing.T) {
	params := MainnetTaskParams(tasktypes.DefaultTaskParams()).WithTimeoutFaultsRecorded()
	params.Verification.FaultPauseRules = tasktypes.RecommendedFaultPauseRules()
	require.NoError(t, params.Validate())
	require.NoError(t, checkMainnetTaskParams(params))
	infer := &tasktypes.FaultPauseRuleV1{Kind: tasktypes.FaultPauseKindV1_FAULT_PAUSE_KIND_V1_INFER_TIMEOUT, WindowBlocks: 1, BaseBlocks: 1, MaxBlocks: 1}
	for name, rules := range map[string][]*tasktypes.FaultPauseRuleV1{
		"one is missing":     params.Verification.FaultPauseRules[1:],
		"unfinished orders":  append([]*tasktypes.FaultPauseRuleV1{infer}, params.Verification.FaultPauseRules...),
		"instead of another": append([]*tasktypes.FaultPauseRuleV1{infer}, params.Verification.FaultPauseRules[1:]...),
	} {
		changed := params
		changed.Verification.FaultPauseRules = rules
		require.NoError(t, changed.Validate(), name)
		require.ErrorContains(t, checkMainnetTaskParams(changed), "fault_pause_rules", name)
	}
	params.Verification.FaultPauseRules = nil
	require.NoError(t, checkMainnetTaskParams(params))
}

// The times that the rules need are at least as long as the blocks they are given in at
// three blocks a second.
func TestMainnetWindowsAreNotTooShort(t *testing.T) {
	params := MainnetTaskParams(tasktypes.DefaultTaskParams()).WithTimeoutFaultsRecorded()
	require.NoError(t, params.Validate())
	require.NoError(t, checkMainnetTaskParams(params))
	require.NoError(t, MainnetFreezeParams(params).Validate())
	require.NoError(t, checkMainnetTaskParams(MainnetFreezeParams(params)))
	v := params.Verification
	require.Equal(t, []uint64{750_200, 275_000, 275_000, 76_000}, []uint64{v.RecheckMaxOrderAgeBlocks, v.RecheckHoldMaxBlocks, v.MaxAuditLifecycleBlocks, v.ReferenceWindowBlocks})
	require.Equal(t, uint64(300_000), params.Cleanup.TaskTerminalSummaryRetentionBlocks)
	// The wait for seats is part of the longest audit: the cap covers it, with the
	// commit window that material locked by the Worker adds.
	floor, ok := v.V1AuditLifecycleFloor()
	require.True(t, ok)
	require.LessOrEqual(t, floor+v.PrimaryCommitWindowBlocks, v.MaxAuditLifecycleBlocks)
	// The values before the wait was made longer do not hold it.
	short := params
	short.Verification.MaxAuditLifecycleBlocks = 200_000
	require.Error(t, short.Validate(), "a cap of 200,000 blocks is below the longest audit")
	short = params
	short.Cleanup.TaskTerminalSummaryRetentionBlocks = 259_200
	require.Error(t, short.Validate(), "a summary kept for 259,200 blocks is gone before the longest audit ends")
	short = params
	short.Verification.RecheckHoldMaxBlocks = 200_000
	require.Error(t, short.Validate(), "a recheck may hold an order for a whole audit")
	for name, field := range map[string]func(*tasktypes.TaskParamsV1) *uint64{
		"max_evidence_retention_blocks":     func(p *tasktypes.TaskParamsV1) *uint64 { return &p.Evidence.MaxEvidenceRetentionBlocks },
		"batch_publication_window_blocks":   func(p *tasktypes.TaskParamsV1) *uint64 { return &p.Verification.BatchPublicationWindowBlocks },
		"probe_refusal_window_blocks":       func(p *tasktypes.TaskParamsV1) *uint64 { return &p.Verification.ProbeRefusalWindowBlocks },
		"cheat_rolling_window_blocks":       func(p *tasktypes.TaskParamsV1) *uint64 { return &p.Verification.CheatRollingWindowBlocks },
		"gray_watch_blocks":                 func(p *tasktypes.TaskParamsV1) *uint64 { return &p.Verification.GrayWatchBlocks },
		"verifier_miss_window_blocks":       func(p *tasktypes.TaskParamsV1) *uint64 { return &p.Verification.VerifierMissWindowBlocks },
		"verifier_wrong_vote_window_blocks": func(p *tasktypes.TaskParamsV1) *uint64 { return &p.Verification.VerifierWrongVoteWindowBlocks },
		"reference_window_blocks":           func(p *tasktypes.TaskParamsV1) *uint64 { return &p.Verification.ReferenceWindowBlocks },
		"max_audit_lifecycle_blocks":        func(p *tasktypes.TaskParamsV1) *uint64 { return &p.Verification.MaxAuditLifecycleBlocks },
		"recheck_hold_max_blocks":           func(p *tasktypes.TaskParamsV1) *uint64 { return &p.Verification.RecheckHoldMaxBlocks },
		"recheck_max_order_age_blocks":      func(p *tasktypes.TaskParamsV1) *uint64 { return &p.Verification.RecheckMaxOrderAgeBlocks },
	} {
		changed := params
		*field(&changed)++
		require.NoError(t, checkMainnetTaskParams(changed), name)
		*field(&changed) -= 2
		require.ErrorContains(t, checkMainnetTaskParams(changed), name)
	}
}
