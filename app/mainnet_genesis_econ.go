package app

import (
	"encoding/json"
	"fmt"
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

	custodytypes "github.com/TrueOpen/node/x/custody/types"
	emissiontypes "github.com/TrueOpen/node/x/emission/types"
	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	stakebooktypes "github.com/TrueOpen/node/x/stakebook/types"
	tasktypes "github.com/TrueOpen/node/x/task/types"
	timelocktypes "github.com/TrueOpen/node/x/timelock/types"
)

// The parts of what a mainnet issues at genesis. The first three are held by custody
// accounts: the liquidity by liquidityCustodyID, the exchange's part by
// exchangeCustodyID, which alone may have a hot key.
const (
	mainnetGenesisLiquidity  = 630_000_000 * emissiontypes.UTO1PerTO1
	mainnetGenesisExchange   = 210_000_000 * emissiontypes.UTO1PerTO1
	mainnetGenesisFoundation = 420_000_000 * emissiontypes.UTO1PerTO1
	mainnetGenesisBootstrap  = 1_050_000_000 * emissiontypes.UTO1PerTO1
	mainnetGenesisTeam       = 840_000_000 * emissiontypes.UTO1PerTO1
	mainnetGenesisInvestors  = 630_000_000 * emissiontypes.UTO1PerTO1
	mainnetGenesisMint       = mainnetGenesisLiquidity + mainnetGenesisExchange + mainnetGenesisFoundation + mainnetGenesisBootstrap + mainnetGenesisTeam + mainnetGenesisInvestors
)

// mainnetMaxHotDailyLimit is the most the hot key of the exchange's account may take
// out in a day. It is a preset value.
const mainnetMaxHotDailyLimit = 10_500_000 * emissiontypes.UTO1PerTO1

// mainnetVestingTerms is how each vesting category is released.
var mainnetVestingTerms = map[emissiontypes.VestingCategory]struct {
	total         uint64
	cliff, linear uint32
}{
	emissiontypes.VestingCategory_VESTING_CATEGORY_TEAM:     {mainnetGenesisTeam, 12, 24},
	emissiontypes.VestingCategory_VESTING_CATEGORY_INVESTOR: {mainnetGenesisInvestors, 6, 24},
}

// What a proposal on a mainnet needs at least.
const mainnetMinVotingPeriod = 7 * 24 * time.Hour

var (
	mainnetMinQuorum    = sdkmath.LegacyMustNewDecFromStr("0.15")
	mainnetMinThreshold = sdkmath.LegacyMustNewDecFromStr("0.5")
)

// feeRule5Ready says whether orders on a chain with real value may earn emission.
// See docs/UPGRADING_economic_model.md for what has to be done first.
const feeRule5Ready = false

// checkMainnetEconomicGenesis is the part of CheckMainnetGenesis about the
// economic model and the parameters it relies on. Genesis import compares the
// vesting, bootstrap and stakebook accounts with their books, and
// ensureFreshNativeSupply the supply with the mint ledger.
func checkMainnetEconomicGenesis(cdc codec.JSONCodec, chainID string, modules map[string]json.RawMessage, hub hubtypes.GenesisState) error {
	var (
		timelock  timelocktypes.GenesisState
		task      tasktypes.GenesisState
		emission  emissiontypes.GenesisState
		stakebook stakebooktypes.GenesisState
		custody   custodytypes.GenesisState
		auth      authtypes.GenesisState
		bank      banktypes.GenesisState
		gov       govv1.GenesisState
		slashing  slashingtypes.GenesisState
	)
	for _, section := range []struct {
		name  string
		state codec.ProtoMarshaler
		check func() error
	}{
		{timelocktypes.ModuleName, &timelock, func() error { return timelock.ValidateMainnetGenesis() }},
		{tasktypes.ModuleName, &task, func() error { return checkMainnetTaskParams(task.Params) }},
		{hubtypes.ModuleName, nil, func() error { return checkMainnetHubParams(hub.Params) }},
		{hubtypes.ModuleName, nil, func() error { return checkMainnetTxPolicy(hub) }},
		{emissiontypes.ModuleName, &emission, func() error { return checkMainnetEmission(emission) }},
		{stakebooktypes.ModuleName, &stakebook, func() error { return checkMainnetStakebook(stakebook) }},
		{banktypes.ModuleName, &bank, nil},
		{authtypes.ModuleName, &auth, func() error { return checkMainnetNodeSigners(auth, hub) }},
		{custodytypes.ModuleName, &custody, func() error {
			if err := checkMainnetCustody(chainID, custody, bank); err != nil {
				return err
			}
			if err := checkMainnetSigners(custody, auth, hub.Params); err != nil {
				return err
			}
			return checkMainnetSeats(custody, timelock, task, stakebook, emission)
		}},
		{slashingtypes.ModuleName, &slashing, func() error { return checkMainnetSlashing(slashing.Params) }},
		{govtypes.ModuleName, &gov, func() error { return checkMainnetGovernance(gov) }},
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

func checkFeeRuleReady(params tasktypes.TaskParamsV1) error {
	if params.Fee.FeeRuleVersion == tasktypes.TaskFeeRuleVersionV5 && !feeRule5Ready {
		return fmt.Errorf("fee rule %d is not ready", tasktypes.TaskFeeRuleVersionV5)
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
	dispatch := params.Dispatch
	if dispatch.DispatchChallengeWindowBlocks < tasktypes.RecommendedDispatchChallengeWindowBlocks ||
		dispatch.DispatchChallengeResponseBlocks < tasktypes.RecommendedDispatchChallengeResponseBlocks {
		return fmt.Errorf("a dispatch must stay open to challenge for %d blocks and to an answer for %d, got %d and %d",
			tasktypes.RecommendedDispatchChallengeWindowBlocks, tasktypes.RecommendedDispatchChallengeResponseBlocks,
			dispatch.DispatchChallengeWindowBlocks, dispatch.DispatchChallengeResponseBlocks)
	}
	if params.Verification.BatchSettlementPeriodBlocks == 0 {
		return fmt.Errorf("verification.batch_settlement_period_blocks must be positive, or the orders of a GPU node have no quota")
	}
	return nil
}

func checkMainnetHubParams(params hubtypes.HubParamsV2) error {
	if !params.Phase0.NativeTokenEnabled {
		return fmt.Errorf("phase0.native_token_enabled must be true: it cannot be turned on later")
	}
	if !params.EconomicsEnabled() {
		return fmt.Errorf("schema_version must be at least %d, with the economics group", hubtypes.HubParamsSchemaVersionV4)
	}
	if params.Service.WorkerQuotaPeriodValueBpsOfBond == 0 {
		return fmt.Errorf("service.worker_quota_period_value_bps_of_bond must be positive, or the bond of a GPU node does not limit its orders")
	}
	return nil
}

// checkMainnetTxPolicy requires blocks that enforce a fee from the start, in the
// native token, and no transaction bound to go without one.
func checkMainnetTxPolicy(hub hubtypes.GenesisState) error {
	if hub.TxPolicy == nil || !hub.TxPolicy.Params.Enabled() {
		return fmt.Errorf("tx_policy.params.rule_version must be %d, or blocks take transactions without a fee", hubtypes.TxPolicyRuleVersionV1)
	}
	if denom := hub.Params.Phase0.BusinessDenom; denom != shared.NativeDenom {
		return fmt.Errorf("phase0.business_denom must be %s, the denom of the fees, got %q", shared.NativeDenom, denom)
	}
	if hub.Bridge.Bootstrap.Mode == hubtypes.BridgeBootstrapModeV1_BRIDGE_BOOTSTRAP_MODE_V1_ARMED {
		return fmt.Errorf("bridge.bootstrap must not be armed: the native token pays the first fee")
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

// checkMainnetEmission requires the whole genesis issue, split as decided, and no
// money owed from days that never were.
func checkMainnetEmission(emission emissiontypes.GenesisState) error {
	totals, err := emission.MintLedger.Totals()
	if err != nil {
		return err
	}
	if want := (emissiontypes.MintTotals{Genesis: mainnetGenesisMint}); totals != want {
		return fmt.Errorf("the chain must mint %d%s at genesis and nothing else, the ledger says %+v", want.Genesis, shared.NativeDenom, totals)
	}
	for i, entry := range append(emission.Whitelist[:len(emission.Whitelist):len(emission.Whitelist)], emission.PendingWhitelist...) {
		if err := entry.ValidateReference(); err != nil {
			return fmt.Errorf("whitelist entry %d: %w", i, err)
		}
	}
	granted := map[emissiontypes.VestingCategory]uint64{}
	for i, grant := range emission.VestingGrants {
		terms, released, err := grant.Schedule()
		if err != nil {
			return fmt.Errorf("vesting_grants[%d]: %w", i, err)
		}
		want := mainnetVestingTerms[grant.Category]
		if released != 0 || terms.CliffMonths != want.cliff || terms.LinearMonths != want.linear {
			return fmt.Errorf("vesting_grants[%d] of %s must start unreleased with %d cliff and %d linear months", i, grant.Category, want.cliff, want.linear)
		}
		sum, overflow := shared.CheckedAddUint64(granted[grant.Category], terms.Total)
		if overflow {
			return fmt.Errorf("the grants of %s add up to more than uint64", grant.Category)
		}
		granted[grant.Category] = sum
	}
	for _, category := range []emissiontypes.VestingCategory{
		emissiontypes.VestingCategory_VESTING_CATEGORY_TEAM, emissiontypes.VestingCategory_VESTING_CATEGORY_INVESTOR,
	} {
		if want := mainnetVestingTerms[category].total; granted[category] != want {
			return fmt.Errorf("the vesting grants of %s must add up to %d%s, got %d", category, want, shared.NativeDenom, granted[category])
		}
	}
	none := shared.NewAmount(0)
	if emission.ValidatorCashPool.Balance != none || emission.OverflowVault.Balance != none ||
		len(emission.ValidatorCashBalances)+len(emission.RewardBalances) != 0 {
		return fmt.Errorf("a new chain owes no rewards: the validator cash, the reward balances and the overflow vault must be empty")
	}
	return nil
}

func checkMainnetStakebook(stakebook stakebooktypes.GenesisState) error {
	none := shared.NewAmount(0)
	pool := stakebook.BootstrapPool
	if pool.Available != shared.NewAmount(mainnetGenesisBootstrap) || pool.Allocated != none || pool.Frozen != none {
		return fmt.Errorf("bootstrap_pool must have %d%s available and nothing allocated or frozen", uint64(mainnetGenesisBootstrap), shared.NativeDenom)
	}
	if stakebook.StakeVotingActive {
		return fmt.Errorf("stake_voting_active must be false: proposals are not counted by stake yet")
	}
	return nil
}

// checkMainnetCustody requires the custody accounts to hold the two parts of the
// liquidity, each in its own account, and the foundation's part, and their totals to say so. x/custody only reports a
// difference, because a running chain must not stop over one.
func checkMainnetCustody(chainID string, custody custodytypes.GenesisState, bank banktypes.GenesisState) error {
	if len(custody.Proposals)+len(custody.DayUsages) != 0 {
		return fmt.Errorf("a new chain has no custody proposals and no used daily limits")
	}
	balances := map[string]sdkmath.Int{}
	for _, balance := range bank.Balances {
		balances[balance.Address] = balance.Coins.AmountOf(shared.NativeDenom)
	}
	received := map[uint64]shared.Amount{}
	none := shared.NewAmount(0)
	for _, totals := range custody.Totals {
		if totals.Paid != none {
			return fmt.Errorf("custody %d has paid before the chain started", totals.CustodyId)
		}
		received[totals.CustodyId] = totals.Received
	}
	want := map[uint64]uint64{liquidityCustodyID: mainnetGenesisLiquidity, exchangeCustodyID: mainnetGenesisExchange}
	held := sdkmath.ZeroInt()
	for _, account := range custody.Custodies {
		if err := custodytypes.PresetRules().ValidateThreshold(chainID, account.Id, len(account.MemberAddresses), account.Threshold); err != nil {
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
			return fmt.Errorf("custody %d holds %s%s but its totals say %s", account.Id, balance, shared.NativeDenom, booked)
		}
		if amount, ok := want[account.Id]; ok {
			if !balance.Equal(sdkmath.NewIntFromUint64(amount)) {
				return fmt.Errorf("custody %d must hold %d%s of the liquidity, got %s", account.Id, amount, shared.NativeDenom, balance)
			}
			if account.Limits.UnlimitedDaily {
				return fmt.Errorf("custody %d holds liquidity and must have a daily limit", account.Id)
			}
			delete(want, account.Id)
		}
		// A stolen hot key costs a day's limit every day until the members stop it.
		if account.Id != exchangeCustodyID && account.Limits.HotOperatorAddress != "" {
			return fmt.Errorf("custody %d must have no hot operator: only custody %d supplies the exchange", account.Id, exchangeCustodyID)
		}
		if err := checkMainnetHotLimit(account.Limits); err != nil {
			return fmt.Errorf("custody %d: %w", account.Id, err)
		}
		// The allowed actions are fixed at genesis.
		if balance.IsPositive() && !slices.Contains(account.AllowedActions, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_TRANSFER) {
			return fmt.Errorf("custody %d holds tokens and must be allowed to TRANSFER", account.Id)
		}
		held = held.Add(balance)
	}
	if len(want) != 0 {
		return fmt.Errorf("custody %d and %d must exist: they hold the two parts of the liquidity", liquidityCustodyID, exchangeCustodyID)
	}
	if want := sdkmath.NewIntFromUint64(mainnetGenesisLiquidity + mainnetGenesisExchange + mainnetGenesisFoundation); !held.Equal(want) {
		return fmt.Errorf("the custody accounts must hold %s%s for liquidity and the foundation, got %s", want, shared.NativeDenom, held)
	}
	return nil
}

// checkMainnetHotLimit bounds what a stolen hot key can take in a day.
func checkMainnetHotLimit(limits custodytypes.CustodyLimits) error {
	if limits.HotOperatorAddress == "" {
		return nil
	}
	daily, err := shared.ParseAmount(limits.HotDailyLimit)
	if err != nil {
		return fmt.Errorf("hot_daily_limit: %w", err)
	}
	if daily == 0 || daily > mainnetMaxHotDailyLimit {
		return fmt.Errorf("hot_daily_limit must be in [1, %d]%s, got %d", uint64(mainnetMaxHotDailyLimit), shared.NativeDenom, daily)
	}
	return nil
}

// checkMainnetSeats requires a custody account, which acts only when several members
// agree, wherever one address holds a power over other people's money: a single key
// must not. The chain has no multisig keys, so nothing else can stand for several.
func checkMainnetSeats(custody custodytypes.GenesisState, timelock timelocktypes.GenesisState, task tasktypes.GenesisState, stakebook stakebooktypes.GenesisState, emission emissiontypes.GenesisState) error {
	type kind = custodytypes.CustodyActionKind
	type seat struct {
		name, address string
		needs         []kind
		// team is set for what belongs to the team, whose account may not have a lower
		// bound of its own.
		team bool
	}
	replaceable := []seat{
		{name: "verification.cheat_review_authority", address: task.Params.Verification.CheatReviewAuthority, needs: []kind{
			custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_REVIEW_PENALTIES,
		}},
		{name: "timelock canceller_address", address: timelock.Params.CancellerAddress, needs: []kind{
			custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_CANCEL_TIMELOCKED,
		}},
		{name: "bootstrap_operator_address", address: stakebook.Params.BootstrapOperatorAddress, needs: []kind{
			custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_ALLOCATE_BOOTSTRAP,
			custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_RECALL_BOOTSTRAP,
		}},
	}
	seats := slices.Clone(replaceable)
	for i, grant := range emission.VestingGrants {
		if grant.PendingBeneficiaryAddress != "" {
			return fmt.Errorf("vesting_grants[%d]: a new chain has no change of beneficiary under way", i)
		}
		seats = append(seats, seat{
			name: fmt.Sprintf("vesting_grants[%d].beneficiary_address", i), address: grant.BeneficiaryAddress,
			team: grant.Category == emissiontypes.VestingCategory_VESTING_CATEGORY_TEAM,
			needs: []kind{
				custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_CLAIM_VESTED,
				custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_TRANSFER,
			},
		})
	}
	for _, payee := range emission.BuilderPayees {
		if payee.PendingPayeeAddress != "" {
			return fmt.Errorf("the builder payee of %s: a new chain has no change of payee under way", payee.Category)
		}
		seats = append(seats, seat{
			name: fmt.Sprintf("the builder payee of %s", payee.Category), address: payee.PayeeAddress,
			team:  payee.Category == emissiontypes.BuilderCategory_BUILDER_CATEGORY_TEAM,
			needs: []kind{custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_TRANSFER},
		})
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
		if seat.team && custodytypes.PresetRules().HasOwnFloor(account.Id) {
			return fmt.Errorf("%s: custody %d is not for the team, whose account needs more members to agree", seat.name, account.Id)
		}
		for _, action := range seat.needs {
			if !slices.Contains(account.AllowedActions, action) {
				return fmt.Errorf("%s: custody %d must be allowed to %s", seat.name, account.Id, action)
			}
		}
	}
	// Governance may give these three only to another account that has the actions, and
	// the allowed actions are fixed at genesis. With a single one, lost or stolen keys
	// could never be replaced.
	for _, seat := range replaceable {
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

// checkMainnetSigners requires what the first transaction of a member needs while
// all tokens are in accounts without a key: an account, and a message without a fee.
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
			return fmt.Errorf("fee_bypass_type_urls must contain %s: the members have no tokens for a fee", url)
		}
	}
	return nil
}

func checkMainnetSlashing(params slashingtypes.Params) error {
	if params.SlashFractionDoubleSign.IsNil() || !params.SlashFractionDoubleSign.IsPositive() {
		return fmt.Errorf("slash_fraction_double_sign must be positive")
	}
	return nil
}

// checkMainnetGovernance refuses test values. An expedited proposal would have less
// than the full voting period, and x/gov has no switch for them, so their deposit
// must be more than all coins that can ever exist.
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
		if len(deposit.coins) != 1 || deposit.coins[0].Denom != shared.NativeDenom || !deposit.coins[0].Amount.IsPositive() {
			return fmt.Errorf("%s must be a positive amount of %s, got %s", deposit.name, shared.NativeDenom, deposit.coins)
		}
	}
	if most := sdkmath.NewIntFromUint64(emissiontypes.MaxSupply); params.ExpeditedMinDeposit[0].Amount.LTE(most) {
		return fmt.Errorf("expedited_min_deposit must be above %s%s, which turns expedited proposals off", most, shared.NativeDenom)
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
