package app

import (
	"encoding/json"
	"fmt"

	"github.com/cosmos/cosmos-sdk/codec"
	sdk "github.com/cosmos/cosmos-sdk/types"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	genutiltypes "github.com/cosmos/cosmos-sdk/x/genutil/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"

	emissiontypes "github.com/TrueOpen/node/x/emission/types"
	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	stakebooktypes "github.com/TrueOpen/node/x/stakebook/types"
)

// A new mainnet may lend bootstrap funds in its genesis file, but only as the seats
// of its first gateways and validators: lending them after the start takes several
// days, because of bootstrap_daily_allocation_cap, and a gateway without its stake
// may not dispatch.
const (
	mainnetMaxSeats    = 7
	mainnetSeatAmount  = 30_000_000 * emissiontypes.UTO1PerTO1
	mainnetMaxSeatDays = 180
)

// checkMainnetBootstrap accepts a pool that has lent nothing, or exactly the seats
// the file lists. Genesis import checks that the slots, the usage of the roles, the
// stake rows and the pool account agree.
func checkMainnetBootstrap(cdc codec.JSONCodec, modules map[string]json.RawMessage, stakebook stakebooktypes.GenesisState, hub hubtypes.GenesisState, emission emissiontypes.GenesisState) error {
	none, pool := shared.NewAmount(0), stakebook.BootstrapPool
	if pool.Frozen != none || len(stakebook.Blacklist) != 0 {
		return fmt.Errorf("bootstrap_pool must have nothing frozen and nobody may be blacklisted")
	}
	if pool.AllocationDay != 0 || pool.AllocatedOnDay != none {
		return fmt.Errorf("bootstrap_pool must have lent nothing on a day: the seats of the genesis file do not count as that")
	}
	if len(stakebook.BootstrapSlots) == 0 {
		if pool.Allocated != none {
			return fmt.Errorf("bootstrap_pool has %s allocated and the file lists no seat", pool.Allocated.AtomicUnits)
		}
		return nil
	}
	if len(stakebook.BootstrapSlots) > mainnetMaxSeats {
		return fmt.Errorf("bootstrap_slots: at most %d seats, got %d", mainnetMaxSeats, len(stakebook.BootstrapSlots))
	}
	if want := shared.NewAmount(uint64(len(stakebook.BootstrapSlots)) * mainnetSeatAmount); pool.Allocated != want {
		return fmt.Errorf("bootstrap_pool must have %s allocated, the sum of the seats, got %s", want.AtomicUnits, pool.Allocated.AtomicUnits)
	}
	genesisDay := emission.Bucket.GenesisDay
	if genesisDay == 0 {
		return fmt.Errorf("bootstrap_slots: the emission bucket needs its genesis_day, from which the term of a seat is counted")
	}

	registered := map[stakebooktypes.StakeRole]map[string]bool{stakebooktypes.StakeRole_STAKE_ROLE_GATEWAY: {}}
	for _, gateway := range hub.Builders {
		registered[stakebooktypes.StakeRole_STAKE_ROLE_GATEWAY][gateway.BuilderAddress] = true
	}
	var err error
	if registered[stakebooktypes.StakeRole_STAKE_ROLE_VALIDATOR], err = genesisValidators(cdc, modules); err != nil {
		return err
	}
	type seat struct {
		address string
		role    stakebooktypes.StakeRole
	}
	floors := map[seat]shared.Amount{}
	for _, floor := range stakebook.OperatorFloors {
		floors[seat{floor.Address, floor.Role}] = floor.Amount
	}
	seen, used := map[seat]bool{}, map[stakebooktypes.StakeRole]uint64{}
	for i, slot := range stakebook.BootstrapSlots {
		this := seat{slot.Address, slot.Role}
		known, allowed := registered[slot.Role]
		switch {
		case !allowed:
			return fmt.Errorf("bootstrap_slots[%d]: only a gateway or a validator may have a seat, got %s", i, slot.Role)
		case slot.Amount != shared.NewAmount(mainnetSeatAmount):
			return fmt.Errorf("bootstrap_slots[%d]: a seat has exactly %d%s, got %s", i, uint64(mainnetSeatAmount), shared.NativeDenom, slot.Amount.AtomicUnits)
		case seen[this]:
			return fmt.Errorf("bootstrap_slots[%d]: %s has a seat already", i, slot.Address)
		case !known[slot.Address]:
			return fmt.Errorf("bootstrap_slots[%d]: %s is not registered as %s in this genesis", i, slot.Address, slot.Role)
		case slot.ExpiryDay <= genesisDay || slot.ExpiryDay > genesisDay+mainnetMaxSeatDays:
			return fmt.Errorf("bootstrap_slots[%d]: expiry_day must be within %d days after genesis_day %d, got %d", i, mainnetMaxSeatDays, genesisDay, slot.ExpiryDay)
		case floors[this] != slot.Amount:
			// Import adds no such row, and without it a higher threshold would reach the seat.
			return fmt.Errorf("bootstrap_slots[%d]: operator_floors needs a row of %s for %s", i, slot.Amount.AtomicUnits, slot.Address)
		}
		seen[this] = true
		used[slot.Role] += mainnetSeatAmount
	}
	for _, entry := range stakebook.Params.BootstrapRoleCaps {
		limit, err := shared.ParseAmount(entry.Cap)
		if err != nil {
			return fmt.Errorf("params.bootstrap_role_caps: %w", err)
		}
		if used[entry.Role] > limit {
			return fmt.Errorf("the seats of %s take %d of at most %d", entry.Role, used[entry.Role], limit)
		}
		delete(used, entry.Role)
	}
	for role := range used {
		return fmt.Errorf("params.bootstrap_role_caps has no row of %s, which has a seat", role)
	}
	return nil
}

// genesisValidators returns the account addresses of the validators a genesis file
// starts with: those x/staking lists and those a genesis transaction creates.
func genesisValidators(cdc codec.JSONCodec, modules map[string]json.RawMessage) (map[string]bool, error) {
	found := map[string]bool{}
	add := func(operator string) error {
		address, err := sdk.ValAddressFromBech32(operator)
		if err != nil {
			return fmt.Errorf("validator %q: %w", operator, err)
		}
		found[sdk.AccAddress(address).String()] = true
		return nil
	}
	if raw, ok := modules[stakingtypes.ModuleName]; ok {
		var staking stakingtypes.GenesisState
		if err := cdc.UnmarshalJSON(raw, &staking); err != nil {
			return nil, fmt.Errorf("decode staking genesis: %w", err)
		}
		for _, validator := range staking.Validators {
			if err := add(validator.OperatorAddress); err != nil {
				return nil, err
			}
		}
	}
	if raw, ok := modules[genutiltypes.ModuleName]; ok {
		var genutil genutiltypes.GenesisState
		if err := cdc.UnmarshalJSON(raw, &genutil); err != nil {
			return nil, fmt.Errorf("decode genutil genesis: %w", err)
		}
		for i, raw := range genutil.GenTxs {
			var tx txtypes.Tx
			if err := cdc.UnmarshalJSON(raw, &tx); err != nil {
				return nil, fmt.Errorf("decode gen_txs[%d]: %w", i, err)
			}
			for _, message := range tx.GetMsgs() {
				if create, ok := message.(*stakingtypes.MsgCreateValidator); ok {
					if err := add(create.ValidatorAddress); err != nil {
						return nil, err
					}
				}
			}
		}
	}
	return found, nil
}
