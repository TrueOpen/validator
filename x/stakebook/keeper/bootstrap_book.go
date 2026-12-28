package keeper

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"math"
	"sort"

	"cosmossdk.io/collections"
	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/stakebook/types"
)

// Bootstrap funds never leave the pool account. A slot is a number that says how
// much of the pool stands behind one address in one role; every function here
// moves numbers, and only ReplaceBootstrap moves coins, none of them the pool's.

const (
	bootstrapDaySeconds = 86_400

	blacklistReasonExit = "permanent exit after a proven fault"
)

func knownRole(role types.StakeRole) bool {
	_, named := types.StakeRole_name[int32(role)]
	return named && role != types.StakeRole_STAKE_ROLE_UNSPECIFIED
}

// bootstrapDay is the UTC day of the block. A block without a time is on day 0.
func bootstrapDay(ctx context.Context) uint64 {
	seconds := sdk.UnwrapSDKContext(ctx).BlockTime().Unix()
	if seconds < 0 {
		return 0
	}
	return uint64(seconds) / bootstrapDaySeconds
}

func addUnits(a, b uint64) (uint64, error) {
	if a > math.MaxUint64-b {
		return 0, types.ErrBootstrapBook.Wrap("an amount overflows")
	}
	return a + b, nil
}

// moveUnits takes units off one amount and puts them on another.
func moveUnits(from, to *shared.Amount, units uint64) error {
	have, err := shared.ParseAmount(*from)
	if err != nil {
		return err
	}
	if have < units {
		return types.ErrBootstrapBook.Wrapf("cannot take %d out of %d", units, have)
	}
	got, err := shared.ParseAmount(*to)
	if err != nil {
		return err
	}
	if got, err = addUnits(got, units); err != nil {
		return err
	}
	*from, *to = shared.NewAmount(have-units), shared.NewAmount(got)
	return nil
}

// roleUsage returns what one role holds and what slashes of it have frozen.
func roleUsage(pool types.BootstrapPool, role types.StakeRole) (allocated, frozen uint64, err error) {
	for _, usage := range pool.RoleUsage {
		if usage.Role == role {
			if allocated, err = shared.ParseAmount(usage.Allocated); err != nil {
				return 0, 0, err
			}
			frozen, err = shared.ParseAmount(usage.Frozen)
			return allocated, frozen, err
		}
	}
	return 0, 0, nil
}

// setRoleUsage keeps the rows ascending by role and drops one that reaches zero.
func setRoleUsage(pool *types.BootstrapPool, role types.StakeRole, allocated, frozen uint64) {
	at := sort.Search(len(pool.RoleUsage), func(i int) bool { return pool.RoleUsage[i].Role >= role })
	rows := append([]types.BootstrapRoleUsage{}, pool.RoleUsage[:at]...)
	if allocated > 0 || frozen > 0 {
		rows = append(rows, types.BootstrapRoleUsage{Role: role, Allocated: shared.NewAmount(allocated), Frozen: shared.NewAmount(frozen)})
	}
	if at < len(pool.RoleUsage) && pool.RoleUsage[at].Role == role {
		at++
	}
	pool.RoleUsage = append(rows, pool.RoleUsage[at:]...)
}

// inBootstrapCache runs fn so that it either happens completely or not at all.
func inBootstrapCache(ctx context.Context, fn func(context.Context) error) error {
	cacheCtx, write := sdk.UnwrapSDKContext(ctx).CacheContext()
	if err := fn(cacheCtx); err != nil {
		return err
	}
	write()
	return nil
}

func (k Keeper) holderString(holder sdk.AccAddress) (string, error) {
	if len(holder) == 0 {
		return "", types.ErrBootstrapInput.Wrap("empty address")
	}
	return k.addressCodec.BytesToString(holder)
}

// slotOf returns the slot of one holder and role, and its amount. A holder
// without one has the amount 0.
func (k Keeper) slotOf(ctx context.Context, holder sdk.AccAddress, role uint32) (types.BootstrapSlot, uint64, error) {
	if role > math.MaxInt32 || !knownRole(types.StakeRole(role)) {
		return types.BootstrapSlot{}, 0, types.ErrBootstrapInput.Wrapf("unknown role %d", role)
	}
	address, err := k.holderString(holder)
	if err != nil {
		return types.BootstrapSlot{}, 0, err
	}
	slot, err := k.BootstrapSlots.Get(ctx, collections.Join(address, role))
	if errors.Is(err, collections.ErrNotFound) {
		return types.BootstrapSlot{Address: address, Role: types.StakeRole(role), Amount: shared.NewAmount(0)}, 0, nil
	}
	if err != nil {
		return types.BootstrapSlot{}, 0, err
	}
	amount, err := shared.ParseAmount(slot.Amount)
	return slot, amount, err
}

// writeSlot replaces a slot and its expiry row. A slot of 0 is removed.
func (k Keeper) writeSlot(ctx context.Context, old, next types.BootstrapSlot) error {
	key := collections.Join(next.Address, uint32(next.Role))
	if old.ExpiryDay != 0 {
		if err := k.BootstrapByExpiry.Remove(ctx, slotExpiryKey(old)); err != nil {
			return err
		}
	}
	if old.ExpiryDay != next.ExpiryDay || next.Amount == shared.NewAmount(0) {
		if err := k.BootstrapWaiting.Remove(ctx, key); err != nil {
			return err
		}
	}
	units, err := shared.ParseAmount(next.Amount)
	if err != nil {
		return err
	}
	if units == 0 {
		return k.BootstrapSlots.Remove(ctx, key)
	}
	if err := k.BootstrapSlots.Set(ctx, key, next); err != nil {
		return err
	}
	return k.BootstrapByExpiry.Set(ctx, slotExpiryKey(next))
}

// writeStakeRow copies the amount of a slot into the holder's stake row. A GPU
// node keeps its own stake in the hub and has no row here. An empty row stays:
// it may carry the commission a validator chose.
func (k Keeper) writeStakeRow(ctx context.Context, slot types.BootstrapSlot) error {
	zero := shared.NewAmount(0)
	switch slot.Role {
	case types.StakeRole_STAKE_ROLE_CHANNEL:
		amount, err := shared.ParseAmount(slot.Amount)
		if err != nil {
			return err
		}
		return k.setChannelBootstrap(ctx, slot.Address, amount)
	case types.StakeRole_STAKE_ROLE_GATEWAY:
		row, err := k.GatewayStakes.Get(ctx, slot.Address)
		if errors.Is(err, collections.ErrNotFound) {
			row, err = types.GatewayStake{GatewayAddress: slot.Address, Real: zero}, nil
		}
		if err != nil {
			return err
		}
		row.Bootstrap = slot.Amount
		return k.GatewayStakes.Set(ctx, slot.Address, row)
	case types.StakeRole_STAKE_ROLE_VALIDATOR:
		row, err := k.ValidatorStakes.Get(ctx, slot.Address)
		if errors.Is(err, collections.ErrNotFound) {
			params, paramsErr := k.Params.Get(ctx)
			if paramsErr != nil {
				return paramsErr
			}
			row, err = types.ValidatorStake{
				ValidatorAddress: slot.Address, SelfReal: zero, DelegatedTotal: zero, TotalShares: "0",
				CommissionBps: params.MinCommissionBps,
			}, nil
		}
		if err != nil {
			return err
		}
		row.SelfBootstrap = slot.Amount
		return k.ValidatorStakes.Set(ctx, slot.Address, row)
	}
	return nil
}

func (k Keeper) recordBootstrap(ctx context.Context, slot types.BootstrapSlot, action types.BootstrapActionKind, units uint64) error {
	sequence, err := k.NextHistorySequence.Get(ctx)
	if err != nil {
		return err
	}
	if err := k.NextHistorySequence.Set(ctx, sequence+1); err != nil {
		return err
	}
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	return k.BootstrapHistory.Set(ctx, sequence, types.BootstrapHistoryEntry{
		Sequence: sequence, Action: action, Address: slot.Address, Role: slot.Role,
		Amount: shared.NewAmount(units), SlotAfter: slot.Amount, AllocationId: slot.AllocationId,
		Height: uint64(max(sdkCtx.BlockHeight(), 0)), Time: uint64(max(sdkCtx.BlockTime().Unix(), 0)),
	})
}

// takeBootstrap lowers a slot that holds at least units. A slashed amount is
// frozen in the pool, everything else can be lent again.
func (k Keeper) takeBootstrap(ctx context.Context, slot types.BootstrapSlot, units uint64, action types.BootstrapActionKind) error {
	pool, err := k.BootstrapPool.Get(ctx)
	if err != nil {
		return err
	}
	to := &pool.Available
	if action == types.BootstrapActionKind_BOOTSTRAP_ACTION_KIND_SLASHED {
		to = &pool.Frozen
	}
	if err := moveUnits(&pool.Allocated, to, units); err != nil {
		return err
	}
	used, roleFrozen, err := roleUsage(pool, slot.Role)
	if err != nil {
		return err
	}
	held, err := shared.ParseAmount(slot.Amount)
	if err != nil {
		return err
	}
	if used < units || held < units {
		return types.ErrBootstrapBook.Wrapf("cannot take %d out of a slot of %d", units, held)
	}
	if action == types.BootstrapActionKind_BOOTSTRAP_ACTION_KIND_SLASHED {
		if roleFrozen, err = addUnits(roleFrozen, units); err != nil {
			return err
		}
	}
	setRoleUsage(&pool, slot.Role, used-units, roleFrozen)
	if err := k.BootstrapPool.Set(ctx, pool); err != nil {
		return err
	}
	next := slot
	next.Amount = shared.NewAmount(held - units)
	if err := k.writeSlot(ctx, slot, next); err != nil {
		return err
	}
	if err := k.writeStakeRow(ctx, next); err != nil {
		return err
	}
	if action != types.BootstrapActionKind_BOOTSTRAP_ACTION_KIND_REPLACED {
		if err := k.noteSlotFloor(ctx, next); err != nil {
			return err
		}
	}
	return k.recordBootstrap(ctx, next, action, units)
}

func (k Keeper) requireBootstrapOperator(ctx context.Context, operator sdk.AccAddress) (types.StakebookParamsV1, error) {
	params, err := k.Params.Get(ctx)
	if err != nil {
		return params, err
	}
	if params.BootstrapOperatorAddress == "" {
		return params, types.ErrBootstrapOperator.Wrap("no bootstrap operator is configured")
	}
	configured, err := k.addressCodec.StringToBytes(params.BootstrapOperatorAddress)
	if err != nil {
		return params, err
	}
	if len(operator) == 0 || !bytes.Equal(configured, operator) {
		return params, types.ErrBootstrapOperator
	}
	return params, nil
}

// AllocateBootstrapFor lends bootstrap funds; operator must be the configured one.
func (k Keeper) AllocateBootstrapFor(ctx context.Context, operator, holder sdk.AccAddress, role uint32, amount, expiryDay uint64, verifiedCards uint32) error {
	_, err := k.allocateBootstrap(ctx, operator, holder, role, amount, expiryDay, verifiedCards)
	return err
}

// allocateBootstrap adds amount to a slot and moves its expiry to expiryDay,
// which may never come earlier than it was. The allocation id stays the same
// for as long as the slot holds anything. verifiedCards is how many cards of a GPU
// node the operator verified; it scales what the address may hold, and zero leaves it
// as it is, unless the loan of a GPU node is extended: that needs a new verification.
func (k Keeper) allocateBootstrap(ctx context.Context, operator, holder sdk.AccAddress, role uint32, amount, expiryDay uint64, verifiedCards uint32) (types.BootstrapSlot, error) {
	none := types.BootstrapSlot{}
	if !k.Enabled(ctx) {
		return none, types.ErrDisabled
	}
	params, err := k.requireBootstrapOperator(ctx, operator)
	if err != nil {
		return none, err
	}
	old, held, err := k.slotOf(ctx, holder, role)
	if err != nil {
		return none, err
	}
	barred, err := k.isBarred(ctx, holder)
	if err != nil {
		return none, err
	}
	if barred {
		return none, types.ErrBlacklisted.Wrap(old.Address)
	}
	if err := k.requireRegistered(ctx, holder, types.StakeRole(role)); err != nil {
		return none, err
	}
	today := bootstrapDay(ctx)
	switch {
	case expiryDay <= today:
		return none, types.ErrBootstrapInput.Wrapf("expiry_day %d is not after today, %d", expiryDay, today)
	case expiryDay > today+types.MaxBootstrapTermDays:
		return none, types.ErrBootstrapInput.Wrapf("expiry_day %d is more than %d days after today, %d", expiryDay, types.MaxBootstrapTermDays, today)
	case expiryDay < old.ExpiryDay:
		return none, types.ErrBootstrapInput.Wrapf("the slot already runs until day %d", old.ExpiryDay)
	case amount == 0 && held == 0:
		return none, types.ErrBootstrapInput.Wrap("there is no slot to extend")
	case verifiedCards != 0 && old.Role != types.StakeRole_STAKE_ROLE_GPU:
		return none, types.ErrBootstrapInput.Wrap("only a GPU node has verified_cards")
	case verifiedCards == 0 && old.Role == types.StakeRole_STAKE_ROLE_GPU && held != 0 && expiryDay > old.ExpiryDay:
		return none, types.ErrBootstrapInput.Wrap("the loan of a GPU node is extended only with its verified_cards")
	case amount == 0 && expiryDay == old.ExpiryDay && (verifiedCards == 0 || verifiedCards == old.VerifiedCards):
		return none, types.ErrBootstrapInput.Wrap("the request changes nothing")
	}
	next := old
	next.ExpiryDay = expiryDay
	if verifiedCards != 0 {
		next.VerifiedCards = verifiedCards
	}
	addressCap, err := addressLimit(params, old.Role, next.VerifiedCards)
	if err != nil {
		return none, err
	}
	if next.VerifiedCards != old.VerifiedCards && addressCap != 0 && held > addressCap {
		return none, types.ErrBootstrapCap.Wrapf("the address holds %d of at most %d with %d cards", held, addressCap, next.VerifiedCards)
	}
	err = inBootstrapCache(ctx, func(ctx context.Context) error {
		if amount > 0 {
			units, err := k.lendFromPool(ctx, params, old.Role, held, amount, today, addressCap)
			if err != nil {
				return err
			}
			next.Amount = shared.NewAmount(units)
		}
		if held == 0 {
			id, err := k.NextAllocationID.Get(ctx)
			if err != nil {
				return err
			}
			next.AllocationId = id
			if err := k.NextAllocationID.Set(ctx, id+1); err != nil {
				return err
			}
		}
		if err := k.writeSlot(ctx, old, next); err != nil {
			return err
		}
		if err := k.writeStakeRow(ctx, next); err != nil {
			return err
		}
		if err := k.noteSlotFloor(ctx, next); err != nil {
			return err
		}
		if err := k.recordBootstrap(ctx, next, types.BootstrapActionKind_BOOTSTRAP_ACTION_KIND_ALLOCATED, amount); err != nil {
			return err
		}
		if err := k.tellHub(ctx, holder, next.Role); err != nil {
			return err
		}
		return sdk.UnwrapSDKContext(ctx).EventManager().EmitTypedEvent(&types.EventBootstrapAllocated{
			AllocationId: next.AllocationId, Address: next.Address, Role: next.Role, Amount: shared.NewAmount(amount), ExpiryDay: expiryDay,
			VerifiedCards: next.VerifiedCards,
		})
	})
	if err != nil {
		return none, err
	}
	return next, nil
}

// addressLimit is the most one address may hold in the role, or zero when only the cap
// of the role applies. A GPU node may hold per_address_cap for each verified card, up to
// per_cluster_cap; without the latter it counts as one card.
func addressLimit(params types.StakebookParamsV1, role types.StakeRole, cards uint32) (uint64, error) {
	for _, entry := range params.BootstrapRoleCaps {
		if entry.Role != role {
			continue
		}
		one, err := shared.ParseAmount(entry.PerAddressCap)
		if err != nil || role != types.StakeRole_STAKE_ROLE_GPU || cards <= 1 {
			return one, err
		}
		cluster, err := entry.ClusterCap()
		if err != nil || cluster == 0 {
			return one, err
		}
		return min(shared.SaturatingMulUint64(one, uint64(cards)), cluster), nil
	}
	return 0, nil
}

// lendFromPool checks every limit, addressCap for the address among them, books amount as allocated and returns what
// the slot holds afterwards. A role without a cap gets nothing. An amount that
// comes back does not give the daily allowance back.
func (k Keeper) lendFromPool(ctx context.Context, params types.StakebookParamsV1, role types.StakeRole, held, amount, today, addressCap uint64) (uint64, error) {
	pool, err := k.BootstrapPool.Get(ctx)
	if err != nil {
		return 0, err
	}
	var roleCap uint64
	for _, entry := range params.BootstrapRoleCaps {
		if entry.Role == role {
			if roleCap, err = shared.ParseAmount(entry.Cap); err != nil {
				return 0, err
			}
		}
	}
	dayCap, err := shared.ParseAmount(params.BootstrapDailyAllocationCap)
	if err != nil {
		return 0, err
	}
	available, err := shared.ParseAmount(pool.Available)
	if err != nil {
		return 0, err
	}
	used, frozen, err := roleUsage(pool, role)
	if err != nil {
		return 0, err
	}
	lentToday := uint64(0)
	if pool.AllocationDay == today {
		if lentToday, err = shared.ParseAmount(pool.AllocatedOnDay); err != nil {
			return 0, err
		}
	}
	if amount > available {
		return 0, types.ErrBootstrapCap.Wrapf("the pool has %d left", available)
	}
	if used, err = addUnits(used, amount); err != nil {
		return 0, err
	}
	if held, err = addUnits(held, amount); err != nil {
		return 0, err
	}
	if lentToday, err = addUnits(lentToday, amount); err != nil {
		return 0, err
	}
	// What slashes froze is lost to the role: a role whose nodes cheat cannot
	// drain the whole pool, one replacement after the other.
	counted := used
	if !params.FrozenReleasesRoleCap {
		if counted, err = addUnits(used, frozen); err != nil {
			return 0, err
		}
	}
	switch {
	case counted > roleCap:
		return 0, types.ErrBootstrapCap.Wrapf("role %d would use %d of at most %d", role, counted, roleCap)
	case addressCap != 0 && held > addressCap:
		return 0, types.ErrBootstrapCap.Wrapf("the address would hold %d of at most %d", held, addressCap)
	case lentToday > dayCap:
		return 0, types.ErrBootstrapCap.Wrapf("%d would be lent today, at most %d", lentToday, dayCap)
	}
	if err := moveUnits(&pool.Available, &pool.Allocated, amount); err != nil {
		return 0, err
	}
	setRoleUsage(&pool, role, used, frozen)
	pool.AllocationDay, pool.AllocatedOnDay = today, shared.NewAmount(lentToday)
	return held, k.BootstrapPool.Set(ctx, pool)
}

// RecallBootstrapFor takes bootstrap funds back; operator must be the configured
// one. Success does not mean that coins are back in the pool: see recallBootstrap.
func (k Keeper) RecallBootstrapFor(ctx context.Context, operator, holder sdk.AccAddress, role uint32, amount uint64) error {
	_, err := k.recallBootstrap(ctx, operator, holder, role, amount)
	return err
}

// recallBootstrap takes back up to amount and returns what the slot holds
// afterwards. It asks for at most what is there, because rewards may have shrunk
// the slot since the operator looked.
//
// Funds that the unfinished work of the holder still needs stay until that is
// done, as at an expiry. A recall of the whole slot then moves its expiry to
// today: it backs no new work from this moment on, and the sweep takes it back
// once the open work has run out. A recall of a part is refused.
func (k Keeper) recallBootstrap(ctx context.Context, operator, holder sdk.AccAddress, role uint32, amount uint64) (uint64, error) {
	if !k.Enabled(ctx) {
		return 0, types.ErrDisabled
	}
	if _, err := k.requireBootstrapOperator(ctx, operator); err != nil {
		return 0, err
	}
	slot, held, err := k.slotOf(ctx, holder, role)
	if err != nil {
		return 0, err
	}
	if amount == 0 {
		return 0, types.ErrBootstrapInput.Wrap("amount must be positive")
	}
	if held == 0 {
		return 0, types.ErrBootstrapSlot.Wrap("the slot is empty")
	}
	inUse, err := k.bootstrapInUse(ctx, holder, slot.Address, slot.Role)
	if err != nil {
		return 0, err
	}
	if inUse {
		if amount < held {
			return 0, types.ErrBootstrapInUse.Wrapf("recall all %d to end the slot", held)
		}
		if slot.ExpiryDay <= bootstrapDay(ctx) {
			return 0, types.ErrBootstrapInUse.Wrap("the slot has already ended")
		}
		return held, inBootstrapCache(ctx, func(ctx context.Context) error { return k.endBootstrap(ctx, holder, slot) })
	}
	taken := min(amount, held)
	return held - taken, inBootstrapCache(ctx, func(ctx context.Context) error {
		if err := k.returnBootstrap(ctx, slot, taken, types.BootstrapActionKind_BOOTSTRAP_ACTION_KIND_RECALLED); err != nil {
			return err
		}
		return k.tellHub(ctx, holder, slot.Role)
	})
}

// endBootstrap makes today the last day of a slot that open work still needs. The
// history and the event show a recall of 0.
func (k Keeper) endBootstrap(ctx context.Context, holder sdk.AccAddress, slot types.BootstrapSlot) error {
	next := slot
	next.ExpiryDay = bootstrapDay(ctx)
	if err := k.writeSlot(ctx, slot, next); err != nil {
		return err
	}
	action := types.BootstrapActionKind_BOOTSTRAP_ACTION_KIND_RECALLED
	if err := k.recordBootstrap(ctx, next, action, 0); err != nil {
		return err
	}
	if err := sdk.UnwrapSDKContext(ctx).EventManager().EmitTypedEvent(&types.EventBootstrapRecalled{
		Address: slot.Address, Role: slot.Role, Amount: shared.NewAmount(0), Action: action,
	}); err != nil {
		return err
	}
	return k.markWaiting(ctx, holder, next)
}

// markWaiting tells the hub, once, that the expired slot of a node backs no new
// work although it is still there.
func (k Keeper) markWaiting(ctx context.Context, holder sdk.AccAddress, slot types.BootstrapSlot) error {
	if slot.Role != types.StakeRole_STAKE_ROLE_GPU {
		return nil
	}
	key := collections.Join(slot.Address, uint32(slot.Role))
	if told, err := k.BootstrapWaiting.Has(ctx, key); err != nil || told {
		return err
	}
	if err := k.BootstrapWaiting.Set(ctx, key); err != nil {
		return err
	}
	return k.tellHub(ctx, holder, slot.Role)
}

func (k Keeper) returnBootstrap(ctx context.Context, slot types.BootstrapSlot, units uint64, action types.BootstrapActionKind) error {
	if err := k.takeBootstrap(ctx, slot, units, action); err != nil {
		return err
	}
	return sdk.UnwrapSDKContext(ctx).EventManager().EmitTypedEvent(&types.EventBootstrapRecalled{
		Address: slot.Address, Role: slot.Role, Amount: shared.NewAmount(units), Action: action,
	})
}

func (k Keeper) serviceBondHub() (types.ServiceBondHub, error) {
	hub, ok := k.hubKeeper.(types.ServiceBondHub)
	if !ok {
		return nil, types.ErrNotImplemented.Wrap("the service bonds of the hub")
	}
	return hub, nil
}

// tellHub lets the hub follow a grant, a recall or an expiry. A slash and a
// replacement happen inside the hub's own update of the bond, or around one, and
// are not reported.
func (k Keeper) tellHub(ctx context.Context, holder sdk.AccAddress, role types.StakeRole) error {
	if role != types.StakeRole_STAKE_ROLE_GPU {
		return nil
	}
	hub, err := k.serviceBondHub()
	if err != nil {
		return err
	}
	return hub.OnBootstrapChanged(ctx, holder)
}

// bootstrapInUse reports whether taking a slot back now would pull the backing
// from under work the holder has already accepted. Only GPU nodes and gateways
// have such work. When nobody can answer, the slot stays.
//
// A holder whose own stake is enough to go on without the slot does not need it,
// however much work it has open. Anyone else gets no new work once the slot has
// expired, so the work that holds the slot runs out. Without the first rule a
// node that always has an order would keep its loan for ever.
func (k Keeper) bootstrapInUse(ctx context.Context, holder sdk.AccAddress, address string, role types.StakeRole) (bool, error) {
	switch role {
	case types.StakeRole_STAKE_ROLE_GPU:
		hub, err := k.serviceBondHub()
		if err != nil {
			return false, err
		}
		if cover, ok := k.hubKeeper.(types.ServiceBondCover); ok {
			if covered, err := cover.RealBondCoversDuties(ctx, holder); err != nil || covered {
				return false, err
			}
		}
		return hub.HasOpenServiceDuties(ctx, holder)
	case types.StakeRole_STAKE_ROLE_GATEWAY:
		row, err := k.GatewayStakes.Get(ctx, address)
		if err != nil {
			return false, err
		}
		own, err := shared.ParseAmount(row.Real)
		if err != nil {
			return false, err
		}
		if enough, err := k.meetsThreshold(ctx, address, role, own, 0); err != nil || enough {
			return false, err
		}
		view, ok := k.hubKeeper.(types.GatewayOrderView)
		if !ok {
			return false, types.ErrNotImplemented.Wrap("open orders of a gateway")
		}
		return view.HasOpenGatewayOrders(ctx, holder, math.MaxUint64)
	}
	return false, nil
}

// ReplaceBootstrap turns up to amount of a matured reward of a UTC day, held by
// sourceModule, into the holder's own stake while the holder has bootstrap funds in the role.
// The same amount of bootstrap funds returns to the pool, so the total behind
// the holder does not change. It returns the part it used, 0 without a slot; an
// error means that nothing changed. The caller must confine an error to this one
// holder: the hub may refuse to credit a node whose bond has ended. day is the
// UTC day the reward was earned.
func (k Keeper) ReplaceBootstrap(ctx context.Context, day uint64, sourceModule string, holder sdk.AccAddress, role uint32, amount uint64) (uint64, error) {
	if !k.Enabled(ctx) {
		return 0, types.ErrDisabled
	}
	slot, held, err := k.slotOf(ctx, holder, role)
	if err != nil {
		return 0, err
	}
	used := min(amount, held)
	if used == 0 {
		return 0, nil
	}
	if slot.Role == types.StakeRole_STAKE_ROLE_CHANNEL {
		return 0, types.ErrBootstrapInput.Wrap("a channel earns no rewards")
	}
	err = inBootstrapCache(ctx, func(ctx context.Context) error {
		if slot.Role == types.StakeRole_STAKE_ROLE_GPU {
			hub, err := k.serviceBondHub()
			if err != nil {
				return err
			}
			if err := k.replaceSlot(ctx, slot, used, true, day); err != nil {
				return err
			}
			return hub.CreditServiceBond(ctx, holder, used, sourceModule)
		}
		if err := k.bankKeeper.SendCoinsFromModuleToModule(ctx, sourceModule, types.ModuleName,
			sdk.NewCoins(sdk.NewCoin(shared.NativeDenom, sdkmath.NewIntFromUint64(used)))); err != nil {
			return err
		}
		if _, _, err := k.addOperatorStake(ctx, slot.Address, slot.Role, used); err != nil {
			return err
		}
		if err := k.replaceSlot(ctx, slot, used, true, day); err != nil {
			return err
		}
		return k.noteSlotFloor(ctx, slot)
	})
	if err != nil {
		return 0, err
	}
	return used, nil
}

// ReplaceBootstrapByDeposit gives bootstrap funds back for a deposit of the
// holder's own coins and returns how much, at most deposited. The caller books
// the deposit itself. This writes the bootstrap field of the holder's stake row,
// so a caller that has read the row must read it again.
func (k Keeper) ReplaceBootstrapByDeposit(ctx context.Context, holder sdk.AccAddress, role uint32, deposited uint64) (uint64, error) {
	if !k.Enabled(ctx) {
		return 0, types.ErrDisabled
	}
	slot, held, err := k.slotOf(ctx, holder, role)
	if err != nil {
		return 0, err
	}
	used := min(deposited, held)
	if used == 0 {
		return 0, nil
	}
	if err := inBootstrapCache(ctx, func(ctx context.Context) error {
		return k.replaceSlot(ctx, slot, used, false, 0)
	}); err != nil {
		return 0, err
	}
	return used, nil
}

func (k Keeper) replaceSlot(ctx context.Context, slot types.BootstrapSlot, units uint64, fromRewards bool, day uint64) error {
	if err := k.takeBootstrap(ctx, slot, units, types.BootstrapActionKind_BOOTSTRAP_ACTION_KIND_REPLACED); err != nil {
		return err
	}
	return sdk.UnwrapSDKContext(ctx).EventManager().EmitTypedEvent(&types.EventBootstrapReplaced{
		Address: slot.Address, Role: slot.Role, Amount: shared.NewAmount(units), FromRewards: fromRewards, Day: day,
	})
}

// BootstrapOf returns the bootstrap funds behind holder in one role, expired ones
// included until they are taken back. This is the amount a slash can reach and
// the one work already accepted may count on.
func (k Keeper) BootstrapOf(ctx context.Context, holder sdk.AccAddress, role uint32) (uint64, error) {
	if !k.Enabled(ctx) {
		return 0, nil
	}
	_, held, err := k.slotOf(ctx, holder, role)
	return held, err
}

// UsableBootstrapOf returns the bootstrap funds that may back new work: BootstrapOf,
// and 0 from the expiry day on. A node whose slot waits to be taken back
// therefore gets no new order on the strength of it, and runs out of open ones.
func (k Keeper) UsableBootstrapOf(ctx context.Context, holder sdk.AccAddress, role uint32) (uint64, error) {
	if !k.Enabled(ctx) {
		return 0, nil
	}
	slot, held, err := k.slotOf(ctx, holder, role)
	if err != nil || slot.ExpiryDay <= bootstrapDay(ctx) {
		return 0, err
	}
	return held, nil
}

// SlashBootstrap takes up to amount out of holder's slot, after every layer of
// the holder's own money, and freezes it in the pool. amount is what those
// layers left unpaid.
//
// The result is exactly the frozen amount: SlashSummaryState.bootstrap_debit. It
// belongs to applied_amount, so
//
//	applied_amount = pending earnings + active bond + unbonding + claimable + result
//
// but no coin leaves the pool account: the transfer to the slash destination,
// and any treasury inflow, is applied_amount - result. What a blacklisting takes
// back on top is no slash and is not in the result.
//
// blacklist bars the holder for good and returns what is left of its slots in
// every role to the pool.
func (k Keeper) SlashBootstrap(ctx context.Context, holder sdk.AccAddress, role uint32, amount uint64, blacklist bool) (uint64, error) {
	if !k.Enabled(ctx) {
		return 0, nil
	}
	taken := uint64(0)
	err := inBootstrapCache(ctx, func(ctx context.Context) (err error) {
		if taken, err = k.freezeBootstrap(ctx, holder, role, amount); err != nil {
			return err
		}
		if taken > 0 {
			address, err := k.holderString(holder)
			if err != nil {
				return err
			}
			zero := shared.NewAmount(0)
			if err := sdk.UnwrapSDKContext(ctx).EventManager().EmitTypedEvent(&types.EventStakeSlashed{
				Address: address, Role: types.StakeRole(role), RealAmount: zero, UnbondingAmount: zero, DelegatedAmount: zero,
				BootstrapFrozenAmount: shared.NewAmount(taken),
			}); err != nil {
				return err
			}
		}
		if blacklist {
			return k.barFromBootstrap(ctx, holder, blacklistReasonExit)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return taken, nil
}

// freezeBootstrap is SlashBootstrap without the event, for a slash in this
// module that reports all its layers in one EventStakeSlashed. It writes the
// bootstrap field of the holder's stake row, so a caller that has read the row
// must read it again.
func (k Keeper) freezeBootstrap(ctx context.Context, holder sdk.AccAddress, role uint32, amount uint64) (uint64, error) {
	slot, held, err := k.slotOf(ctx, holder, role)
	if err != nil {
		return 0, err
	}
	taken := min(amount, held)
	if taken == 0 {
		return 0, nil
	}
	return taken, k.takeBootstrap(ctx, slot, taken, types.BootstrapActionKind_BOOTSTRAP_ACTION_KIND_SLASHED)
}

// barFromBootstrap blacklists an address and its key, and takes every slot of
// the address back at once.
func (k Keeper) barFromBootstrap(ctx context.Context, holder sdk.AccAddress, reason string) error {
	address, err := k.holderString(holder)
	if err != nil {
		return err
	}
	listed, err := k.Blacklist.Has(ctx, address)
	if err != nil {
		return err
	}
	if !listed {
		fingerprint := k.keyFingerprint(ctx, holder)
		if knownFingerprint(fingerprint) {
			if err := k.BlacklistByFingerprint.Set(ctx, collections.Join(fingerprint, address)); err != nil {
				return err
			}
		}
		sdkCtx := sdk.UnwrapSDKContext(ctx)
		if err := k.Blacklist.Set(ctx, address, types.BlacklistEntry{
			Address: address, KeyFingerprint: fingerprint, Reason: reason, AddedHeight: uint64(max(sdkCtx.BlockHeight(), 0)),
		}); err != nil {
			return err
		}
		if err := sdkCtx.EventManager().EmitTypedEvent(&types.EventBlacklisted{Address: address, Reason: reason}); err != nil {
			return err
		}
	}
	slots, err := k.slotsOf(ctx, address)
	if err != nil {
		return err
	}
	for _, slot := range slots {
		units, err := shared.ParseAmount(slot.Amount)
		if err != nil {
			return err
		}
		if err := k.returnBootstrap(ctx, slot, units, types.BootstrapActionKind_BOOTSTRAP_ACTION_KIND_RECALLED); err != nil {
			return err
		}
	}
	return nil
}

// barAfterSlash is barFromBootstrap for a slash that the hub does not make itself: the
// hub has to follow a GPU slot that went with it. Neither step may stop the slash.
func (k Keeper) barAfterSlash(ctx context.Context, holder sdk.AccAddress, address, reason string) {
	recalled := false
	eachRow(ctx, "blacklist from bootstrap funds", []string{address}, func(ctx context.Context, _ string) error {
		_, held, err := k.slotOf(ctx, holder, uint32(types.StakeRole_STAKE_ROLE_GPU))
		if err != nil {
			return err
		}
		if err := k.barFromBootstrap(ctx, holder, reason); err != nil {
			return err
		}
		recalled = held != 0
		return nil
	})
	if recalled {
		eachRow(ctx, "tell the hub of recalled bootstrap funds", []string{address}, func(ctx context.Context, _ string) error {
			return k.tellHub(ctx, holder, types.StakeRole_STAKE_ROLE_GPU)
		})
	}
}

// slotsOf returns the slots of one address, at most one per role, by role.
func (k Keeper) slotsOf(ctx context.Context, address string) ([]types.BootstrapSlot, error) {
	iter, err := k.BootstrapSlots.Iterate(ctx, collections.NewPrefixedPairRange[string, uint32](address))
	if err != nil {
		return nil, err
	}
	return iter.Values()
}

// isBarred looks for the address and, when its account has a key, for the key.
func (k Keeper) isBarred(ctx context.Context, holder sdk.AccAddress) (bool, error) {
	address, err := k.holderString(holder)
	if err != nil {
		return false, err
	}
	listed, err := k.Blacklist.Has(ctx, address)
	if err != nil || listed {
		return listed, err
	}
	fingerprint := k.keyFingerprint(ctx, holder)
	if !knownFingerprint(fingerprint) {
		return false, nil
	}
	iter, err := k.BlacklistByFingerprint.Iterate(ctx, collections.NewPrefixedPairRange[[]byte, string](fingerprint))
	if err != nil {
		return false, err
	}
	defer iter.Close()
	return iter.Valid(), nil
}

// keyFingerprint is the SHA-256 of the account's public key, or 32 zero bytes
// when the account has not shown one yet.
func (k Keeper) keyFingerprint(ctx context.Context, holder sdk.AccAddress) []byte {
	if accounts, ok := k.authKeeper.(types.AccountReader); ok {
		if account := accounts.GetAccount(ctx, holder); account != nil && account.GetPubKey() != nil {
			sum := sha256.Sum256(account.GetPubKey().Bytes())
			return sum[:]
		}
	}
	return make([]byte, sha256.Size)
}

func knownFingerprint(fingerprint []byte) bool {
	return !bytes.Equal(fingerprint, make([]byte, sha256.Size))
}

// noteSlotFloor brings the threshold line of a gateway or validator up to date
// after its bootstrap funds changed. A replacement calls it only once the real
// stake is booked too: in between, the operator looks poorer than it is and
// would lose the line for good.
func (k Keeper) noteSlotFloor(ctx context.Context, slot types.BootstrapSlot) error {
	switch slot.Role {
	case types.StakeRole_STAKE_ROLE_GATEWAY:
		book, err := k.loadGateway(ctx, slot.Address)
		if err != nil {
			return err
		}
		return k.noteOperatorFloor(ctx, slot.Address, slot.Role, book.real, book.bootstrap)
	case types.StakeRole_STAKE_ROLE_VALIDATOR:
		book, _, err := k.loadValidator(ctx, slot.Address)
		if err != nil {
			return err
		}
		return k.noteOperatorFloor(ctx, slot.Address, slot.Role, book.real, book.bootstrap)
	}
	return nil
}
