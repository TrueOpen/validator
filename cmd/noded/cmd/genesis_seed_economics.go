package cmd

import (
	"encoding/json"
	"fmt"
	"time"

	sdkmath "cosmossdk.io/math"
	"github.com/cosmos/cosmos-sdk/codec"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	"github.com/cosmos/gogoproto/proto"

	"github.com/TrueOpen/node/app"
	custodytypes "github.com/TrueOpen/node/x/custody/types"
	emissiontypes "github.com/TrueOpen/node/x/emission/types"
	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	stakebooktypes "github.com/TrueOpen/node/x/stakebook/types"
	tasktypes "github.com/TrueOpen/node/x/task/types"
	timelocktypes "github.com/TrueOpen/node/x/timelock/types"
)

// genesisSeedEconomics starts a chain with the native token and the economic model at
// the values of a mainnet. hub_params, task_params and the *_params below change single
// fields of them, and their amounts are not converted. Amounts named *_to1 are whole
// tokens, all others are uto1.
//
// Everything the seed gives to other accounts comes out of the foundation's part, so the
// supply is always the genesis issue. The first day of the emission is that of genesis_time,
// so genesis_time must have its final value before the seed is applied.
type genesisSeedEconomics struct {
	// Custodies are the accounts 1 to 5: liquidity, exchange, foundation, investors, team.
	Custodies []genesisSeedCustody `json:"custodies"`

	LiquidityTO1     uint64 `json:"liquidity_to1"`
	ExchangeTO1      uint64 `json:"exchange_to1"`
	BootstrapPoolTO1 uint64 `json:"bootstrap_pool_to1"`

	MaxOrderAmount      uint64 `json:"max_order_amount"`
	VotingPeriodSeconds uint64 `json:"voting_period_seconds"`
	MinDeposit          uint64 `json:"min_deposit"`

	// Whitelist are the models whose orders earn emission. They may be registered later:
	// the id of a model follows from the chain-id, its repository and its proposer.
	Whitelist []genesisSeedWhitelistEntry `json:"whitelist,omitempty"`

	EmissionParams  json.RawMessage `json:"emission_params,omitempty"`
	StakebookParams json.RawMessage `json:"stakebook_params,omitempty"`
	TimelockParams  json.RawMessage `json:"timelock_params,omitempty"`
}

type genesisSeedCustody struct {
	ID              uint64   `json:"id"`
	MemberAddresses []string `json:"member_addresses"`
	Threshold       uint32   `json:"threshold"`
}

type genesisSeedWhitelistEntry struct {
	Provider           string `json:"provider"`
	RepoID             string `json:"repo_id"`
	ProposerAddress    string `json:"proposer_address"`
	ProfileVersion     uint32 `json:"profile_version"`
	StandardSpecHash   string `json:"standard_spec_hash"`
	MinPoolStakeTO1    uint64 `json:"min_pool_stake_to1"`
	MinEntities        uint32 `json:"min_entities"`
	CapMultiplierBps   uint32 `json:"cap_multiplier_bps"`
	ReferenceUnitPrice uint64 `json:"reference_unit_price"`
	ReferenceQuantity  uint64 `json:"reference_quantity"`
}

func (e genesisSeedWhitelistEntry) entry(chainID string) (emissiontypes.WhitelistEntry, error) {
	proposer, err := sdk.AccAddressFromBech32(e.ProposerAddress)
	if err != nil {
		return emissiontypes.WhitelistEntry{}, fmt.Errorf("proposer_address: %w", err)
	}
	modelID, err := hubtypes.DeriveModelIDV1(chainID, e.Provider, e.RepoID, proposer)
	if err != nil {
		return emissiontypes.WhitelistEntry{}, err
	}
	spec, err := decodeGenesisSeedHash("standard_spec_hash", e.StandardSpecHash, false)
	if err != nil {
		return emissiontypes.WhitelistEntry{}, err
	}
	minStake, err := wholeTO1("min_pool_stake_to1", e.MinPoolStakeTO1)
	if err != nil {
		return emissiontypes.WhitelistEntry{}, err
	}
	entry := emissiontypes.WhitelistEntry{
		ModelId: modelID, ProfileVersion: e.ProfileVersion, StandardSpecHash: spec,
		MinPoolStake: shared.NewAmount(minStake), MinEntities: e.MinEntities, CapMultiplierBps: e.CapMultiplierBps,
		Status:             emissiontypes.WhitelistStatus_WHITELIST_STATUS_ACTIVE,
		ReferenceUnitPrice: shared.NewAmount(e.ReferenceUnitPrice), ReferenceQuantity: e.ReferenceQuantity,
	}
	if err := entry.Validate(); err != nil {
		return entry, err
	}
	return entry, entry.ValidateReference()
}

func wholeTO1(field string, amount uint64) (uint64, error) {
	units, overflow := shared.CheckedMulUint64(amount, emissiontypes.UTO1PerTO1)
	if overflow {
		return 0, fmt.Errorf("%s is more than there can be", field)
	}
	return units, nil
}

// prepareParams puts the values of a mainnet in force, before the overrides of the seed.
func (e genesisSeedEconomics) prepareParams(cdc codec.Codec, appState map[string]json.RawMessage, hub *hubtypes.GenesisState, task *tasktypes.GenesisState) error {
	if hub.Params.Phase0.NativeTokenEnabled {
		return fmt.Errorf("economics: the genesis file has the native token already")
	}
	if e.VotingPeriodSeconds == 0 || e.VotingPeriodSeconds > 60*24*60*60 || e.MinDeposit == 0 {
		return fmt.Errorf("economics: voting_period_seconds must be in [1, 60 days] and min_deposit positive")
	}
	var err error
	if hub.Params, err = app.NativeHubParams(hub.Params); err != nil {
		return fmt.Errorf("economics: hub params: %w", err)
	}
	hub.TxPolicy = &hubtypes.TxPolicyState{Version: 1, Params: hubtypes.RecommendedTxPolicyParams()}
	if task.Params, err = app.NativeTaskParams(task.Params); err != nil {
		return fmt.Errorf("economics: task params: %w", err)
	}
	var gov govv1.GenesisState
	if err := cdc.UnmarshalJSON(appState[govtypes.ModuleName], &gov); err != nil {
		return fmt.Errorf("decode gov genesis: %w", err)
	}
	if gov.Params == nil {
		return fmt.Errorf("gov genesis params are required")
	}
	app.NativeGovParams(gov.Params, time.Duration(e.VotingPeriodSeconds)*time.Second, e.MinDeposit)
	appState[govtypes.ModuleName], err = cdc.MarshalJSON(&gov)
	return err
}

// issue writes the sections of the economic modules and gives their accounts the coins
// no other account holds. It runs last, when the balances of the others are final.
func (e genesisSeedEconomics) issue(cdc codec.Codec, document, appState map[string]json.RawMessage, chainID string, auth *authtypes.GenesisState, bank *banktypes.GenesisState) error {
	allocation := app.NativeAllocation{Custodies: map[uint64]app.NativeCustodyMembers{}, MaxOrderAmount: e.MaxOrderAmount}
	if err := json.Unmarshal(document["genesis_time"], &allocation.Start); err != nil {
		return fmt.Errorf("decode genesis_time: %w", err)
	}
	members := map[string]struct{}{}
	for _, custody := range e.Custodies {
		if _, ok := allocation.Custodies[custody.ID]; ok {
			return fmt.Errorf("custody %d is listed twice", custody.ID)
		}
		allocation.Custodies[custody.ID] = app.NativeCustodyMembers{Members: custody.MemberAddresses, Threshold: custody.Threshold}
		for _, member := range custody.MemberAddresses {
			members[member] = struct{}{}
		}
	}
	for _, field := range []struct {
		name string
		to1  uint64
		out  *uint64
	}{
		{"liquidity_to1", e.LiquidityTO1, &allocation.Liquidity}, {"exchange_to1", e.ExchangeTO1, &allocation.Exchange},
		{"bootstrap_pool_to1", e.BootstrapPoolTO1, &allocation.BootstrapPool},
	} {
		var err error
		if *field.out, err = wholeTO1(field.name, field.to1); err != nil {
			return err
		}
	}
	others := bank.Supply.AmountOf(shared.NativeDenom)
	if !others.IsUint64() {
		return fmt.Errorf("the seed gives out %s%s, more than there can be", others, shared.NativeDenom)
	}
	allocation.Others = others.Uint64()

	native, err := app.NewNativeGenesis(allocation)
	if err != nil {
		return err
	}
	for i, listed := range e.Whitelist {
		entry, err := listed.entry(chainID)
		if err != nil {
			return fmt.Errorf("whitelist[%d]: %w", i, err)
		}
		native.Emission.Whitelist = append(native.Emission.Whitelist, entry)
	}
	for _, override := range []struct {
		name   string
		params proto.Message
		raw    json.RawMessage
	}{
		{"emission_params", &native.Emission.Params, e.EmissionParams},
		{"stakebook_params", &native.Stakebook.Params, e.StakebookParams},
		{"timelock_params", &native.Timelock.Params, e.TimelockParams},
	} {
		if len(override.raw) == 0 {
			continue
		}
		base, err := cdc.MarshalJSON(override.params)
		if err != nil {
			return fmt.Errorf("%s: %w", override.name, err)
		}
		merged, err := mergeGenesisParamsJSON(base, override.raw)
		if err != nil {
			return fmt.Errorf("merge %s: %w", override.name, err)
		}
		override.params.Reset()
		if err := cdc.UnmarshalJSON(merged, override.params); err != nil {
			return fmt.Errorf("decode %s: %w", override.name, err)
		}
	}

	// A member signs its first message without coins, but needs an account.
	if err := ensureGenesisAccountsFunded(auth, bank, members, shared.NativeDenom, 0); err != nil {
		return err
	}
	for name, amount := range native.ModuleCoins {
		addGenesisCoins(bank, authtypes.NewModuleAddress(name).String(), amount)
	}
	for id, amount := range native.CustodyCoins {
		addGenesisCoins(bank, custodytypes.CustodyAddress(id).String(), amount)
	}
	for _, section := range []struct {
		name  string
		state interface {
			proto.Message
			Validate() error
		}
	}{
		{emissiontypes.ModuleName, native.Emission}, {stakebooktypes.ModuleName, native.Stakebook},
		{custodytypes.ModuleName, native.Custody}, {timelocktypes.ModuleName, native.Timelock},
	} {
		if err := section.state.Validate(); err != nil {
			return fmt.Errorf("validate %s genesis: %w", section.name, err)
		}
		if appState[section.name], err = cdc.MarshalJSON(section.state); err != nil {
			return fmt.Errorf("encode %s genesis: %w", section.name, err)
		}
	}
	return nil
}

func addGenesisCoins(bank *banktypes.GenesisState, address string, amount uint64) {
	if amount == 0 {
		return
	}
	coins := sdk.NewCoins(sdk.NewCoin(shared.NativeDenom, sdkmath.NewIntFromUint64(amount)))
	bank.Supply = bank.Supply.Add(coins...)
	for i := range bank.Balances {
		if bank.Balances[i].Address == address {
			bank.Balances[i].Coins = bank.Balances[i].Coins.Add(coins...)
			return
		}
	}
	bank.Balances = append(bank.Balances, banktypes.Balance{Address: address, Coins: coins})
}
