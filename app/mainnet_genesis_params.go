package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"time"

	sdkmath "cosmossdk.io/math"
	"github.com/cosmos/cosmos-sdk/codec"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	slashingtypes "github.com/cosmos/cosmos-sdk/x/slashing/types"

	hlwarptypes "github.com/bcp-innovations/hyperlane-cosmos/x/warp/types"

	custodytypes "github.com/TrueOpen/node/x/custody/types"
	hubtypes "github.com/TrueOpen/node/x/hub/types"
	issuancetypes "github.com/TrueOpen/node/x/issuance/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	shieldtypes "github.com/TrueOpen/node/x/shield/types"
	tasktypes "github.com/TrueOpen/node/x/task/types"
	timelocktypes "github.com/TrueOpen/node/x/timelock/types"
)

// mainnetMinVotingPeriod is the shortest vote on a mainnet.
const mainnetMinVotingPeriod = 7 * 24 * time.Hour

// mainnetVrfProposers is how many validators have to add to the seed of a draw.
const mainnetVrfProposers = uint32(2)

// mainnetWorkerTiers is the number of resource tiers a model may have.
const mainnetWorkerTiers = 5

const (
	// mainnetServiceUnbondingBlocks is fourteen days at three blocks a second, faster
	// than the chain has run.
	mainnetServiceUnbondingBlocks = uint64(3_628_800)
	// mainnetFaultRetentionBlocks keeps the faults of a gateway as long as those of a
	// GPU node.
	mainnetFaultRetentionBlocks = uint64(3_628_800)
	// mainnetMinSettlementBlocks is one day at two and a half blocks a second. It is how
	// often a node is paid; nothing depends on it lasting a day.
	mainnetMinSettlementBlocks = uint64(216_000)

	// The windows below are times that the rules need, at three blocks a second. A slower
	// chain has more time. A genesis may have more blocks, not fewer.
	//
	// mainnetDayBlocks is how long the orders of a batch stay open to a challenge, the
	// evidence of a finished order is kept and refused probes are counted.
	mainnetDayBlocks = uint64(259_200)
	// mainnetMonthBlocks is how long cheats, missed verifications and a Worker with a
	// suspicious audit are remembered: thirty days.
	mainnetMonthBlocks = uint64(7_776_000)
	// mainnetWrongVoteWindowBlocks is ninety days.
	mainnetWrongVoteWindowBlocks = uint64(23_328_000)
	// A reviewer can hold a penalty for seven days; one that a brake or a failure keeps from
	// its execution waits for thirty.
	mainnetWithdrawHoldBlocks = uint64(1_814_400)
	mainnetPenaltyLockBlocks  = mainnetMonthBlocks

	// mainnetReferenceWindowBlocks is how long a sampled order waits for free seats at
	// most: six hours, and more on a chain slower than three and a half blocks a second.
	//
	// mainnetAuditLifecycleBlocks is the longest an audit takes with that wait: the
	// worst path is 270,495 blocks. A recheck holds an order no longer than that.
	//
	// mainnetSummaryRetentionBlocks keeps the summary of a finished task longer than
	// any audit of it can last.
	mainnetAuditLifecycleBlocks   = uint64(275_000)
	mainnetReferenceWindowBlocks  = uint64(76_000)
	mainnetSummaryRetentionBlocks = uint64(300_000)
	// A GPU node has mainnetCompensationClaimBlocks to ask for the compensation of a
	// dispatch without a record, and the gateway mainnetCompensationRebuttalBlocks to
	// object: forty and ten minutes at three blocks a second.
	mainnetCompensationClaimBlocks    = uint64(7_200)
	mainnetCompensationRebuttalBlocks = uint64(1_800)
)

// mainnetCheatSlashBps is what a GPU node loses the first, the second and the third
// time it cheats.
var mainnetCheatSlashBps = [3]uint32{500, 2_000, 10_000}

var (
	// A proposal needs a yes from more than half of all validators as well, see
	// gov_majority.go.
	mainnetMinQuorum    = sdkmath.LegacyMustNewDecFromStr("0.334")
	mainnetMinThreshold = sdkmath.LegacyMustNewDecFromStr("0.5")
	// MainnetMinDoubleSignSlash is the least a validator that signs two blocks at one
	// height loses of its bond.
	MainnetMinDoubleSignSlash = sdkmath.LegacyMustNewDecFromStr("0.20")
)

// checkMainnetEconomicGenesis is the part of CheckMainnetGenesis about the parameters of
// the modules and about who may move money or decide penalties.
func checkMainnetEconomicGenesis(cdc codec.JSONCodec, chainID string, modules map[string]json.RawMessage, hub hubtypes.GenesisState) error {
	var (
		timelock timelocktypes.GenesisState
		task     tasktypes.GenesisState
		custody  custodytypes.GenesisState
		issuance issuancetypes.GenesisState
		auth     authtypes.GenesisState
		bank     banktypes.GenesisState
		gov      govv1.GenesisState
		slashing slashingtypes.GenesisState
		shield   shieldtypes.GenesisState
	)
	// Genesis import would skip a section without a module and say nothing.
	for _, name := range modulesLeftOut {
		if _, ok := modules[name]; ok {
			return fmt.Errorf("genesis of chain %q has a section %s, which this program has no module for", chainID, name)
		}
	}
	if err := checkMainnetNoWarpTokens(modules, cdc); err != nil {
		return err
	}
	for _, section := range []struct {
		name  string
		state codec.ProtoMarshaler
		check func() error
	}{
		{timelocktypes.ModuleName, &timelock, func() error { return timelock.ValidateMainnetGenesis() }},
		{tasktypes.ModuleName, &task, func() error {
			if task.PenaltyRules != nil && !task.PenaltyRules.IsEmpty() {
				return fmt.Errorf("a new chain has penalized nobody: penalty_rules must be empty")
			}
			if len(task.FaultPauses.GetPauses()) != 0 {
				return fmt.Errorf("a new chain has paused nobody: fault_pauses must be empty")
			}
			return checkMainnetTaskParams(task.Params)
		}},
		{hubtypes.ModuleName, nil, func() error { return checkMainnetHubParams(hub.Params) }},
		{hubtypes.ModuleName, nil, func() error { return checkMainnetNoBond(hub.Params, task.Params.Verification) }},
		{hubtypes.ModuleName, nil, func() error { return checkMainnetTxPolicy(hub) }},
		{hubtypes.ModuleName, nil, func() error { return checkMainnetMaterialEndpoints(hub) }},
		{banktypes.ModuleName, &bank, func() error { return checkMainnetSupply(bank) }},
		{authtypes.ModuleName, &auth, func() error { return checkMainnetNodeSigners(auth, hub) }},
		{custodytypes.ModuleName, &custody, func() error {
			if err := checkMainnetCustody(chainID, custody, bank); err != nil {
				return err
			}
			if err := checkMainnetSigners(custody, auth, hub.Params); err != nil {
				return err
			}
			return checkMainnetSeats(custody, timelock, task)
		}},
		{issuancetypes.ModuleName, &issuance, func() error { return checkMainnetIssuance(issuance.Params, custody) }},
		{slashingtypes.ModuleName, &slashing, func() error { return checkMainnetSlashing(slashing.Params) }},
		{govtypes.ModuleName, &gov, func() error { return checkMainnetGovernance(gov) }},
		{shieldtypes.ModuleName, &shield, func() error {
			if !shield.Params.ShieldPaused {
				return fmt.Errorf("shield_paused must be true: governance opens the shielded pool")
			}
			return nil
		}},
	} {
		if section.state != nil {
			raw, ok := modules[section.name]
			if !ok {
				return fmt.Errorf("genesis of chain %q has no %s section", chainID, section.name)
			}
			if err := cdc.UnmarshalJSON(raw, section.state); err != nil {
				return fmt.Errorf("decode %s genesis: %w", section.name, err)
			}
		}
		if section.check == nil {
			continue
		}
		if err := section.check(); err != nil {
			return fmt.Errorf("%s genesis of chain %q: %w", section.name, chainID, err)
		}
	}
	return nil
}

// modulesLeftOut are the modules of the source tree that are not in this program.
var modulesLeftOut = []string{"emission", "stakebook"}

func checkFeeRuleReady(params tasktypes.TaskParamsV1) error {
	if params.Fee.FeeRuleVersion == tasktypes.TaskFeeRuleVersionV5 {
		return fmt.Errorf("fee rule %d needs the native token", tasktypes.TaskFeeRuleVersionV5)
	}
	return nil
}

// checkMainnetSupply refuses the native token. The business denom may start at zero.
func checkMainnetSupply(bank banktypes.GenesisState) error {
	coins := bank.Supply
	for _, balance := range bank.Balances {
		coins = coins.Add(balance.Coins...)
	}
	if amount := coins.AmountOf(shared.NativeDenom); !amount.IsZero() {
		return fmt.Errorf("the chain has no native token, but there are %s%s", amount, shared.NativeDenom)
	}
	return nil
}

// checkExportedFeeRule refuses an export with a fee rule this binary must not run.
// No chain can have got there by itself: only an upgrade handler starts the rule.
func checkExportedFeeRule(cdc codec.JSONCodec, chainID string, modules map[string]json.RawMessage) error {
	raw, ok := modules[tasktypes.ModuleName]
	if !ok {
		return nil
	}
	var task tasktypes.GenesisState
	if err := cdc.UnmarshalJSON(raw, &task); err != nil {
		return fmt.Errorf("decode task genesis: %w", err)
	}
	if err := checkFeeRuleReady(task.Params); err != nil {
		return fmt.Errorf("exported genesis of chain %q: %w", chainID, err)
	}
	return nil
}

func checkMainnetTaskParams(params tasktypes.TaskParamsV1) error {
	if err := checkFeeRuleReady(params); err != nil {
		return err
	}
	// The network fee, maintenance_rate_bps, comes out of what a node earns and is the only
	// fee of the protocol. The other two would come on top of the price of an order.
	if fee := params.Fee; fee.RoutingFeeBps != 0 || fee.ModelRevenueBps != 0 {
		return fmt.Errorf("fee.routing_fee_bps and fee.model_revenue_bps must be 0, got %d and %d", fee.RoutingFeeBps, fee.ModelRevenueBps)
	}
	if params.SchemaVersion < tasktypes.TaskParamsSchemaVersionV3 {
		return fmt.Errorf("task schema_version must be at least %d, got %d", tasktypes.TaskParamsSchemaVersionV3, params.SchemaVersion)
	}
	if !params.Verification.V1ProtocolEnabled {
		return fmt.Errorf("verification.v1_protocol_enabled must be true")
	}
	dispatch := params.Dispatch
	if dispatch.DispatchChallengeWindowBlocks < tasktypes.RecommendedDispatchChallengeWindowBlocks ||
		dispatch.DispatchChallengeResponseBlocks < tasktypes.RecommendedDispatchChallengeResponseBlocks {
		return fmt.Errorf("a dispatch must stay open to challenge for %d blocks and to an answer for %d, got %d and %d",
			tasktypes.RecommendedDispatchChallengeWindowBlocks, tasktypes.RecommendedDispatchChallengeResponseBlocks,
			dispatch.DispatchChallengeWindowBlocks, dispatch.DispatchChallengeResponseBlocks)
	}
	if err := checkMainnetCompensation(dispatch); err != nil {
		return err
	}
	if period := params.Verification.BatchSettlementPeriodBlocks; period < mainnetMinSettlementBlocks {
		return fmt.Errorf("verification.batch_settlement_period_blocks must be at least %d, got %d", mainnetMinSettlementBlocks, period)
	}
	if v := params.Verification; v.InferTimeoutPauseFree != 0 || v.InferTimeoutPauseWindowBlocks != 0 || v.InferTimeoutPauseBlocks != 0 {
		return fmt.Errorf("the verification.infer_timeout_pause fields must be zero: governance sets them once acceptances attest the input")
	}
	if v := params.Verification; !v.TimeoutFaultsRecordedOnly() {
		return fmt.Errorf("verification.timeout_fault_rule must be %d, got %d", tasktypes.TimeoutFaultRuleRecord, v.TimeoutFaultRule)
	}
	if err := checkMainnetFaultPauses(params.Verification.FaultPauseRules); err != nil {
		return err
	}
	if kinds := params.Verification.ObjectiveFaultLadderKinds; kinds != 0 {
		return fmt.Errorf("verification.objective_fault_ladder_kinds must be 0, got %d", kinds)
	}
	if rule := params.Verification.MaterialLockRule; rule != tasktypes.MaterialLockRuleWorker {
		return fmt.Errorf("verification.material_lock_rule must be %d, got %d", tasktypes.MaterialLockRuleWorker, rule)
	}
	if !params.Verification.MustAuditOn() || !params.Verification.RecheckOn() {
		return fmt.Errorf("verification.must_audit_orders and verification.recheck_unpaid_orders must be set")
	}
	verification := params.Verification
	for _, window := range []struct {
		name        string
		blocks, min uint64
	}{
		{"evidence.max_evidence_retention_blocks", params.Evidence.MaxEvidenceRetentionBlocks, mainnetDayBlocks},
		{"verification.batch_publication_window_blocks", verification.BatchPublicationWindowBlocks, mainnetDayBlocks},
		{"verification.probe_refusal_window_blocks", verification.ProbeRefusalWindowBlocks, mainnetDayBlocks},
		{"verification.cheat_rolling_window_blocks", verification.CheatRollingWindowBlocks, mainnetMonthBlocks},
		{"verification.gray_watch_blocks", verification.GrayWatchBlocks, mainnetMonthBlocks},
		{"verification.verifier_miss_window_blocks", verification.VerifierMissWindowBlocks, mainnetMonthBlocks},
		{"verification.verifier_wrong_vote_window_blocks", verification.VerifierWrongVoteWindowBlocks, mainnetWrongVoteWindowBlocks},
		{"verification.reference_window_blocks", verification.ReferenceWindowBlocks, mainnetReferenceWindowBlocks},
		{"verification.max_audit_lifecycle_blocks", verification.MaxAuditLifecycleBlocks, mainnetAuditLifecycleBlocks},
		{"verification.recheck_hold_max_blocks", verification.RecheckHoldMaxBlocks, mainnetAuditLifecycleBlocks},
		{"verification.recheck_max_order_age_blocks", verification.RecheckMaxOrderAgeBlocks, mainnetMinSettlementBlocks + mainnetDayBlocks + mainnetAuditLifecycleBlocks},
		{"cleanup.task_terminal_summary_retention_blocks", params.Cleanup.TaskTerminalSummaryRetentionBlocks, mainnetSummaryRetentionBlocks},
	} {
		if window.blocks < window.min {
			return fmt.Errorf("%s must be at least %d, got %d", window.name, window.min, window.blocks)
		}
	}
	if err := checkMainnetFreeze(verification); err != nil {
		return err
	}
	if verification.MinDistinctVrfProposers != mainnetVrfProposers {
		return fmt.Errorf("verification.min_distinct_vrf_proposers must be %d, got %d", mainnetVrfProposers, verification.MinDistinctVrfProposers)
	}
	if verification.AnchorAuditMode != tasktypes.AnchorAuditModePanel {
		return fmt.Errorf("verification.anchor_audit_mode must be %d, or nobody checks an image, a video or speech", tasktypes.AnchorAuditModePanel)
	}
	tiers := [3]uint32{verification.TransitionCheatSlashTier1Bps, verification.TransitionCheatSlashTier2Bps, verification.TransitionCheatSlashTier3Bps}
	if tiers != mainnetCheatSlashBps {
		return fmt.Errorf("verification.transition_cheat_slash_tier1_bps to tier3 must be %v, got %v", mainnetCheatSlashBps, tiers)
	}
	return nil
}

// checkMainnetFreeze requires the times that MainnetFreezeParams sets when the rule that
// freezes and forfeits the pay of a Worker is on. A chain may also start without it, and
// turn it on with an upgrade (payFreezeUpgrade). Parts of the rule are no valid parameters.
func checkMainnetFreeze(v tasktypes.VerificationParamsV1) error {
	if !v.FreezeOn() {
		return nil
	}
	want := MainnetFreezeParams(tasktypes.TaskParamsV1{Verification: v}).Verification
	for _, field := range []struct {
		name      string
		got, want uint64
	}{
		{"freeze_min_seconds", v.FreezeMinSeconds, want.FreezeMinSeconds},
		{"freeze_max_seconds", v.FreezeMaxSeconds, want.FreezeMaxSeconds},
		{"freeze_stop_dispatch_lead_seconds", v.FreezeStopDispatchLeadSeconds, want.FreezeStopDispatchLeadSeconds},
		{"freeze_block_gap_max_seconds", v.FreezeBlockGapMaxSeconds, want.FreezeBlockGapMaxSeconds},
		{"freeze_outage_credit_max_seconds", v.FreezeOutageCreditMaxSeconds, want.FreezeOutageCreditMaxSeconds},
		{"settlement_review_seconds", v.SettlementReviewSeconds, want.SettlementReviewSeconds},
	} {
		if field.got != field.want {
			return fmt.Errorf("verification.%s must be %d, got %d", field.name, field.want, field.got)
		}
	}
	if !slices.Equal(v.SettlementReviewWarningSeconds, want.SettlementReviewWarningSeconds) {
		return fmt.Errorf("verification.settlement_review_warning_seconds must be %v, got %v", want.SettlementReviewWarningSeconds, v.SettlementReviewWarningSeconds)
	}
	if v.WithdrawHoldMaxBlocks < mainnetWithdrawHoldBlocks || v.PenaltyLockMaxBlocks < mainnetPenaltyLockBlocks {
		return fmt.Errorf("verification.withdraw_hold_max_blocks must be at least %d and penalty_lock_max_blocks %d, got %d and %d",
			mainnetWithdrawHoldBlocks, mainnetPenaltyLockBlocks, v.WithdrawHoldMaxBlocks, v.PenaltyLockMaxBlocks)
	}
	return nil
}

// checkMainnetFaultPauses requires a pause for every kind of repeated fault or for none, and
// never for an order that was not finished: the chain cannot tell yet whether it was the
// GPU node or the gateway that kept the answer.
func checkMainnetFaultPauses(rules []*tasktypes.FaultPauseRuleV1) error {
	if len(rules) == 0 {
		return nil
	}
	want := tasktypes.RecommendedFaultPauseRules()
	if !slices.EqualFunc(rules, want, func(a, b *tasktypes.FaultPauseRuleV1) bool { return a != nil && a.Kind == b.Kind }) {
		return fmt.Errorf("verification.fault_pause_rules must be empty or have the %d kinds from MISSED_VERIFICATION to PROBE_REFUSAL, without INFER_TIMEOUT", len(want))
	}
	return nil
}

// checkMainnetNoBond lets GPU nodes in without a bond only when their unpaid orders are
// frozen and taken instead, and the first cheat ends the node.
func checkMainnetNoBond(hub hubtypes.HubParamsV2, v tasktypes.VerificationParamsV1) error {
	if hub.NoBond != nil && (!v.FreezeOn() || v.CheatTombstoneAt != 1) {
		return fmt.Errorf("no_bond must be left out unless verification.freeze_rule is %d and cheat_tombstone_at 1", tasktypes.FreezeRuleHold)
	}
	return nil
}

// checkMainnetCompensation requires that a GPU node whose dispatch never got a record
// has the time to claim, and that every tier pays.
func checkMainnetCompensation(dispatch tasktypes.DispatchParamsV1) error {
	if dispatch.DispatchCompensationClaimWindowBlocks < mainnetCompensationClaimBlocks ||
		dispatch.DispatchCompensationRebuttalBlocks < mainnetCompensationRebuttalBlocks {
		return fmt.Errorf("a compensation needs %d blocks to claim and %d to object, got %d and %d", mainnetCompensationClaimBlocks, mainnetCompensationRebuttalBlocks,
			dispatch.DispatchCompensationClaimWindowBlocks, dispatch.DispatchCompensationRebuttalBlocks)
	}
	for tier := uint32(1); tier <= uint32(mainnetWorkerTiers); tier++ {
		paid := false
		for _, entry := range dispatch.PrefillCompensationByModelTier {
			amount, err := shared.ParseAmount(entry.Amount)
			paid = paid || err == nil && amount != 0 && entry.ResourceTier == tier
		}
		if !paid {
			return fmt.Errorf("dispatch.prefill_compensation_by_model_tier pays nothing for tier %d", tier)
		}
	}
	// A gateway below it cannot send records, so its account can always pay something.
	if least, err := shared.ParseAmount(dispatch.BuilderCompensationAccountMinBalance); err != nil || least == 0 {
		return fmt.Errorf("dispatch.builder_compensation_account_min_balance must be positive")
	}
	return nil
}

func checkMainnetHubParams(params hubtypes.HubParamsV2) error {
	if params.Phase0.NativeTokenEnabled {
		return fmt.Errorf("phase0.native_token_enabled must be false: this program has no native token")
	}
	if !params.EconomicsEnabled() {
		return fmt.Errorf("schema_version must be at least %d, with the economics group", hubtypes.HubParamsSchemaVersionV4)
	}
	if params.Service.WorkerQuotaPeriodValueBpsOfBond != 0 {
		return fmt.Errorf("service.worker_quota_period_value_bps_of_bond must be 0: a GPU node takes orders without a quota")
	}
	if most, err := shared.ParseAmount(params.Economics.TreasuryAnnualSpendCap); err != nil || most == 0 {
		return fmt.Errorf("economics.treasury_annual_spend_cap must be positive: zero sets no limit")
	}
	// Zero, the default, stops the chain after 100 failing blocks, less than a minute.
	if limit := params.MaxEndBlockStepFailureSeconds; limit < hubtypes.RecommendedMaxEndBlockStepFailureSeconds {
		return fmt.Errorf("max_end_block_step_failure_seconds must be at least %d, or a failing step stops the chain before anyone can fix it, got %d",
			hubtypes.RecommendedMaxEndBlockStepFailureSeconds, limit)
	}
	// Some rules still compare this one with their own windows, next to the time of
	// economics.service_unbonding_seconds, which the parameters themselves bound.
	if blocks := params.Service.ServiceUnbondingPeriodBlocks; blocks < mainnetServiceUnbondingBlocks {
		return fmt.Errorf("service.service_unbonding_period_blocks must be at least %d, got %d", mainnetServiceUnbondingBlocks, blocks)
	}
	if blocks := params.Builder.BuilderFaultRetentionBlocks; blocks != mainnetFaultRetentionBlocks {
		return fmt.Errorf("builder.builder_fault_retention_blocks must be %d, got %d", mainnetFaultRetentionBlocks, blocks)
	}
	for tier := uint32(1); tier <= mainnetWorkerTiers; tier++ {
		if !slices.ContainsFunc(params.Service.WorkerBondFloorByTier, func(floor hubtypes.WorkerBondFloorV1) bool {
			bond, err := shared.ParseAmount(floor.MinBond)
			return floor.ResourceTier == tier && err == nil && bond != 0
		}) {
			return fmt.Errorf("service.worker_bond_floor_by_tier asks for no bond in tier %d", tier)
		}
	}
	return nil
}

// checkMainnetTxPolicy requires blocks that enforce a fee from the start, in the
// business denom, and no bridge: only custody members may create that denom.
func checkMainnetTxPolicy(hub hubtypes.GenesisState) error {
	if hub.TxPolicy == nil || !hub.TxPolicy.Params.Enabled() {
		return fmt.Errorf("tx_policy.params.rule_version must be %d, or blocks take transactions without a fee", hubtypes.TxPolicyRuleVersionV1)
	}
	price, want := hub.TxPolicy.Params, hubtypes.RecommendedTxPolicyParams()
	if price.MinGasPriceNumerator != want.MinGasPriceNumerator || price.MinGasPriceDenominator != want.MinGasPriceDenominator {
		return fmt.Errorf("tx_policy.params: the gas price must be %d/%d, got %d/%d",
			want.MinGasPriceNumerator, want.MinGasPriceDenominator, price.MinGasPriceNumerator, price.MinGasPriceDenominator)
	}
	if denom := hub.Params.Phase0.BusinessDenom; denom != hubtypes.DefaultBusinessDenom {
		return fmt.Errorf("phase0.business_denom must be %s, the denom of the fees, got %q", hubtypes.DefaultBusinessDenom, denom)
	}
	if err := checkMainnetNoBridge(hub.Bridge); err != nil {
		return err
	}
	return nil
}

// checkMainnetNoBridge requires a hub that knows no route. A new mainnet has no bridge,
// and a coin that came over one would not be backed by what the members created.
func checkMainnetNoBridge(bridge hubtypes.BridgeGenesisV1) error {
	// In bytes, because a list that is absent and one that is empty are the same here.
	none := hubtypes.DefaultGenesis().Bridge
	got, err := bridge.Marshal()
	if err != nil {
		return err
	}
	want, err := none.Marshal()
	if err != nil {
		return err
	}
	if !bytes.Equal(got, want) {
		return fmt.Errorf("bridge must be left as in a default genesis: this chain has no bridge")
	}
	return nil
}

// checkMainnetNoWarpTokens requires the same of the module that would create the coins.
func checkMainnetNoWarpTokens(modules map[string]json.RawMessage, cdc codec.JSONCodec) error {
	raw, ok := modules[hlwarptypes.ModuleName]
	if !ok {
		return nil
	}
	var warp hlwarptypes.GenesisState
	if err := cdc.UnmarshalJSON(raw, &warp); err != nil {
		return fmt.Errorf("decode warp genesis: %w", err)
	}
	if len(warp.Tokens)+len(warp.RemoteRouters) != 0 {
		return fmt.Errorf("warp genesis must have no tokens and no remote routers: this chain has no bridge")
	}
	return nil
}

// mainnetMaterialProtocolVersion is the version of the material endpoint of a GPU node
// that keeps the material of the orders that were not sampled, until they are paid.
const mainnetMaterialProtocolVersion = "v2"

// checkMainnetMaterialEndpoints requires that the GPU nodes of the genesis which take orders
// keep the material of the orders that were not sampled. A recheck of such orders, which a
// mainnet always has, refunds those whose material is gone. Nodes that register after the
// start do not pass here.
func checkMainnetMaterialEndpoints(hub hubtypes.GenesisState) error {
	versions := map[string]string{}
	for _, descriptor := range hub.ServiceDescriptors {
		if descriptor.ParticipantType != shared.ParticipantType_PARTICIPANT_TYPE_CORTEX {
			continue
		}
		for _, endpoint := range descriptor.Endpoints {
			if endpoint.EndpointKind == hubtypes.ServiceEndpointKind_SERVICE_ENDPOINT_KIND_WORKER_MATERIAL {
				versions[descriptor.OperatorAddress] = endpoint.ProtocolVersion
			}
		}
	}
	roles := make(map[string]hubtypes.ServiceRoleLockV1, len(hub.ServiceBonds))
	for _, bond := range hub.ServiceBonds {
		roles[bond.OperatorAddress] = bond.RoleLock
	}
	for _, node := range hub.CortexNodes {
		role := roles[node.OperatorAddress]
		if role == hubtypes.ServiceRoleLockV1_SERVICE_ROLE_LOCK_V1_VERIFIER {
			continue
		}
		version, published := versions[node.OperatorAddress]
		if !published && role != hubtypes.ServiceRoleLockV1_SERVICE_ROLE_LOCK_V1_WORKER {
			// Let through on purpose: a node without a role may be going to verify only,
			// and a node takes no orders under this rule before it has the endpoint.
			continue
		}
		if version != mainnetMaterialProtocolVersion {
			return fmt.Errorf("GPU node %s needs a material endpoint with protocol_version %s, got %q",
				node.OperatorAddress, mainnetMaterialProtocolVersion, version)
		}
	}
	return nil
}

// checkMainnetNodeSigners requires an account for every gateway and GPU node, whose
// protocol messages need no fee. The chain cannot check a signature of an address that has none.
func checkMainnetNodeSigners(auth authtypes.GenesisState, hub hubtypes.GenesisState) error {
	accounts, err := authtypes.UnpackAccounts(auth.Accounts)
	if err != nil {
		return err
	}
	exists := make(map[string]bool, len(accounts))
	for _, account := range accounts {
		exists[account.GetAddress().String()] = true
	}
	need := func(who, address string) error {
		if address != "" && !exists[address] {
			return fmt.Errorf("%s %s has no account", who, address)
		}
		return nil
	}
	for _, builder := range hub.Builders {
		if err := need("the service address of a gateway", builder.CurrentServiceAddress); err != nil {
			return err
		}
	}
	for _, node := range hub.CortexNodes {
		if err := need("the service address of a GPU node", node.CurrentServiceAddress); err != nil {
			return err
		}
	}
	return nil
}

// checkMainnetCustody requires the totals of the accounts to say what they hold.
// x/custody only reports a difference, because a running chain must not stop over one.
func checkMainnetCustody(chainID string, custody custodytypes.GenesisState, bank banktypes.GenesisState) error {
	if len(custody.Proposals)+len(custody.DayUsages) != 0 {
		return fmt.Errorf("a new chain has no custody proposals and no used daily limits")
	}
	balances := map[string]sdkmath.Int{}
	for _, balance := range bank.Balances {
		balances[balance.Address] = balance.Coins.AmountOf(hubtypes.DefaultBusinessDenom)
	}
	received := map[uint64]shared.Amount{}
	none := shared.NewAmount(0)
	for _, totals := range custody.Totals {
		if totals.Paid != none {
			return fmt.Errorf("custody %d has paid before the chain started", totals.CustodyId)
		}
		received[totals.CustodyId] = totals.Received
	}
	for _, account := range custody.Custodies {
		if err := custodytypes.PresetRules().ValidateThreshold(chainID, len(account.MemberAddresses), account.Threshold); err != nil {
			return fmt.Errorf("custody %d: %w", account.Id, err)
		}
		if err := custodytypes.PresetRules().ValidateHotKey(chainID, account.Id, account.Limits); err != nil {
			return fmt.Errorf("custody %d: %w", account.Id, err)
		}
		booked, balance := sdkmath.ZeroInt(), sdkmath.ZeroInt()
		if amount, ok := received[account.Id]; ok {
			units, err := shared.ParseAmount(amount)
			if err != nil {
				return fmt.Errorf("custody %d: received: %w", account.Id, err)
			}
			booked = sdkmath.NewIntFromUint64(units)
		}
		if amount, ok := balances[account.Address]; ok {
			balance = amount
		}
		if !balance.Equal(booked) {
			return fmt.Errorf("custody %d holds %s%s but its totals say %s", account.Id, balance, hubtypes.DefaultBusinessDenom, booked)
		}
		// The allowed actions are fixed at genesis.
		if balance.IsPositive() && !slices.Contains(account.AllowedActions, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_TRANSFER) {
			return fmt.Errorf("custody %d holds coins and must be allowed to TRANSFER", account.Id)
		}
	}
	return nil
}

// checkMainnetSeats requires a custody account, which acts only when several members
// agree, wherever one address holds a power over other people's money: a single key
// must not. The chain has no multisig keys, so nothing else can stand for several. The
// account must also be able to give its place to another one, since what an account may
// do is fixed at genesis.
func checkMainnetSeats(custody custodytypes.GenesisState, timelock timelocktypes.GenesisState, task tasktypes.GenesisState) error {
	type kind = custodytypes.CustodyActionKind
	type seat struct {
		name, address string
		needs         []kind
	}
	seats := []seat{
		// Also without the freeze rule: the upgrade that turns it on gives this account the
		// settlement reviews as well.
		{name: "verification.cheat_review_authority", address: task.Params.Verification.CheatReviewAuthority,
			needs: append(slices.Clone(penaltyReviewActions), settlementReviewActions...)},
		{name: "timelock canceller_address", address: timelock.Params.CancellerAddress, needs: []kind{
			custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_CANCEL_TIMELOCKED,
			custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_VETO_EMERGENCY,
			custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_ACCEPT_CANCELLER,
		}},
	}
	if v := task.Params.Verification; v.FreezeOn() {
		seats = append(seats, seat{name: "verification.settlement_review_authority", address: v.SettlementReviewAuthority, needs: settlementReviewActions})
	}
	accounts := map[string]custodytypes.Custody{}
	for _, account := range custody.Custodies {
		accounts[account.Address] = account
	}
	for _, seat := range seats {
		account, ok := accounts[seat.address]
		if !ok {
			return fmt.Errorf("%s must be a custody account of this genesis, got %q", seat.name, seat.address)
		}
		for _, action := range seat.needs {
			if !slices.Contains(account.AllowedActions, action) {
				return fmt.Errorf("%s: custody %d must be allowed to %s", seat.name, account.Id, action)
			}
		}
	}
	// The number of the foundation's account is a constant of the emergency lane, and the
	// allowed actions are fixed at genesis.
	foundation := accounts[custodytypes.CustodyAddress(timelocktypes.EmergencyFoundationCustodyID).String()]
	for _, action := range []kind{
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_PROPOSE_EMERGENCY, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_WITHDRAW_EMERGENCY,
	} {
		if !slices.Contains(foundation.AllowedActions, action) {
			return fmt.Errorf("emergency upgrades: custody %d must exist and be allowed to %s", timelocktypes.EmergencyFoundationCustodyID, action)
		}
	}
	// Governance may give these two only to another account that has the actions, and
	// the allowed actions are fixed at genesis. With a single one, lost or stolen keys
	// could never be replaced.
	for _, seat := range seats {
		able := 0
		for _, account := range custody.Custodies {
			if !slices.ContainsFunc(seat.needs, func(action kind) bool { return !slices.Contains(account.AllowedActions, action) }) {
				able++
			}
		}
		if able < 2 {
			return fmt.Errorf("%s: at least two custody accounts must be allowed to %s, got %d", seat.name, seat.needs, able)
		}
	}
	return nil
}

// checkMainnetIssuance refuses a chain on which the limits of the mints were not decided,
// or whose issuer could not use all of x/issuance: the allowed actions are fixed at
// genesis. The amounts themselves still need a decision, so this program proposes none.
func checkMainnetIssuance(params issuancetypes.IssuanceParamsV1, custody custodytypes.GenesisState) error {
	for _, limit := range []struct {
		name   string
		amount shared.Amount
	}{{"mint_limit", params.MintLimit}, {"daily_mint_limit", params.DailyMintLimit}} {
		value, err := shared.ParseAmount(limit.amount)
		if err != nil {
			return fmt.Errorf("%s: %w", limit.name, err)
		}
		if value == 0 {
			return fmt.Errorf("%s must be set", limit.name)
		}
	}
	var issuer custodytypes.Custody
	for _, account := range custody.Custodies {
		if account.Id == custodytypes.IssuerCustodyID {
			issuer = account
		}
	}
	for _, action := range []custodytypes.CustodyActionKind{
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_MINT, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_REMINT,
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_RESUME_ISSUANCE, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_SET_ISSUANCE_PARAMS,
	} {
		if !slices.Contains(issuer.AllowedActions, action) {
			return fmt.Errorf("custody %d must exist and be allowed to %s", custodytypes.IssuerCustodyID, action)
		}
	}
	return nil
}

// checkMainnetSigners requires what the first transaction of a member needs while
// all coins are in accounts without a key: an account, and a message without a fee.
func checkMainnetSigners(custody custodytypes.GenesisState, auth authtypes.GenesisState, params hubtypes.HubParamsV2) error {
	accounts, err := authtypes.UnpackAccounts(auth.Accounts)
	if err != nil {
		return err
	}
	known := map[string]bool{}
	for _, account := range accounts {
		known[account.GetAddress().String()] = true
	}
	for _, account := range custody.Custodies {
		for _, signer := range append([]string{account.Limits.HotOperatorAddress}, account.MemberAddresses...) {
			if signer != "" && !known[signer] {
				return fmt.Errorf("custody %d: %s needs an account in the auth genesis", account.Id, signer)
			}
		}
	}
	for _, url := range hubtypes.CustodyFeeBypassTypeURLs {
		if !slices.Contains(params.Phase0.FeeBypassTypeUrls, url) {
			return fmt.Errorf("fee_bypass_type_urls must contain %s: the members have no coins for a fee", url)
		}
	}
	return nil
}

func checkMainnetSlashing(params slashingtypes.Params) error {
	if params.SlashFractionDoubleSign.IsNil() || params.SlashFractionDoubleSign.LT(MainnetMinDoubleSignSlash) {
		return fmt.Errorf("slash_fraction_double_sign must be at least %s, got %s", MainnetMinDoubleSignSlash, params.SlashFractionDoubleSign)
	}
	if params.SlashFractionDowntime.IsNil() || !params.SlashFractionDowntime.IsZero() {
		return fmt.Errorf("slash_fraction_downtime must be 0: a validator that is offline is jailed and loses no stake")
	}
	return nil
}

// checkMainnetGovernance refuses test values. An expedited proposal would have less
// than the full voting period, and x/gov has no switch for them, so their deposit
// must be more than anyone can hold: amounts of this chain fit in 64 bits.
func checkMainnetGovernance(gov govv1.GenesisState) error {
	params := gov.Params
	if params == nil || params.VotingPeriod == nil {
		return fmt.Errorf("the parameters are missing")
	}
	if len(gov.Proposals) != 0 {
		return fmt.Errorf("a new chain has no proposals: they would skip the checks made at submission")
	}
	for _, deposit := range []struct {
		name  string
		coins sdk.Coins
	}{{"min_deposit", params.MinDeposit}, {"expedited_min_deposit", params.ExpeditedMinDeposit}} {
		if len(deposit.coins) != 1 || deposit.coins[0].Denom != hubtypes.DefaultBusinessDenom || !deposit.coins[0].Amount.IsPositive() {
			return fmt.Errorf("%s must be a positive amount of %s, got %s", deposit.name, hubtypes.DefaultBusinessDenom, deposit.coins)
		}
	}
	if most := sdkmath.NewIntFromUint64(math.MaxUint64); params.ExpeditedMinDeposit[0].Amount.LTE(most) {
		return fmt.Errorf("expedited_min_deposit must be above %s%s, which turns expedited proposals off", most, hubtypes.DefaultBusinessDenom)
	}
	if *params.VotingPeriod < mainnetMinVotingPeriod {
		return fmt.Errorf("voting_period must be at least %s, got %s", mainnetMinVotingPeriod, *params.VotingPeriod)
	}
	for _, share := range []struct {
		name, value string
		least       sdkmath.LegacyDec
	}{{"quorum", params.Quorum, mainnetMinQuorum}, {"threshold", params.Threshold, mainnetMinThreshold}} {
		value, err := sdkmath.LegacyNewDecFromStr(share.value)
		if err != nil {
			return fmt.Errorf("%s: %w", share.name, err)
		}
		if value.LT(share.least) {
			return fmt.Errorf("%s must be at least %s, got %s", share.name, share.least, value)
		}
	}
	return nil
}
