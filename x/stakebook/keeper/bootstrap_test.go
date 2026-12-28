package keeper

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"math"
	"math/rand"
	"strings"
	"testing"
	"time"

	storetypes "cosmossdk.io/store/types"
	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cosmos/cosmos-sdk/codec"
	addresscodec "github.com/cosmos/cosmos-sdk/codec/address"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	"github.com/cosmos/cosmos-sdk/runtime"
	"github.com/cosmos/cosmos-sdk/testutil"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/address"
	authkeeper "github.com/cosmos/cosmos-sdk/x/auth/keeper"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/stakebook/types"
)

// The account keeper the application injects can answer for public keys.
var _ types.AccountReader = authkeeper.AccountKeeper{}

const (
	roleGPU       = uint32(types.StakeRole_STAKE_ROLE_GPU)
	roleValidator = uint32(types.StakeRole_STAKE_ROLE_VALIDATOR)
	roleGateway   = uint32(types.StakeRole_STAKE_ROLE_GATEWAY)
	roleChannel   = uint32(types.StakeRole_STAKE_ROLE_CHANNEL)

	bootstrapStart     = uint64(20_000)
	bootstrapPoolSize  = uint64(1_000_000)
	bootstrapRewardDay = uint64(19_993)
)

// bootstrapFakeBase has only what the skeleton gives the keeper: no duties, no credit.
type bootstrapFakeBase struct {
	enabled  bool
	accounts map[string]sdk.AccountI
	modules  map[string]uint64
}

func (f *bootstrapFakeBase) GetModuleAddress(name string) sdk.AccAddress {
	return address.Module(name)[:20]
}
func (f *bootstrapFakeBase) GetAccount(_ context.Context, addr sdk.AccAddress) sdk.AccountI {
	if account, ok := f.accounts[string(addr)]; ok {
		return account
	}
	return nil
}
func (f *bootstrapFakeBase) GetHubParams(sdk.Context) hubtypes.HubParamsSnapshot {
	return hubtypes.HubParamsSnapshot{NativeTokenEnabled: f.enabled}
}
func (f *bootstrapFakeBase) SendCoinsFromAccountToModule(context.Context, sdk.AccAddress, string, sdk.Coins) error {
	return errors.New("unexpected")
}
func (f *bootstrapFakeBase) SendCoinsFromModuleToAccount(context.Context, string, sdk.AccAddress, sdk.Coins) error {
	return errors.New("unexpected")
}
func (f *bootstrapFakeBase) SendCoinsFromModuleToModule(_ context.Context, from, to string, coins sdk.Coins) error {
	units := coins.AmountOf(shared.NativeDenom).Uint64()
	if f.modules[from] < units {
		return errors.New("insufficient funds")
	}
	f.modules[from] -= units
	f.modules[to] += units
	return nil
}
func (f *bootstrapFakeBase) GetBalance(_ context.Context, addr sdk.AccAddress, denom string) sdk.Coin {
	for name, units := range f.modules {
		if addr.Equals(f.GetModuleAddress(name)) {
			return sdk.NewInt64Coin(denom, int64(units))
		}
	}
	return sdk.NewInt64Coin(denom, 0)
}

// bootstrapFakeHub stands in for the hub functions that are not written yet.
type bootstrapFakeHub struct {
	*bootstrapFakeBase
	busy      map[string]bool
	covered   map[string]bool
	stranger  map[string]bool // not registered
	unknown   map[string]bool
	bonds     map[string]uint64
	refuse    bool
	dutyCalls int
	told      []string
}

func (f *bootstrapFakeHub) OnBootstrapChanged(_ context.Context, holder sdk.AccAddress) error {
	if f.refuse {
		return errors.New("the hub refuses")
	}
	f.told = append(f.told, string(holder))
	return nil
}

func (f *bootstrapFakeHub) CreditServiceBond(ctx context.Context, holder sdk.AccAddress, amount uint64, source string) error {
	if f.refuse {
		return errors.New("the bond has ended")
	}
	f.bonds[string(holder)] += amount
	return f.SendCoinsFromModuleToModule(ctx, source, "service_bond", sdk.NewCoins(sdk.NewInt64Coin(shared.NativeDenom, int64(amount))))
}
func (f *bootstrapFakeHub) HasOpenServiceDuties(_ context.Context, holder sdk.AccAddress) (bool, error) {
	f.dutyCalls++
	if f.unknown[string(holder)] {
		return false, errors.New("cannot tell")
	}
	return f.busy[string(holder)], nil
}
func (f *bootstrapFakeHub) RealBondCoversDuties(_ context.Context, holder sdk.AccAddress) (bool, error) {
	return f.covered[string(holder)], nil
}
func (f *bootstrapFakeHub) HasOpenGatewayOrders(_ context.Context, gateway sdk.AccAddress, _ uint64) (bool, error) {
	return f.busy[string(gateway)], nil
}

func (f *bootstrapFakeHub) IsGateway(_ context.Context, address sdk.AccAddress) (bool, error) {
	return !f.stranger[string(address)], nil
}
func (f *bootstrapFakeHub) IsGPUNode(ctx context.Context, address sdk.AccAddress) (bool, error) {
	return f.IsGateway(ctx, address)
}

// bootstrapConsensus knows the same strangers as the hub.
type bootstrapConsensus struct {
	types.ConsensusValidators
	hub *bootstrapFakeHub
}

func (c bootstrapConsensus) GetValidator(_ context.Context, address sdk.ValAddress) (stakingtypes.Validator, error) {
	if c.hub.stranger[string(address)] {
		return stakingtypes.Validator{}, stakingtypes.ErrNoValidatorFound
	}
	return stakingtypes.Validator{}, nil
}

type bootstrapFixture struct {
	k        Keeper
	ctx      sdk.Context
	hub      *bootstrapFakeHub
	key      *storetypes.KVStoreKey
	operator sdk.AccAddress
}

func bootstrapHolder(n int) sdk.AccAddress {
	raw := make([]byte, 20)
	raw[0], raw[1], raw[19] = 7, byte(n>>8), byte(n)
	return raw
}

func newBootstrapKeeper(t *testing.T, base *bootstrapFakeBase, hub types.HubKeeper) (Keeper, sdk.Context, *storetypes.KVStoreKey) {
	t.Helper()
	key := storetypes.NewKVStoreKey(types.StoreKey)
	ctx := testutil.DefaultContextWithDB(t, key, storetypes.NewTransientStoreKey("t")).Ctx.
		WithBlockHeight(5).WithBlockTime(time.Unix(int64(bootstrapStart*bootstrapDaySeconds), 0))
	cdc := codec.NewProtoCodec(codectypes.NewInterfaceRegistry())
	return NewKeeper(runtime.NewKVStoreService(key), cdc, addresscodec.NewBech32Codec("trueopen"), address.Module("gov")[:20], base, base, hub), ctx, key
}

func newBootstrapFixture(t *testing.T, change ...func(*types.GenesisState)) *bootstrapFixture {
	t.Helper()
	base := &bootstrapFakeBase{enabled: true, accounts: map[string]sdk.AccountI{}, modules: map[string]uint64{
		types.BootstrapPoolModuleName: bootstrapPoolSize, "emission": 10 * bootstrapPoolSize,
	}}
	hub := &bootstrapFakeHub{bootstrapFakeBase: base, busy: map[string]bool{}, covered: map[string]bool{}, stranger: map[string]bool{}, unknown: map[string]bool{}, bonds: map[string]uint64{}}
	f := &bootstrapFixture{hub: hub, operator: bootstrapHolder(60_000)}
	f.k, f.ctx, f.key = newBootstrapKeeper(t, base, hub)
	f.k.SetOperatorLinks(bootstrapConsensus{hub: hub}, nil)
	gs := types.DefaultGenesis()
	gs.BootstrapPool.Available = shared.NewAmount(bootstrapPoolSize)
	gs.Params.BootstrapOperatorAddress = f.address(t, f.operator)
	for _, fn := range change {
		fn(gs)
	}
	require.NoError(t, f.k.InitGenesis(f.ctx, *gs))
	require.NoError(t, f.k.EnsureBootstrapInvariant(f.ctx))
	return f
}

func (f *bootstrapFixture) address(t *testing.T, holder sdk.AccAddress) string {
	t.Helper()
	value, err := f.k.addressCodec.BytesToString(holder)
	require.NoError(t, err)
	return value
}

func (f *bootstrapFixture) atDay(day uint64) {
	f.ctx = f.ctx.WithBlockTime(time.Unix(int64(day*bootstrapDaySeconds), 0)).WithBlockHeight(f.ctx.BlockHeight() + 1)
}

// oneCard is what the operator verified of a GPU node, and zero in the other roles.
func oneCard(role uint32) uint32 {
	if role == roleGPU {
		return 1
	}
	return 0
}

func (f *bootstrapFixture) lend(t *testing.T, holder sdk.AccAddress, role uint32, amount, expiry uint64) {
	t.Helper()
	require.NoError(t, f.k.AllocateBootstrapFor(f.ctx, f.operator, holder, role, amount, expiry, oneCard(role)))
}

func (f *bootstrapFixture) held(t *testing.T, holder sdk.AccAddress, role uint32) uint64 {
	t.Helper()
	held, err := f.k.BootstrapOf(f.ctx, holder, role)
	require.NoError(t, err)
	return held
}

func (f *bootstrapFixture) pool(t *testing.T) (available, allocated, frozen uint64) {
	t.Helper()
	pool, err := f.k.BootstrapPool.Get(f.ctx)
	require.NoError(t, err)
	values := make([]uint64, 3)
	for i, amount := range []shared.Amount{pool.Available, pool.Allocated, pool.Frozen} {
		values[i], err = shared.ParseAmount(amount)
		require.NoError(t, err)
	}
	return values[0], values[1], values[2]
}

func (f *bootstrapFixture) lastAction(t *testing.T) types.BootstrapActionKind {
	t.Helper()
	page, err := NewQueryServerImpl(f.k).BootstrapHistory(f.ctx, &types.QueryBootstrapHistoryRequest{Limit: 1})
	require.NoError(t, err)
	require.Len(t, page.Entries, 1)
	return page.Entries[0].Action
}

func (f *bootstrapFixture) dump() map[string]string {
	rows := map[string]string{}
	iter := f.ctx.KVStore(f.key).Iterator(nil, nil)
	defer iter.Close()
	for ; iter.Valid(); iter.Next() {
		rows[string(iter.Key())] = string(iter.Value())
	}
	return rows
}

func TestAllocateRefusals(t *testing.T) {
	holder := bootstrapHolder(1)
	for name, tc := range map[string]struct {
		change         func(*types.GenesisState)
		operator       sdk.AccAddress
		holder         sdk.AccAddress
		role           uint32
		amount, expiry uint64
		want           error
	}{
		"no operator configured": {change: func(gs *types.GenesisState) { gs.Params.BootstrapOperatorAddress = "" }, role: roleGPU, amount: 1, expiry: bootstrapStart + 1, want: types.ErrBootstrapOperator},
		"another signer":         {operator: bootstrapHolder(2), role: roleGPU, amount: 1, expiry: bootstrapStart + 1, want: types.ErrBootstrapOperator},
		"role zero":              {role: 0, amount: 1, expiry: bootstrapStart + 1, want: types.ErrBootstrapInput},
		"role five":              {role: 5, amount: 1, expiry: bootstrapStart + 1, want: types.ErrBootstrapInput},
		"role beyond int32":      {role: 1<<32 - 1, amount: 1, expiry: bootstrapStart + 1, want: types.ErrBootstrapInput},
		"no holder":              {holder: sdk.AccAddress{}, role: roleGPU, amount: 1, expiry: bootstrapStart + 1, want: types.ErrBootstrapInput},
		"expires today":          {role: roleGPU, amount: 1, expiry: bootstrapStart, want: types.ErrBootstrapInput},
		"beyond the term":        {role: roleGPU, amount: 1, expiry: bootstrapStart + 181, want: types.ErrBootstrapInput},
		"extends nothing":        {role: roleGPU, amount: 0, expiry: bootstrapStart + 1, want: types.ErrBootstrapInput},
		"more than the pool":     {role: roleGPU, amount: bootstrapPoolSize + 1, expiry: bootstrapStart + 1, want: types.ErrBootstrapCap},
		"overflow":               {role: roleGPU, amount: 1<<64 - 1, expiry: bootstrapStart + 1, want: types.ErrBootstrapCap},
		"role cap": {change: func(gs *types.GenesisState) { gs.Params.BootstrapRoleCaps[0].Cap = shared.NewAmount(9) },
			role: roleGPU, amount: 10, expiry: bootstrapStart + 1, want: types.ErrBootstrapCap},
		"role without a cap": {change: func(gs *types.GenesisState) { gs.Params.BootstrapRoleCaps = gs.Params.BootstrapRoleCaps[1:] },
			role: roleGPU, amount: 1, expiry: bootstrapStart + 1, want: types.ErrBootstrapCap},
		"address cap": {change: func(gs *types.GenesisState) { gs.Params.BootstrapRoleCaps[0].PerAddressCap = shared.NewAmount(9) },
			role: roleGPU, amount: 10, expiry: bootstrapStart + 1, want: types.ErrBootstrapCap},
		"daily cap": {change: func(gs *types.GenesisState) { gs.Params.BootstrapDailyAllocationCap = shared.NewAmount(9) },
			role: roleGPU, amount: 10, expiry: bootstrapStart + 1, want: types.ErrBootstrapCap},
	} {
		t.Run(name, func(t *testing.T) {
			f := newBootstrapFixture(t)
			if tc.change != nil {
				f = newBootstrapFixture(t, tc.change)
			}
			if tc.operator == nil {
				tc.operator = f.operator
			}
			if tc.holder == nil {
				tc.holder = holder
			}
			before := f.dump()
			require.ErrorIs(t, f.k.AllocateBootstrapFor(f.ctx, tc.operator, tc.holder, tc.role, tc.amount, tc.expiry, 0), tc.want)
			require.Equal(t, before, f.dump())
		})
	}
}

// Funds are lent for 180 days at most, counted from the day of the request.
func TestLongestTermOfALoan(t *testing.T) {
	f := newBootstrapFixture(t)
	holder := bootstrapHolder(1)
	f.lend(t, holder, roleGPU, 100, bootstrapStart+180)
	extend := func() error {
		return f.k.AllocateBootstrapFor(f.ctx, f.operator, holder, roleGPU, 0, bootstrapStart+181, 1)
	}
	require.ErrorIs(t, extend(), types.ErrBootstrapInput)
	f.ctx = f.ctx.WithBlockTime(f.ctx.BlockTime().Add(24 * time.Hour))
	require.NoError(t, extend())
}

func TestPresetHasNoOperator(t *testing.T) {
	require.Empty(t, types.DefaultParams().BootstrapOperatorAddress)
	require.Equal(t, "105000000000000", types.DefaultParams().BootstrapDailyAllocationCap.AtomicUnits)
}

func TestPresetLimitsOneGPUAddress(t *testing.T) {
	const to1 = uint64(1_000_000)
	params := types.DefaultParams()
	require.False(t, params.FrozenReleasesRoleCap)
	for _, entry := range params.BootstrapRoleCaps {
		limit, err := shared.ParseAmount(entry.PerAddressCap)
		require.NoError(t, err)
		if uint32(entry.Role) == roleGPU {
			require.Equal(t, 300_000*to1, limit)
		} else {
			require.Zero(t, limit)
		}
	}
}

// The funds of a GPU node grow with its verified cards, up to the cap of a cluster.
func TestSeveralCardsOfOneGPUAddress(t *testing.T) {
	const one, cluster = uint64(300), uint64(1_000)
	f := newBootstrapFixture(t, func(gs *types.GenesisState) {
		gs.Params.BootstrapRoleCaps[0].PerAddressCap = shared.NewAmount(one)
		gs.Params.BootstrapRoleCaps[0].PerClusterCap = shared.NewAmount(cluster)
		gs.Params.BootstrapRoleCaps[1].PerAddressCap = shared.NewAmount(one)
	})
	node, day := bootstrapHolder(1), bootstrapStart+30
	lend := func(role uint32, amount uint64, cards uint32) error {
		return f.k.AllocateBootstrapFor(f.ctx, f.operator, node, role, amount, day, cards)
	}
	slot := func() types.BootstrapSlot {
		slot, _, err := f.k.slotOf(f.ctx, node, roleGPU)
		require.NoError(t, err)
		return slot
	}
	require.ErrorIs(t, lend(roleGPU, one+1, 0), types.ErrBootstrapCap, "nobody verified a card: it counts as one")
	require.NoError(t, lend(roleGPU, one, 0))
	require.ErrorIs(t, lend(roleGPU, 1, 1), types.ErrBootstrapCap)
	require.ErrorIs(t, lend(roleGPU, one+1, 2), types.ErrBootstrapCap)
	require.Zero(t, slot().VerifiedCards, "a refused request leaves nothing")
	f.ctx = f.ctx.WithEventManager(sdk.NewEventManager())
	require.NoError(t, lend(roleGPU, one, 2))
	events := f.ctx.EventManager().Events()
	event, err := sdk.ParseTypedEvent(abci.Event(events[len(events)-1]))
	require.NoError(t, err)
	require.Equal(t, uint32(2), event.(*types.EventBootstrapAllocated).VerifiedCards)
	require.Equal(t, uint32(2), slot().VerifiedCards)
	require.ErrorIs(t, lend(roleGPU, 1, 0), types.ErrBootstrapCap, "the number stays")
	require.ErrorIs(t, lend(roleGPU, 0, 1), types.ErrBootstrapCap, "it holds more than one card allows")
	require.ErrorIs(t, lend(roleGPU, 0, 2), types.ErrBootstrapInput, "nothing changes")
	require.NoError(t, lend(roleGPU, 0, 3), "only the number changes")
	require.NoError(t, lend(roleGPU, one, 0))
	require.ErrorIs(t, lend(roleGPU, cluster-3*one+1, math.MaxUint32), types.ErrBootstrapCap, "the cluster cap")
	require.NoError(t, lend(roleGPU, cluster-3*one, math.MaxUint32))

	require.ErrorIs(t, lend(roleValidator, 1, 2), types.ErrBootstrapInput, "only a GPU node has cards")
	require.NoError(t, lend(roleValidator, one, 0))
	require.ErrorIs(t, lend(roleValidator, 1, 0), types.ErrBootstrapCap)

	require.ErrorContains(t, f.k.AllocateBootstrapFor(f.ctx, f.operator, node, roleGPU, 0, day+1, 0), "extended only with its verified_cards")
	require.NoError(t, f.k.AllocateBootstrapFor(f.ctx, f.operator, node, roleGPU, 0, day+1, 4))
	require.Equal(t, uint32(4), slot().VerifiedCards)
	require.NoError(t, f.k.AllocateBootstrapFor(f.ctx, f.operator, node, roleValidator, 0, day+1, 0), "the others have no cards")

	// Without the cluster cap, cards change nothing.
	params, err := f.k.Params.Get(f.ctx)
	require.NoError(t, err)
	params.BootstrapRoleCaps[0].PerClusterCap = shared.NewAmount(0)
	require.NoError(t, params.Validate())
	require.NoError(t, f.k.Params.Set(f.ctx, params))
	require.ErrorIs(t, f.k.AllocateBootstrapFor(f.ctx, f.operator, bootstrapHolder(2), roleGPU, one+1, day, 9), types.ErrBootstrapCap)

	exported, err := f.k.ExportGenesis(f.ctx)
	require.NoError(t, err)
	for i, slot := range exported.BootstrapSlots {
		if slot.Role == types.StakeRole_STAKE_ROLE_VALIDATOR {
			exported.BootstrapSlots[i].VerifiedCards = 1
		}
	}
	k, ctx, _ := newBootstrapKeeper(t, f.hub.bootstrapFakeBase, f.hub)
	require.ErrorContains(t, k.InitGenesis(ctx, *exported), "bootstrap_slots")
}

// TestFrozenFundsUseUpTheRoleCap lends to a new cheat after every slash. The role
// can lose its own cap and no more, unless governance decides otherwise.
func TestFrozenFundsUseUpTheRoleCap(t *testing.T) {
	const roleCap, loan = uint64(1_000), uint64(100)
	for _, releases := range []bool{false, true} {
		f := newBootstrapFixture(t, func(gs *types.GenesisState) {
			gs.Params.FrozenReleasesRoleCap = releases
			gs.Params.BootstrapRoleCaps[0].Cap = shared.NewAmount(roleCap)
		})
		lent := uint64(0)
		for i := 0; i < 30; i++ {
			err := f.k.AllocateBootstrapFor(f.ctx, f.operator, bootstrapHolder(i), roleGPU, loan, bootstrapStart+30, 0)
			if err != nil {
				require.ErrorIs(t, err, types.ErrBootstrapCap)
				break
			}
			lent += loan
			_, err = f.k.SlashBootstrap(f.ctx, bootstrapHolder(i), roleGPU, loan, true)
			require.NoError(t, err)
			require.NoError(t, f.k.EnsureBootstrapInvariant(f.ctx))
		}
		_, allocated, frozen := f.pool(t)
		require.Zero(t, allocated)
		require.Equal(t, lent, frozen)
		if releases {
			require.Equal(t, 30*loan, lent)
		} else {
			require.Equal(t, roleCap, lent)
		}
		// Another role is not charged for it, and a change of the parameter counts
		// what was frozen before.
		f.lend(t, bootstrapHolder(100), roleValidator, loan, bootstrapStart+30)
		params, err := f.k.Params.Get(f.ctx)
		require.NoError(t, err)
		params.FrozenReleasesRoleCap = !releases
		require.NoError(t, f.k.Params.Set(f.ctx, params))
		err = f.k.AllocateBootstrapFor(f.ctx, f.operator, bootstrapHolder(101), roleGPU, loan, bootstrapStart+30, 0)
		if releases {
			require.ErrorIs(t, err, types.ErrBootstrapCap)
		} else {
			require.NoError(t, err)
		}

		exported, err := f.k.ExportGenesis(f.ctx)
		require.NoError(t, err)
		k, ctx, _ := newBootstrapKeeper(t, f.hub.bootstrapFakeBase, f.hub)
		require.NoError(t, k.InitGenesis(ctx, *exported))
		exported.BootstrapPool.RoleUsage[0].Frozen = shared.NewAmount(1)
		require.ErrorContains(t, f.k.checkBootstrapBook(f.ctx, *exported), "the roles froze")
	}
}

func TestTopUpAndExtend(t *testing.T) {
	f := newBootstrapFixture(t)
	server, holder := NewMsgServerImpl(f.k), bootstrapHolder(1)
	msg := &types.MsgAllocateBootstrap{
		OperatorAddress: f.address(t, f.operator), Address: f.address(t, holder), Role: types.StakeRole_STAKE_ROLE_CHANNEL,
		Amount: shared.NewAmount(100), ExpiryDay: bootstrapStart + 10,
	}
	first, err := server.AllocateBootstrap(f.ctx, msg)
	require.NoError(t, err)
	require.Equal(t, uint64(1), first.AllocationId)

	msg.ExpiryDay = bootstrapStart + 9
	_, err = server.AllocateBootstrap(f.ctx, msg)
	require.ErrorIs(t, err, types.ErrBootstrapInput, "an expiry never moves closer")
	msg.Amount, msg.ExpiryDay = shared.NewAmount(0), bootstrapStart+10
	_, err = server.AllocateBootstrap(f.ctx, msg)
	require.ErrorIs(t, err, types.ErrBootstrapInput, "nothing to change")

	msg.ExpiryDay = bootstrapStart + 20
	extended, err := server.AllocateBootstrap(f.ctx, msg)
	require.NoError(t, err)
	require.Equal(t, shared.NewAmount(100), extended.SlotAmount)
	msg.Amount = shared.NewAmount(50)
	topped, err := server.AllocateBootstrap(f.ctx, msg)
	require.NoError(t, err)
	require.Equal(t, uint64(1), topped.AllocationId, "one loan keeps one id")
	require.Equal(t, shared.NewAmount(150), topped.SlotAmount)

	// The old expiry row is gone: nothing happens on the first expiry day.
	f.atDay(bootstrapStart + 10)
	require.NoError(t, f.k.expireBootstrap(f.ctx))
	require.Equal(t, uint64(150), f.held(t, holder, roleChannel))
	f.atDay(bootstrapStart + 20)
	require.NoError(t, f.k.expireBootstrap(f.ctx))
	require.Zero(t, f.held(t, holder, roleChannel))
	f.lend(t, holder, roleChannel, 1, bootstrapStart+30)
	slot, _, err := f.k.slotOf(f.ctx, holder, roleChannel)
	require.NoError(t, err)
	require.Equal(t, uint64(2), slot.AllocationId)
	require.NoError(t, f.k.EnsureBootstrapInvariant(f.ctx))
}

func TestDailyAllowance(t *testing.T) {
	f := newBootstrapFixture(t, func(gs *types.GenesisState) { gs.Params.BootstrapDailyAllocationCap = shared.NewAmount(100) })
	f.lend(t, bootstrapHolder(1), roleChannel, 100, bootstrapStart+5)
	require.NoError(t, f.k.RecallBootstrapFor(f.ctx, f.operator, bootstrapHolder(1), roleChannel, 100))
	err := f.k.AllocateBootstrapFor(f.ctx, f.operator, bootstrapHolder(2), roleChannel, 1, bootstrapStart+5, 0)
	require.ErrorIs(t, err, types.ErrBootstrapCap, "a recall does not give the day back")
	f.atDay(bootstrapStart + 1)
	f.lend(t, bootstrapHolder(2), roleChannel, 100, bootstrapStart+5)
}

// TestRewardReplacement is the example of the design: 1,000 on loan, 300 and
// then 900 mature.
func TestRewardReplacement(t *testing.T) {
	for _, role := range []uint32{roleGPU, roleValidator, roleGateway} {
		f := newBootstrapFixture(t)
		holder := bootstrapHolder(1)
		f.lend(t, holder, role, 1_000, bootstrapStart+30)
		if role == roleValidator {
			row, err := f.k.ValidatorStakes.Get(f.ctx, f.address(t, holder))
			require.NoError(t, err)
			require.Equal(t, uint32(500), row.CommissionBps)
			row.CommissionBps = 800
			require.NoError(t, f.k.ValidatorStakes.Set(f.ctx, row.ValidatorAddress, row))
		}
		// Open work does not matter: the total behind the holder stays the same.
		f.hub.busy[string(holder)] = true

		used, err := f.k.ReplaceBootstrap(f.ctx, bootstrapRewardDay, "emission", holder, role, 300)
		require.NoError(t, err)
		require.Equal(t, uint64(300), used)
		require.Equal(t, uint64(700), f.held(t, holder, role))
		var day string
		for _, event := range f.ctx.EventManager().Events() {
			if event.Type == "stakebook.v1.EventBootstrapReplaced" {
				attribute, _ := event.GetAttribute("day")
				day = attribute.Value
			}
		}
		require.Equal(t, `"19993"`, day)

		used, err = f.k.ReplaceBootstrap(f.ctx, bootstrapRewardDay, "emission", holder, role, 900)
		require.NoError(t, err)
		require.Equal(t, uint64(700), used, "200 stay with the holder's claimable rewards")
		require.Zero(t, f.held(t, holder, role))

		used, err = f.k.ReplaceBootstrap(f.ctx, bootstrapRewardDay, "emission", holder, role, 900)
		require.NoError(t, err)
		require.Zero(t, used)

		real, account := uint64(0), types.ModuleName
		switch role {
		case roleGPU:
			real, account = f.hub.bonds[string(holder)], "service_bond"
		case roleValidator:
			row, err := f.k.ValidatorStakes.Get(f.ctx, f.address(t, holder))
			require.NoError(t, err)
			require.Equal(t, uint32(800), row.CommissionBps)
			real, err = shared.ParseAmount(row.SelfReal)
			require.NoError(t, err)
		case roleGateway:
			row, err := f.k.GatewayStakes.Get(f.ctx, f.address(t, holder))
			require.NoError(t, err)
			real, err = shared.ParseAmount(row.Real)
			require.NoError(t, err)
		}
		require.Equal(t, uint64(1_000), real)
		require.Equal(t, uint64(1_000), f.hub.modules[account])
		require.Equal(t, 10*bootstrapPoolSize-1_000, f.hub.modules["emission"])
		available, allocated, frozen := f.pool(t)
		require.Equal(t, []uint64{bootstrapPoolSize, 0, 0}, []uint64{available, allocated, frozen})
		require.NoError(t, f.k.EnsureBootstrapInvariant(f.ctx))
	}
}

func TestReplacementThatFailsChangesNothing(t *testing.T) {
	f := newBootstrapFixture(t)
	f.lend(t, bootstrapHolder(1), roleGPU, 1_000, bootstrapStart+30)
	f.lend(t, bootstrapHolder(2), roleGateway, 1_000, bootstrapStart+30)
	before, money := f.dump(), f.hub.modules["emission"]
	f.hub.refuse = true
	require.ErrorContains(t, f.k.AllocateBootstrapFor(f.ctx, f.operator, bootstrapHolder(1), roleGPU, 1, bootstrapStart+30, 0), "the hub refuses")
	require.ErrorContains(t, f.k.RecallBootstrapFor(f.ctx, f.operator, bootstrapHolder(1), roleGPU, 1), "the hub refuses")
	_, err := f.k.ReplaceBootstrap(f.ctx, bootstrapRewardDay, "emission", bootstrapHolder(1), roleGPU, 10)
	require.ErrorContains(t, err, "the bond has ended")
	_, err = f.k.ReplaceBootstrap(f.ctx, bootstrapRewardDay, "empty", bootstrapHolder(2), roleGateway, 10)
	require.ErrorContains(t, err, "insufficient funds")
	require.Equal(t, before, f.dump())
	require.Equal(t, money, f.hub.modules["emission"])
}

func TestReplacementEventNamesTheRewardDay(t *testing.T) {
	f := newBootstrapFixture(t)
	holder := bootstrapHolder(1)
	f.lend(t, holder, roleGPU, 100, bootstrapStart+30)
	f.ctx = f.ctx.WithEventManager(sdk.NewEventManager())
	_, err := f.k.ReplaceBootstrap(f.ctx, bootstrapStart-7, "emission", holder, roleGPU, 30)
	require.NoError(t, err)
	_, err = f.k.ReplaceBootstrapByDeposit(f.ctx, holder, roleGPU, 20)
	require.NoError(t, err)
	var got []*types.EventBootstrapReplaced
	for _, event := range f.ctx.EventManager().ABCIEvents() {
		if parsed, err := sdk.ParseTypedEvent(event); err == nil {
			if replaced, ok := parsed.(*types.EventBootstrapReplaced); ok {
				got = append(got, replaced)
			}
		}
	}
	require.Equal(t, []*types.EventBootstrapReplaced{
		{Address: f.address(t, holder), Role: types.StakeRole_STAKE_ROLE_GPU, Amount: shared.NewAmount(30), FromRewards: true, Day: bootstrapStart - 7},
		{Address: f.address(t, holder), Role: types.StakeRole_STAKE_ROLE_GPU, Amount: shared.NewAmount(20)},
	}, got)
}

func TestDepositReplaces(t *testing.T) {
	f := newBootstrapFixture(t)
	holder := bootstrapHolder(1)
	f.lend(t, holder, roleChannel, 100, bootstrapStart+30)
	used, err := f.k.ReplaceBootstrapByDeposit(f.ctx, holder, roleChannel, 40)
	require.NoError(t, err)
	require.Equal(t, uint64(40), used)
	row, err := f.k.ChannelStakes.Get(f.ctx, f.address(t, holder))
	require.NoError(t, err)
	require.Equal(t, shared.NewAmount(60), row.Bootstrap)
	require.Equal(t, shared.NewAmount(0), row.Real, "the caller books the deposit")
	used, err = f.k.ReplaceBootstrapByDeposit(f.ctx, holder, roleChannel, 1_000)
	require.NoError(t, err)
	require.Equal(t, uint64(60), used)
	require.NoError(t, f.k.EnsureBootstrapInvariant(f.ctx))
}

// TestExpiryWaitsForOpenWork: the backing of accepted orders stays, new orders
// may not count on it, and it goes back once the work is done.
func TestExpiryWaitsForOpenWork(t *testing.T) {
	for _, role := range []uint32{roleGPU, roleGateway} {
		f := newBootstrapFixture(t)
		holder := bootstrapHolder(1)
		f.lend(t, holder, role, 1_000, bootstrapStart+2)
		f.hub.busy[string(holder)] = true

		usable, err := f.k.UsableBootstrapOf(f.ctx, holder, role)
		require.NoError(t, err)
		require.Equal(t, uint64(1_000), usable)

		f.atDay(bootstrapStart + 2)
		f.hub.told = nil
		require.NoError(t, f.k.EndBlocker(f.ctx))
		before := f.dump()
		for i := 0; i < 3; i++ {
			require.NoError(t, f.k.EndBlocker(f.ctx))
		}
		require.Equal(t, before, f.dump())
		require.Equal(t, uint64(1_000), f.held(t, holder, role))
		usable, err = f.k.UsableBootstrapOf(f.ctx, holder, role)
		require.NoError(t, err)
		require.Zero(t, usable)
		if role == roleGPU {
			require.Equal(t, []string{string(holder)}, f.hub.told, "the hub hears once that the slot backs no new work")
		} else {
			require.Empty(t, f.hub.told)
		}

		// Still there for a slash of that work.
		taken, err := f.k.SlashBootstrap(f.ctx, holder, role, 200, false)
		require.NoError(t, err)
		require.Equal(t, uint64(200), taken)

		f.hub.busy[string(holder)] = false
		require.NoError(t, f.k.EndBlocker(f.ctx))
		require.Zero(t, f.held(t, holder, role))
		require.Equal(t, types.BootstrapActionKind_BOOTSTRAP_ACTION_KIND_EXPIRED, f.lastAction(t))
		available, allocated, frozen := f.pool(t)
		require.Equal(t, []uint64{bootstrapPoolSize - 200, 0, 200}, []uint64{available, allocated, frozen})
		require.NoError(t, f.k.EnsureBootstrapInvariant(f.ctx))
	}
}

// TestAlwaysBusyHolderGivesTheLoanBack takes every order it can get, in every
// block. The loan is back within one order lifetime of its expiry, and until
// then the stake covers what the open orders may cost.
func TestAlwaysBusyHolderGivesTheLoanBack(t *testing.T) {
	const (
		lifetime = 10
		perOrder = uint64(30)
		floor    = uint64(100)
		loan     = uint64(500)
	)
	for name, tc := range map[string]struct {
		role      uint32
		own       uint64
		atOnce    bool
		keepsWork bool
	}{
		"node without own stake":           {role: roleGPU, own: 0},
		"node below the floor":             {role: roleGPU, own: floor - 1},
		"node at the floor, overcommitted": {role: roleGPU, own: floor, keepsWork: true},
		"node with enough of its own":      {role: roleGPU, own: 1_000, atOnce: true, keepsWork: true},
		"gateway below the threshold":      {role: roleGateway, own: floor - 1},
		"gateway at the threshold":         {role: roleGateway, own: floor, atOnce: true, keepsWork: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newBootstrapFixture(t, func(gs *types.GenesisState) {
				gs.Params.SingleCardAverageBond, gs.Params.OperatorThresholdMultiple = shared.NewAmount(floor), 1
			})
			holder := bootstrapHolder(1)
			f.lend(t, holder, tc.role, loan, bootstrapStart+1)
			if tc.role == roleGateway && tc.own > 0 {
				_, _, err := f.k.addOperatorStake(f.ctx, f.address(t, holder), types.StakeRole(tc.role), tc.own)
				require.NoError(t, err)
			}
			var ends []int // the block in which each open order becomes final
			block, returned := 0, -1
			step := func() {
				block++
				for len(ends) > 0 && ends[0] <= block {
					ends = ends[1:]
				}
				usable, err := f.k.UsableBootstrapOf(f.ctx, holder, tc.role)
				require.NoError(t, err)
				reserved := func() uint64 { return perOrder * uint64(len(ends)) }
				if backing := tc.own + usable; backing >= floor && (tc.role == roleGateway || reserved()+perOrder <= backing) {
					ends = append(ends, block+lifetime)
				}
				key := string(holder)
				f.hub.busy[key] = len(ends) > 0
				f.hub.covered[key] = tc.own >= floor && tc.own >= reserved()
				require.NoError(t, f.k.EndBlocker(f.ctx))
				held := f.held(t, holder, tc.role)
				if tc.role == roleGPU {
					require.LessOrEqual(t, reserved(), tc.own+held, "block %d", block)
				}
				if held == 0 && returned < 0 {
					returned = block
				}
			}
			for i := 0; i < 3*lifetime; i++ {
				step()
			}
			require.Negative(t, returned, "nothing goes back before the expiry day")
			require.NotEmpty(t, ends)

			f.atDay(bootstrapStart + 1)
			expired := block
			for i := 0; i < 3*lifetime; i++ {
				step()
			}
			require.Positive(t, returned, "the loan is still out")
			require.LessOrEqual(t, returned-expired, lifetime)
			require.Equal(t, tc.atOnce, returned == expired+1)
			require.Equal(t, tc.keepsWork, len(ends) > 0)
			require.NoError(t, f.k.EnsureBootstrapInvariant(f.ctx))
		})
	}
}

// TestRecallEndsASlotInUse: long before the expiry day the operator can stop a
// loan that is always in use. It backs no new work at once and is back once the
// accepted work is done.
func TestRecallEndsASlotInUse(t *testing.T) {
	for _, role := range []uint32{roleGPU, roleGateway} {
		f := newBootstrapFixture(t)
		holder := bootstrapHolder(1)
		key := string(holder)
		f.lend(t, holder, role, 100, bootstrapStart+types.MaxBootstrapTermDays)
		f.hub.busy[key], f.hub.told = true, nil
		recall := func(amount uint64) error { return f.k.RecallBootstrapFor(f.ctx, f.operator, holder, role, amount) }

		require.ErrorIs(t, recall(99), types.ErrBootstrapInUse, "a part cannot be split off")
		usable, err := f.k.UsableBootstrapOf(f.ctx, holder, role)
		require.NoError(t, err)
		require.Equal(t, uint64(100), usable)

		require.NoError(t, recall(100))
		usable, err = f.k.UsableBootstrapOf(f.ctx, holder, role)
		require.NoError(t, err)
		require.Zero(t, usable, "in the same block")
		require.Equal(t, uint64(100), f.held(t, holder, role), "accepted work keeps its backing")
		require.Equal(t, types.BootstrapActionKind_BOOTSTRAP_ACTION_KIND_RECALLED, f.lastAction(t))
		require.ErrorIs(t, recall(100), types.ErrBootstrapInUse)
		for i := 0; i < 3; i++ {
			require.NoError(t, f.k.EndBlocker(f.ctx))
		}
		require.Equal(t, uint64(100), f.held(t, holder, role))
		if role == roleGPU {
			require.Equal(t, []string{key}, f.hub.told, "the hub hears of it once")
		}

		f.hub.busy[key] = false
		require.NoError(t, f.k.EndBlocker(f.ctx))
		require.Zero(t, f.held(t, holder, role))
		available, allocated, _ := f.pool(t)
		require.Equal(t, []uint64{bootstrapPoolSize, 0}, []uint64{available, allocated})
		require.NoError(t, f.k.EnsureBootstrapInvariant(f.ctx))
	}
}

func TestRecallFromAHolderThatDoesNotNeedIt(t *testing.T) {
	f := newBootstrapFixture(t)
	holder := bootstrapHolder(1)
	f.lend(t, holder, roleGPU, 100, bootstrapStart+30)
	f.hub.busy[string(holder)] = true
	require.ErrorIs(t, f.k.RecallBootstrapFor(f.ctx, f.operator, holder, roleGPU, 40), types.ErrBootstrapInUse)
	f.hub.covered[string(holder)] = true
	require.NoError(t, f.k.RecallBootstrapFor(f.ctx, f.operator, holder, roleGPU, 40))
	require.Equal(t, uint64(60), f.held(t, holder, roleGPU))
}

func TestExpiredLoanCanBeExtended(t *testing.T) {
	f := newBootstrapFixture(t)
	holder := bootstrapHolder(1)
	f.lend(t, holder, roleGPU, 1_000, bootstrapStart+1)
	f.hub.busy[string(holder)] = true
	f.atDay(bootstrapStart + 3)
	require.NoError(t, f.k.EndBlocker(f.ctx))
	f.lend(t, holder, roleGPU, 0, bootstrapStart+4)
	f.hub.busy[string(holder)] = false
	require.NoError(t, f.k.EndBlocker(f.ctx))
	require.Equal(t, uint64(1_000), f.held(t, holder, roleGPU))
}

// TestBusySlotsDoNotBlockTheOthers has more busy slots at the front than one
// block may look at.
func TestBusySlotsDoNotBlockTheOthers(t *testing.T) {
	f := newBootstrapFixture(t, func(gs *types.GenesisState) { gs.Params.MaxBootstrapExpiriesPerBlock = 2 })
	for i := 0; i < 7; i++ {
		f.lend(t, bootstrapHolder(i), roleGPU, 10, bootstrapStart+1)
		f.hub.busy[string(bootstrapHolder(i))] = i < 5
	}
	f.hub.unknown[string(bootstrapHolder(4))] = true
	f.atDay(bootstrapStart + 1)
	for block := 0; block < 4; block++ {
		f.hub.dutyCalls = 0
		require.NoError(t, f.k.EndBlocker(f.ctx))
		require.LessOrEqual(t, f.hub.dutyCalls, 2)
	}
	for i := 0; i < 7; i++ {
		want := uint64(10)
		if i >= 5 {
			want = 0
		}
		require.Equal(t, want, f.held(t, bootstrapHolder(i), roleGPU), "holder %d", i)
	}
	// Everything drains in the end and the cursor goes away.
	f.hub.busy, f.hub.unknown = map[string]bool{}, map[string]bool{}
	for block := 0; block < 4; block++ {
		require.NoError(t, f.k.EndBlocker(f.ctx))
	}
	_, allocated, _ := f.pool(t)
	require.Zero(t, allocated)
	set, err := f.k.BootstrapExpiryCursor.Has(f.ctx)
	require.NoError(t, err)
	require.False(t, set)
}

// bootstrapRegistryHub knows who is registered and nothing else.
type bootstrapRegistryHub struct{ *bootstrapFakeBase }

func (bootstrapRegistryHub) IsGateway(context.Context, sdk.AccAddress) (bool, error) {
	return true, nil
}
func (bootstrapRegistryHub) IsGPUNode(context.Context, sdk.AccAddress) (bool, error) {
	return true, nil
}

// TestWithoutTheHubNothingIsTakenBack uses a hub that cannot tell whether a node has
// open work.
func TestWithoutTheHubNothingIsTakenBack(t *testing.T) {
	base := &bootstrapFakeBase{enabled: true, modules: map[string]uint64{types.BootstrapPoolModuleName: bootstrapPoolSize, "emission": 10}}
	k, ctx, _ := newBootstrapKeeper(t, base, bootstrapRegistryHub{base})
	k.SetOperatorLinks(bootstrapConsensus{hub: &bootstrapFakeHub{}}, nil)
	operator := bootstrapHolder(9)
	gs := types.DefaultGenesis()
	gs.BootstrapPool.Available = shared.NewAmount(bootstrapPoolSize)
	var err error
	gs.Params.BootstrapOperatorAddress, err = k.addressCodec.BytesToString(operator)
	require.NoError(t, err)
	require.NoError(t, k.InitGenesis(ctx, *gs))
	require.ErrorIs(t, k.AllocateBootstrapFor(ctx, operator, bootstrapHolder(0), roleGPU, 10, bootstrapStart+1, 0), types.ErrNotImplemented)
	roles := []uint32{roleGateway, roleValidator, roleChannel}
	for i, role := range roles {
		require.NoError(t, k.AllocateBootstrapFor(ctx, operator, bootstrapHolder(i), role, 10, bootstrapStart+1, 0))
	}
	require.ErrorIs(t, k.RecallBootstrapFor(ctx, operator, bootstrapHolder(0), roleGateway, 10), types.ErrNotImplemented)
	ctx = ctx.WithBlockTime(time.Unix(int64((bootstrapStart+1)*bootstrapDaySeconds), 0))
	require.NoError(t, k.EndBlocker(ctx))
	for i, want := range []uint64{10, 0, 0} {
		held, err := k.BootstrapOf(ctx, bootstrapHolder(i), roles[i])
		require.NoError(t, err)
		require.Equal(t, want, held)
	}
	require.NoError(t, k.EnsureBootstrapInvariant(ctx))
}

func TestRecall(t *testing.T) {
	f := newBootstrapFixture(t)
	server, holder := NewMsgServerImpl(f.k), bootstrapHolder(1)
	f.lend(t, holder, roleGPU, 1_000, bootstrapStart+2)
	recall := func(amount uint64) (*types.MsgRecallBootstrapResponse, error) {
		return server.RecallBootstrap(f.ctx, &types.MsgRecallBootstrap{
			OperatorAddress: f.address(t, f.operator), Address: f.address(t, holder), Role: types.StakeRole_STAKE_ROLE_GPU, Amount: shared.NewAmount(amount),
		})
	}
	before := f.dump()
	f.hub.busy[string(holder)] = true
	_, err := recall(400)
	require.ErrorIs(t, err, types.ErrBootstrapInUse)
	f.hub.busy[string(holder)] = false
	_, err = recall(0)
	require.ErrorIs(t, err, types.ErrBootstrapInput)
	require.ErrorIs(t, f.k.RecallBootstrapFor(f.ctx, holder, holder, roleGPU, 1), types.ErrBootstrapOperator)
	require.Equal(t, before, f.dump())

	response, err := recall(400)
	require.NoError(t, err)
	require.Equal(t, shared.NewAmount(600), response.SlotAmount)

	// A recall on the expiry day, before the sweep of the same block: the sweep
	// returns the rest and no unit is returned twice.
	f.atDay(bootstrapStart + 2)
	_, err = recall(100)
	require.NoError(t, err)
	require.NoError(t, f.k.EndBlocker(f.ctx))
	available, allocated, _ := f.pool(t)
	require.Equal(t, bootstrapPoolSize, available)
	require.Zero(t, allocated)
	_, err = recall(1)
	require.ErrorIs(t, err, types.ErrBootstrapSlot, "the sweep came first")

	// A recall of everything leaves no expiry row behind.
	f.lend(t, holder, roleGPU, 10, bootstrapStart+3)
	response, err = recall(11)
	require.NoError(t, err, "rewards may have shrunk the slot since the operator looked")
	require.Equal(t, shared.NewAmount(0), response.SlotAmount)
	f.atDay(bootstrapStart + 3)
	require.NoError(t, f.k.expireBootstrap(f.ctx))
	require.NoError(t, f.k.EnsureBootstrapInvariant(f.ctx))
}

// TestSlashReturnsWhatItFroze pins the number the hub writes as bootstrap_debit.
func TestSlashReturnsWhatItFroze(t *testing.T) {
	f := newBootstrapFixture(t)
	holder := bootstrapHolder(1)
	f.lend(t, holder, roleGPU, 1_000, bootstrapStart+30)

	// A slash of 900 on 500 active, 100 unbonding and 50 claimable leaves 250.
	requested, own := uint64(900), uint64(500+100+50)
	debit, err := f.k.SlashBootstrap(f.ctx, holder, roleGPU, requested-own, false)
	require.NoError(t, err)
	require.Equal(t, uint64(250), debit)
	require.Equal(t, requested, own+debit, "the layers add up to applied_amount")
	require.Equal(t, bootstrapPoolSize, f.hub.modules[types.BootstrapPoolModuleName], "no coin leaves the pool")
	available, allocated, frozen := f.pool(t)
	require.Equal(t, []uint64{bootstrapPoolSize - 1_000, 750, 250}, []uint64{available, allocated, frozen})

	// More than the slot holds: the caller books the rest as unfilled.
	debit, err = f.k.SlashBootstrap(f.ctx, holder, roleGPU, 2_000, false)
	require.NoError(t, err)
	require.Equal(t, uint64(750), debit)
	debit, err = f.k.SlashBootstrap(f.ctx, holder, roleGPU, 1, false)
	require.NoError(t, err)
	require.Zero(t, debit)
	require.NoError(t, f.k.EnsureBootstrapInvariant(f.ctx))

	// Frozen funds cannot be lent again.
	err = f.k.AllocateBootstrapFor(f.ctx, f.operator, holder, roleGPU, bootstrapPoolSize-999, bootstrapStart+30, 0)
	require.ErrorIs(t, err, types.ErrBootstrapCap)
}

func TestBlacklist(t *testing.T) {
	f := newBootstrapFixture(t)
	holder, twin := bootstrapHolder(1), bootstrapHolder(2)
	key := secp256k1.GenPrivKeyFromSecret([]byte("node")).PubKey()
	for _, addr := range []sdk.AccAddress{holder, twin} {
		account := authtypes.NewBaseAccountWithAddress(addr)
		require.NoError(t, account.SetPubKey(key))
		f.hub.accounts[string(addr)] = account
	}
	f.lend(t, holder, roleGPU, 1_000, bootstrapStart+30)
	f.lend(t, holder, roleChannel, 500, bootstrapStart+30)
	f.hub.busy[string(holder)] = true

	debit, err := f.k.SlashBootstrap(f.ctx, holder, roleGPU, 100, true)
	require.NoError(t, err)
	require.Equal(t, uint64(100), debit, "what goes back to the pool is not part of the slash")
	available, allocated, frozen := f.pool(t)
	require.Equal(t, []uint64{bootstrapPoolSize - 100, 0, 100}, []uint64{available, allocated, frozen})
	require.NoError(t, f.k.EnsureBootstrapInvariant(f.ctx))

	entry, err := f.k.Blacklist.Get(f.ctx, f.address(t, holder))
	require.NoError(t, err)
	sum := sha256.Sum256(key.Bytes())
	require.Equal(t, sum[:], entry.KeyFingerprint)
	for _, addr := range []sdk.AccAddress{holder, twin} {
		require.ErrorIs(t, f.k.AllocateBootstrapFor(f.ctx, f.operator, addr, roleGPU, 1, bootstrapStart+30, 0), types.ErrBlacklisted)
		answer, err := NewQueryServerImpl(f.k).BootstrapSlot(f.ctx, &types.QueryBootstrapSlotRequest{Address: f.address(t, addr)})
		require.NoError(t, err)
		require.True(t, answer.Blacklisted)
		require.Empty(t, answer.Slots)
	}
	// The same holder twice changes nothing.
	before := f.dump()
	_, err = f.k.SlashBootstrap(f.ctx, holder, roleGPU, 100, true)
	require.NoError(t, err)
	require.Equal(t, before, f.dump())

	server := NewMsgServerImpl(f.k)
	remove := &types.MsgRemoveBlacklistEntry{Authority: f.address(t, f.operator), Address: f.address(t, holder), Reason: "made in error"}
	_, err = server.RemoveBlacklistEntry(f.ctx, remove)
	require.ErrorIs(t, err, types.ErrInvalidAuthority)
	remove.Authority = f.address(t, f.k.authority)
	for _, reason := range []string{"", strings.Repeat("x", 257)} {
		remove.Reason = reason
		_, err = server.RemoveBlacklistEntry(f.ctx, remove)
		require.ErrorIs(t, err, types.ErrBootstrapInput)
	}
	remove.Reason, remove.Address = strings.Repeat("x", 256), f.address(t, twin)
	_, err = server.RemoveBlacklistEntry(f.ctx, remove)
	require.ErrorIs(t, err, types.ErrNotBlacklisted)
	remove.Address = f.address(t, holder)
	_, err = server.RemoveBlacklistEntry(f.ctx, remove)
	require.NoError(t, err)
	_, _, frozen = f.pool(t)
	require.Equal(t, uint64(100), frozen, "what was slashed stays frozen")
	f.lend(t, holder, roleGPU, 1, bootstrapStart+30)
	f.lend(t, twin, roleGPU, 1, bootstrapStart+30)
}

func TestBlacklistWithoutAKnownKey(t *testing.T) {
	f := newBootstrapFixture(t)
	_, err := f.k.SlashBootstrap(f.ctx, bootstrapHolder(1), roleGPU, 0, true)
	require.NoError(t, err)
	require.ErrorIs(t, f.k.AllocateBootstrapFor(f.ctx, f.operator, bootstrapHolder(1), roleGPU, 1, bootstrapStart+1, 0), types.ErrBlacklisted)
	f.lend(t, bootstrapHolder(2), roleGPU, 1, bootstrapStart+1) // another account without a key is not affected
	require.NoError(t, f.k.EnsureBootstrapInvariant(f.ctx))
}

func TestDisabledChainKeepsTheBootstrapBook(t *testing.T) {
	f := newBootstrapFixture(t)
	holder := bootstrapHolder(1)
	f.lend(t, holder, roleGPU, 1_000, bootstrapStart+1)
	f.atDay(bootstrapStart + 1)
	f.hub.enabled = false
	before, server := f.dump(), NewMsgServerImpl(f.k)
	_, err := server.AllocateBootstrap(f.ctx, &types.MsgAllocateBootstrap{})
	require.ErrorIs(t, err, types.ErrDisabled)
	_, err = server.RecallBootstrap(f.ctx, &types.MsgRecallBootstrap{})
	require.ErrorIs(t, err, types.ErrDisabled)
	_, err = server.RemoveBlacklistEntry(f.ctx, &types.MsgRemoveBlacklistEntry{})
	require.ErrorIs(t, err, types.ErrDisabled)
	require.ErrorIs(t, f.k.AllocateBootstrapFor(f.ctx, f.operator, holder, roleGPU, 1, bootstrapStart+9, 0), types.ErrDisabled)
	require.ErrorIs(t, f.k.RecallBootstrapFor(f.ctx, f.operator, holder, roleGPU, 1), types.ErrDisabled)
	_, err = f.k.ReplaceBootstrap(f.ctx, bootstrapRewardDay, "emission", holder, roleGPU, 1)
	require.ErrorIs(t, err, types.ErrDisabled)
	_, err = f.k.ReplaceBootstrapByDeposit(f.ctx, holder, roleGPU, 1)
	require.ErrorIs(t, err, types.ErrDisabled)
	// The hub asks without looking at the switch and gets "none".
	debit, err := f.k.SlashBootstrap(f.ctx, holder, roleGPU, 1, true)
	require.NoError(t, err)
	require.Zero(t, debit)
	require.Zero(t, f.held(t, holder, roleGPU))
	usable, err := f.k.UsableBootstrapOf(f.ctx, holder, roleGPU)
	require.NoError(t, err)
	require.Zero(t, usable)
	require.NoError(t, f.k.EndBlocker(f.ctx))
	require.Equal(t, before, f.dump())
}

func TestBootstrapExportAndReimport(t *testing.T) {
	f := newBootstrapFixture(t)
	for i := 0; i < 12; i++ {
		f.lend(t, bootstrapHolder(i), uint32(i%4)+1, 100+uint64(i), bootstrapStart+1+uint64(i%3))
	}
	_, err := f.k.ReplaceBootstrap(f.ctx, bootstrapRewardDay, "emission", bootstrapHolder(1), roleValidator, 50)
	require.NoError(t, err)
	_, err = f.k.SlashBootstrap(f.ctx, bootstrapHolder(4), roleGPU, 7, true)
	require.NoError(t, err)
	first, err := f.k.ExportGenesis(f.ctx)
	require.NoError(t, err)

	base := *f.hub.bootstrapFakeBase
	hub := &bootstrapFakeHub{bootstrapFakeBase: &base, busy: map[string]bool{}, bonds: map[string]uint64{}}
	k, ctx, _ := newBootstrapKeeper(t, &base, hub)
	ctx = ctx.WithBlockHeight(f.ctx.BlockHeight() + 1)
	require.NoError(t, k.InitGenesis(ctx, *first))
	second, err := k.ExportGenesis(ctx)
	require.NoError(t, err)
	want, err := first.Marshal()
	require.NoError(t, err)
	got, err := second.Marshal()
	require.NoError(t, err)
	require.Equal(t, want, got)

	// The derived rows are back: the loans expire on the new chain as well.
	ctx = ctx.WithBlockTime(time.Unix(int64((bootstrapStart+3)*bootstrapDaySeconds), 0))
	require.NoError(t, k.EndBlocker(ctx))
	require.NoError(t, k.EnsureBootstrapInvariant(ctx))
	pool, err := k.BootstrapPool.Get(ctx)
	require.NoError(t, err)
	require.Equal(t, shared.NewAmount(0), pool.Allocated)
	require.Equal(t, []types.BootstrapRoleUsage{{
		Role: types.StakeRole_STAKE_ROLE_GPU, Allocated: shared.NewAmount(0), Frozen: shared.NewAmount(7),
	}}, pool.RoleUsage, "only what the slash froze is left")
}

func TestGenesisRefusesABookThatDoesNotAddUp(t *testing.T) {
	f := newBootstrapFixture(t)
	f.lend(t, bootstrapHolder(1), roleChannel, 100, bootstrapStart+5)
	f.lend(t, bootstrapHolder(2), roleGPU, 50, bootstrapStart+5)
	_, err := f.k.SlashBootstrap(f.ctx, bootstrapHolder(3), roleGPU, 0, true)
	require.NoError(t, err)
	for name, mutate := range map[string]func(*types.GenesisState){
		"available":          func(gs *types.GenesisState) { gs.BootstrapPool.Available = shared.NewAmount(1) },
		"allocated":          func(gs *types.GenesisState) { gs.BootstrapPool.Allocated = shared.NewAmount(1) },
		"slot amount":        func(gs *types.GenesisState) { gs.BootstrapSlots[0].Amount = shared.NewAmount(1) },
		"zero slot":          func(gs *types.GenesisState) { gs.BootstrapSlots[0].Amount = shared.NewAmount(0) },
		"role":               func(gs *types.GenesisState) { gs.BootstrapSlots[0].Role = 9 },
		"negative role":      func(gs *types.GenesisState) { gs.BootstrapSlots[0].Role = -1 },
		"allocation id":      func(gs *types.GenesisState) { gs.BootstrapSlots[0].AllocationId = gs.NextAllocationId },
		"history sequence":   func(gs *types.GenesisState) { gs.BootstrapHistory[0].Sequence = gs.NextHistorySequence },
		"role usage":         func(gs *types.GenesisState) { gs.BootstrapPool.RoleUsage[0].Allocated = shared.NewAmount(1) },
		"missing role usage": func(gs *types.GenesisState) { gs.BootstrapPool.RoleUsage = gs.BootstrapPool.RoleUsage[:1] },
		"stake row":          func(gs *types.GenesisState) { gs.ChannelStakes[0].Bootstrap = shared.NewAmount(1) },
		"missing stake row":  func(gs *types.GenesisState) { gs.ChannelStakes = nil },
		"stake row without a slot": func(gs *types.GenesisState) {
			gs.GatewayStakes = []types.GatewayStake{{GatewayAddress: gs.BootstrapSlots[0].Address, Real: shared.NewAmount(0), Bootstrap: shared.NewAmount(1)}}
		},
		"fingerprint":        func(gs *types.GenesisState) { gs.Blacklist[0].KeyFingerprint = nil },
		"blacklisted holder": func(gs *types.GenesisState) { gs.Blacklist[0].Address = gs.BootstrapSlots[0].Address },
	} {
		t.Run(name, func(t *testing.T) {
			gs, err := f.k.ExportGenesis(f.ctx)
			require.NoError(t, err)
			mutate(gs)
			k, ctx, _ := newBootstrapKeeper(t, f.hub.bootstrapFakeBase, f.hub)
			require.ErrorIs(t, k.InitGenesis(ctx, *gs), types.ErrBootstrapBook)
		})
	}
}

func TestHistoryPages(t *testing.T) {
	f := newBootstrapFixture(t)
	for i := 0; i < 5; i++ {
		f.lend(t, bootstrapHolder(i%2), roleChannel, 1, bootstrapStart+5)
	}
	query := NewQueryServerImpl(f.k)
	var seen []uint64
	next := uint64(0)
	for {
		page, err := query.BootstrapHistory(f.ctx, &types.QueryBootstrapHistoryRequest{StartBefore: next, Limit: 2})
		require.NoError(t, err)
		for _, entry := range page.Entries {
			seen = append(seen, entry.Sequence)
		}
		if next = page.Next; next == 0 {
			break
		}
	}
	require.Equal(t, []uint64{5, 4, 3, 2, 1}, seen)
	page, err := query.BootstrapHistory(f.ctx, &types.QueryBootstrapHistoryRequest{Address: f.address(t, bootstrapHolder(1))})
	require.NoError(t, err)
	require.Len(t, page.Entries, 2)
	require.Zero(t, page.Next)
	require.Equal(t, shared.NewAmount(2), page.Entries[0].SlotAfter)
	_, err = query.BootstrapHistory(f.ctx, &types.QueryBootstrapHistoryRequest{Address: "nobody"})
	require.Error(t, err)
	pool, err := query.BootstrapPool(f.ctx, &types.QueryBootstrapPoolRequest{})
	require.NoError(t, err)
	require.Equal(t, shared.NewAmount(5), pool.Pool.Allocated)
}

// TestRandomBook drives every entry point and compares the book with a plain
// model after each step.
func TestRandomBook(t *testing.T) {
	roles := []uint32{roleGPU, roleValidator, roleGateway, roleChannel}
	for seed := int64(1); seed <= 8; seed++ {
		random := rand.New(rand.NewSource(seed))
		f := newBootstrapFixture(t, func(gs *types.GenesisState) {
			gs.Params.MaxBootstrapExpiriesPerBlock = 3
			gs.Params.BootstrapDailyAllocationCap = shared.NewAmount(bootstrapPoolSize / 4)
			for i := range gs.Params.BootstrapRoleCaps {
				gs.Params.BootstrapRoleCaps[i].Cap = shared.NewAmount(bootstrapPoolSize / 3)
			}
		})
		day, replaced, frozenTotal := bootstrapStart, uint64(0), uint64(0)
		for step := 0; step < 600; step++ {
			holder, role := bootstrapHolder(random.Intn(12)), roles[random.Intn(4)]
			amount := uint64(random.Intn(40_000))
			before := f.held(t, holder, role)
			switch random.Intn(9) {
			case 0, 1, 2:
				if err := f.k.AllocateBootstrapFor(f.ctx, f.operator, holder, role, amount, day+uint64(random.Intn(6)), oneCard(role)); err == nil {
					require.Equal(t, before+amount, f.held(t, holder, role))
				}
			case 3:
				busy := f.hub.busy[string(holder)] && (role == roleGPU || role == roleGateway)
				if random.Intn(3) == 0 {
					amount = before
				}
				usable, err := f.k.UsableBootstrapOf(f.ctx, holder, role)
				require.NoError(t, err)
				err = f.k.RecallBootstrapFor(f.ctx, f.operator, holder, role, amount)
				switch {
				case amount == 0 || before == 0 || busy && (amount < before || usable == 0):
					require.Error(t, err)
				case busy:
					require.NoError(t, err)
					require.Equal(t, before, f.held(t, holder, role))
					usable, err = f.k.UsableBootstrapOf(f.ctx, holder, role)
					require.NoError(t, err)
					require.Zero(t, usable)
				default:
					require.NoError(t, err)
					require.Equal(t, before-min(amount, before), f.held(t, holder, role))
				}
			case 4:
				if role == roleChannel {
					continue
				}
				used, err := f.k.ReplaceBootstrap(f.ctx, bootstrapRewardDay, "emission", holder, role, amount)
				require.NoError(t, err)
				require.Equal(t, min(amount, before), used)
				replaced += used
			case 5:
				taken, err := f.k.SlashBootstrap(f.ctx, holder, role, amount, random.Intn(25) == 0)
				require.NoError(t, err)
				require.Equal(t, min(amount, before), taken)
				frozenTotal += taken
			case 6:
				f.hub.busy[string(holder)] = random.Intn(2) == 0
			case 7:
				day += uint64(random.Intn(2))
				f.atDay(day)
			case 8:
				_, err := f.k.ReplaceBootstrapByDeposit(f.ctx, holder, role, amount)
				require.NoError(t, err)
			}
			require.NoError(t, f.k.EndBlocker(f.ctx))
			require.NoError(t, f.k.EnsureBootstrapInvariant(f.ctx), "seed %d step %d", seed, step)
			_, _, frozen := f.pool(t)
			require.Equal(t, frozenTotal, frozen)
			require.Equal(t, bootstrapPoolSize, f.hub.modules[types.BootstrapPoolModuleName])
			require.Equal(t, replaced, f.hub.modules[types.ModuleName]+f.hub.modules["service_bond"])
		}
		require.NotZero(t, replaced)
		require.NotZero(t, frozenTotal)
		exported, err := f.k.ExportGenesis(f.ctx)
		require.NoError(t, err)
		k, ctx, _ := newBootstrapKeeper(t, f.hub.bootstrapFakeBase, f.hub)
		ctx = ctx.WithBlockHeight(f.ctx.BlockHeight() + 1)
		require.NoError(t, k.InitGenesis(ctx, *exported))
	}
}

// TestBootstrapMessagesMatchTheWalletVectors holds the messages against
// testdata/stakebook/v1/wallet_messages_amino_v1.json of Wire bd1b1fa.
func TestBootstrapMessagesMatchTheWalletVectors(t *testing.T) {
	cdc := codec.NewLegacyAmino()
	types.RegisterLegacyAminoCodec(cdc)
	const operator, holder = "trueopen1rfjz7r3u8t65teavh5utquj3kwvsj983p3jclz", "trueopen1crqu9s7ychrv0jxfet9uenwwelgdr5knutsmxe"
	for want, msg := range map[string]sdk.Msg{
		`{"type":"trueopen/x/stakebook/MsgAllocateBootstrap","value":{"address":"` + holder + `","amount":{"atomic_units":"30000000000000"},"expiry_day":"21000","operator_address":"` + operator + `","role":2}}`: &types.MsgAllocateBootstrap{
			OperatorAddress: operator, Address: holder, Role: types.StakeRole_STAKE_ROLE_VALIDATOR, Amount: shared.NewAmount(30_000_000_000_000), ExpiryDay: 21_000,
		},
		`{"type":"trueopen/x/stakebook/MsgRecallBootstrap","value":{"address":"` + holder + `","amount":{"atomic_units":"1000000"},"operator_address":"` + operator + `","role":2}}`: &types.MsgRecallBootstrap{
			OperatorAddress: operator, Address: holder, Role: types.StakeRole_STAKE_ROLE_VALIDATOR, Amount: shared.NewAmount(1_000_000),
		},
	} {
		got, err := cdc.MarshalJSON(msg)
		require.NoError(t, err)
		sorted, err := sdk.SortJSON(got)
		require.NoError(t, err)
		require.True(t, json.Valid(sorted))
		require.Equal(t, want, string(sorted))
	}
}

// TestBarAfterSlashTellsTheHub has the hub follow a GPU slot that went with a slash of
// another role. A hub that fails changes nothing about the bar.
func TestBarAfterSlashTellsTheHub(t *testing.T) {
	for name, tc := range map[string]struct {
		gpu, refuse bool
		told        int
	}{
		"a GPU slot":      {gpu: true, told: 1},
		"no GPU slot":     {},
		"the hub refuses": {gpu: true, refuse: true},
	} {
		t.Run(name, func(t *testing.T) {
			f, holder := newBootstrapFixture(t), bootstrapHolder(1)
			f.lend(t, holder, uint32(types.StakeRole_STAKE_ROLE_VALIDATOR), 100, bootstrapStart+10)
			if tc.gpu {
				f.lend(t, holder, roleGPU, 50, bootstrapStart+10)
			}
			f.hub.told, f.hub.refuse = nil, tc.refuse
			f.k.barAfterSlash(f.ctx, holder, f.address(t, holder), blacklistReasonDoubleSign)
			require.Len(t, f.hub.told, tc.told)
			require.Zero(t, f.held(t, holder, roleGPU))
			require.Zero(t, f.held(t, holder, uint32(types.StakeRole_STAKE_ROLE_VALIDATOR)))
			barred, err := f.k.isBarred(f.ctx, holder)
			require.NoError(t, err)
			require.True(t, barred)
			require.NoError(t, f.k.EnsureBootstrapInvariant(f.ctx))
		})
	}
}
