package keeper

import (
	"context"
	"fmt"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/stakebook/types"
)

// importBootstrap refuses a book that does not add up, then stores it.
func (k Keeper) importBootstrap(ctx context.Context, gs types.GenesisState) error {
	if err := k.checkBootstrapBook(ctx, gs); err != nil {
		return err
	}
	return k.importRows(ctx, gs)
}

// EnsureBootstrapInvariant checks that the pool account holds exactly
// available + allocated + frozen, that allocated is the sum of the slots, and
// that every stake row repeats its slot. It reads the whole book.
func (k Keeper) EnsureBootstrapInvariant(ctx context.Context) error {
	gs := types.GenesisState{}
	if err := k.exportChannels(ctx, &gs); err != nil {
		return err
	}
	if err := k.exportBootstrap(ctx, &gs); err != nil {
		return err
	}
	if err := k.exportOperators(ctx, &gs); err != nil {
		return err
	}
	return k.checkBootstrapBook(ctx, gs)
}

func (k Keeper) checkBootstrapBook(ctx context.Context, gs types.GenesisState) error {
	bad := func(format string, args ...any) error {
		return types.ErrBootstrapBook.Wrapf(format, args...)
	}
	barred := make(map[string]bool, len(gs.Blacklist))
	for i, entry := range gs.Blacklist {
		if len(entry.KeyFingerprint) != 32 {
			return bad("blacklist[%d]: key_fingerprint must have 32 bytes", i)
		}
		barred[entry.Address] = true
	}
	for i, entry := range gs.BootstrapHistory {
		if entry.Sequence == 0 || entry.Sequence >= gs.NextHistorySequence {
			return bad("bootstrap_history[%d]: sequence must be in [1, next_history_sequence)", i)
		}
	}

	slots := make(map[string]uint64, len(gs.BootstrapSlots))
	name := func(address string, role types.StakeRole) string { return fmt.Sprintf("%s/%d", address, role) }
	byRole := make([]uint64, len(types.StakeRole_name))
	allocated := uint64(0)
	for i, slot := range gs.BootstrapSlots {
		amount, err := shared.ParseAmount(slot.Amount)
		if err != nil {
			return bad("bootstrap_slots[%d]: %v", i, err)
		}
		if !knownRole(slot.Role) || amount == 0 || slot.ExpiryDay == 0 ||
			slot.AllocationId == 0 || slot.AllocationId >= gs.NextAllocationId ||
			(slot.VerifiedCards != 0 && slot.Role != types.StakeRole_STAKE_ROLE_GPU) {
			return bad("bootstrap_slots[%d] is invalid", i)
		}
		if barred[slot.Address] {
			return bad("bootstrap_slots[%d]: %s is blacklisted", i, slot.Address)
		}
		if allocated, err = addUnits(allocated, amount); err != nil {
			return bad("bootstrap_slots: %v", err)
		}
		byRole[slot.Role] += amount
		slots[name(slot.Address, slot.Role)] = amount
	}

	pool := gs.BootstrapPool
	previous, frozenByRole := types.StakeRole_STAKE_ROLE_UNSPECIFIED, uint64(0)
	for _, usage := range pool.RoleUsage {
		amount, err := shared.ParseAmount(usage.Allocated)
		if err != nil {
			return bad("role_usage: %v", err)
		}
		frozen, err := shared.ParseAmount(usage.Frozen)
		if err != nil {
			return bad("role_usage: %v", err)
		}
		if frozenByRole, err = addUnits(frozenByRole, frozen); err != nil {
			return bad("role_usage: %v", err)
		}
		if !knownRole(usage.Role) || usage.Role <= previous || amount == 0 && frozen == 0 || amount != byRole[usage.Role] {
			return bad("role_usage of role %d does not match its slots", usage.Role)
		}
		byRole[usage.Role] = 0
		previous = usage.Role
	}
	for role, left := range byRole {
		if left != 0 {
			return bad("role %d has slots and no role_usage", role)
		}
	}
	booked, err := shared.ParseAmount(pool.Allocated)
	if err != nil {
		return bad("pool.allocated: %v", err)
	}
	if booked != allocated {
		return bad("the slots add up to %d, the pool says %d", allocated, booked)
	}
	if frozen, err := shared.ParseAmount(pool.Frozen); err != nil || frozen != frozenByRole {
		return bad("the roles froze %d, the pool says %s", frozenByRole, pool.Frozen.AtomicUnits)
	}
	total := allocated
	for _, part := range []shared.Amount{pool.Available, pool.Frozen} {
		units, err := shared.ParseAmount(part)
		if err != nil {
			return bad("pool: %v", err)
		}
		if total, err = addUnits(total, units); err != nil {
			return bad("pool: %v", err)
		}
	}
	balance := k.bankKeeper.GetBalance(ctx, k.authKeeper.GetModuleAddress(types.BootstrapPoolModuleName), shared.NativeDenom).Amount
	if !balance.IsUint64() || balance.Uint64() != total {
		return bad("the pool account holds %s, the pool says %d", balance, total)
	}

	// Every stake row repeats the amount of its slot.
	repeats := func(address string, role types.StakeRole, amount shared.Amount) error {
		units, err := shared.ParseAmount(amount)
		if err != nil {
			return bad("%s of role %d: %v", address, role, err)
		}
		if units != slots[name(address, role)] {
			return bad("%s of role %d repeats %d, its slot holds %d", address, role, units, slots[name(address, role)])
		}
		delete(slots, name(address, role))
		return nil
	}
	for _, row := range gs.ChannelStakes {
		if err := repeats(row.ChannelAddress, types.StakeRole_STAKE_ROLE_CHANNEL, row.Bootstrap); err != nil {
			return err
		}
	}
	for _, row := range gs.GatewayStakes {
		if err := repeats(row.GatewayAddress, types.StakeRole_STAKE_ROLE_GATEWAY, row.Bootstrap); err != nil {
			return err
		}
	}
	for _, row := range gs.ValidatorStakes {
		if err := repeats(row.ValidatorAddress, types.StakeRole_STAKE_ROLE_VALIDATOR, row.SelfBootstrap); err != nil {
			return err
		}
	}
	for i, slot := range gs.BootstrapSlots {
		if _, left := slots[name(slot.Address, slot.Role)]; left && slot.Role != types.StakeRole_STAKE_ROLE_GPU {
			return bad("bootstrap_slots[%d] has no stake row", i)
		}
	}
	return nil
}
