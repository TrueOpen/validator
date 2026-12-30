package cmd

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/cosmos/cosmos-sdk/codec"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	"github.com/cosmos/gogoproto/proto"

	"github.com/TrueOpen/node/app"
	custodytypes "github.com/TrueOpen/node/x/custody/types"
	hubtypes "github.com/TrueOpen/node/x/hub/types"
	issuancetypes "github.com/TrueOpen/node/x/issuance/types"
	shieldtypes "github.com/TrueOpen/node/x/shield/types"
	tasktypes "github.com/TrueOpen/node/x/task/types"
	timelocktypes "github.com/TrueOpen/node/x/timelock/types"
)

// genesisSeedEconomics starts a chain at the values of a mainnet. hub_params, task_params,
// timelock_params and issuance_params change single fields of them. Without
// issuance_params no mint is allowed. All amounts are in uusdc.
type genesisSeedEconomics struct {
	// Custodies are the accounts 1 to 3: issuer, operations, foundation.
	Custodies []genesisSeedCustody `json:"custodies"`

	VotingPeriodSeconds uint64 `json:"voting_period_seconds"`
	MinDeposit          uint64 `json:"min_deposit"`

	TimelockParams json.RawMessage `json:"timelock_params,omitempty"`
	IssuanceParams json.RawMessage `json:"issuance_params,omitempty"`
}

type genesisSeedCustody struct {
	ID              uint64   `json:"id"`
	MemberAddresses []string `json:"member_addresses"`
	Threshold       uint32   `json:"threshold"`
}

// prepareParams puts the values of a mainnet in force, before the overrides of the seed.
func (e genesisSeedEconomics) prepareParams(cdc codec.Codec, appState map[string]json.RawMessage, hub *hubtypes.GenesisState, task *tasktypes.GenesisState) error {
	if hub.Params.EconomicsEnabled() {
		return fmt.Errorf("economics: the genesis file has these values already")
	}
	if e.VotingPeriodSeconds == 0 || e.VotingPeriodSeconds > 60*24*60*60 || e.MinDeposit == 0 {
		return fmt.Errorf("economics: voting_period_seconds must be in [1, 60 days] and min_deposit positive")
	}
	hub.Params = app.MainnetHubParams(hub.Params)
	hub.TxPolicy = &hubtypes.TxPolicyState{Version: 1, Params: hubtypes.RecommendedTxPolicyParams()}
	task.Params = app.MainnetTaskParams(task.Params)
	var (
		gov govv1.GenesisState
		err error
	)
	if err := cdc.UnmarshalJSON(appState[govtypes.ModuleName], &gov); err != nil {
		return fmt.Errorf("decode gov genesis: %w", err)
	}
	if gov.Params == nil {
		return fmt.Errorf("gov genesis params are required")
	}
	app.MainnetGovParams(gov.Params, time.Duration(e.VotingPeriodSeconds)*time.Second, e.MinDeposit)
	if appState[govtypes.ModuleName], err = cdc.MarshalJSON(&gov); err != nil {
		return err
	}
	// The shielded pool opens by governance, once it has a circuit to withdraw with.
	var shield shieldtypes.GenesisState
	if err := cdc.UnmarshalJSON(appState[shieldtypes.ModuleName], &shield); err != nil {
		return fmt.Errorf("decode shield genesis: %w", err)
	}
	shield.Params.ShieldPaused = true
	appState[shieldtypes.ModuleName], err = cdc.MarshalJSON(&shield)
	return err
}

// addCustody writes the custody accounts and gives their members an account: a member
// signs its first message without coins.
func (e genesisSeedEconomics) addCustody(cdc codec.Codec, appState map[string]json.RawMessage, denom string, auth *authtypes.GenesisState, bank *banktypes.GenesisState) error {
	signers, members := map[uint64]app.CustodyMembers{}, map[string]struct{}{}
	for _, custody := range e.Custodies {
		if _, ok := signers[custody.ID]; ok {
			return fmt.Errorf("custody %d is listed twice", custody.ID)
		}
		signers[custody.ID] = app.CustodyMembers{Members: custody.MemberAddresses, Threshold: custody.Threshold}
		for _, member := range custody.MemberAddresses {
			members[member] = struct{}{}
		}
	}
	custody, timelock, err := app.NewCustodyGenesis(signers)
	if err != nil {
		return err
	}
	issuance := issuancetypes.DefaultGenesis()
	if err := overrideParams(cdc, "timelock_params", &timelock.Params, e.TimelockParams); err != nil {
		return err
	}
	if err := overrideParams(cdc, "issuance_params", &issuance.Params, e.IssuanceParams); err != nil {
		return err
	}
	if err := ensureGenesisAccountsFunded(auth, bank, members, denom, 0); err != nil {
		return err
	}
	for _, section := range []struct {
		name  string
		state interface {
			proto.Message
			Validate() error
		}
	}{{custodytypes.ModuleName, custody}, {issuancetypes.ModuleName, issuance}, {timelocktypes.ModuleName, timelock}} {
		if err := section.state.Validate(); err != nil {
			return fmt.Errorf("validate %s genesis: %w", section.name, err)
		}
		if appState[section.name], err = cdc.MarshalJSON(section.state); err != nil {
			return fmt.Errorf("encode %s genesis: %w", section.name, err)
		}
	}
	return nil
}

// overrideParams changes the fields of params that changes has.
func overrideParams(cdc codec.Codec, name string, params codec.ProtoMarshaler, changes json.RawMessage) error {
	if len(changes) == 0 {
		return nil
	}
	base, err := cdc.MarshalJSON(params)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	merged, err := mergeGenesisParamsJSON(base, changes)
	if err != nil {
		return fmt.Errorf("merge %s: %w", name, err)
	}
	params.Reset()
	if err := cdc.UnmarshalJSON(merged, params); err != nil {
		return fmt.Errorf("decode %s: %w", name, err)
	}
	return nil
}
