package keeper

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	sdkmath "cosmossdk.io/math"
	storetypes "cosmossdk.io/store/types"
	"github.com/cosmos/cosmos-sdk/codec"
	addresscodec "github.com/cosmos/cosmos-sdk/codec/address"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	"github.com/cosmos/cosmos-sdk/runtime"
	"github.com/cosmos/cosmos-sdk/testutil"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/address"
	"github.com/stretchr/testify/require"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/stakebook/types"
)

const (
	testDay = uint64(20_600)
	channel = types.StakeRole_STAKE_ROLE_CHANNEL
)

// fakeHost stands in for the auth, bank, hub, custody and gov keepers.
type fakeHost struct {
	enabled  bool
	balances map[string]uint64
	blocked  map[string]bool
	custody  map[string]bool
}

func moduleAddress(name string) sdk.AccAddress { return address.Module(name)[:20] }

func (f *fakeHost) GetModuleAddress(name string) sdk.AccAddress { return moduleAddress(name) }
func (f *fakeHost) GetHubParams(sdk.Context) hubtypes.HubParamsSnapshot {
	return hubtypes.HubParamsSnapshot{NativeTokenEnabled: f.enabled}
}
func (f *fakeHost) BlockedAddr(addr sdk.AccAddress) bool { return f.blocked[string(addr)] }
func (f *fakeHost) IsCustodyAccount(_ context.Context, addr sdk.AccAddress) (bool, error) {
	return f.custody[string(addr)], nil
}
func (f *fakeHost) IsProposalOpen(context.Context, uint64) (bool, error) { return false, nil }
func (f *fakeHost) GetBalance(_ context.Context, addr sdk.AccAddress, denom string) sdk.Coin {
	return sdk.NewCoin(denom, sdkmath.NewIntFromUint64(f.balances[string(addr)]))
}
func (f *fakeHost) move(from, to sdk.AccAddress, coins sdk.Coins) error {
	amount := coins.AmountOf(shared.NativeDenom).Uint64()
	if len(coins) != 1 || amount == 0 || f.balances[string(from)] < amount {
		return errors.New("insufficient funds")
	}
	f.balances[string(from)] -= amount
	f.balances[string(to)] += amount
	return nil
}
func (f *fakeHost) SendCoinsFromAccountToModule(_ context.Context, from sdk.AccAddress, module string, coins sdk.Coins) error {
	return f.move(from, moduleAddress(module), coins)
}
func (f *fakeHost) SendCoinsFromModuleToAccount(_ context.Context, module string, to sdk.AccAddress, coins sdk.Coins) error {
	return f.move(moduleAddress(module), to, coins)
}
func (f *fakeHost) SendCoinsFromModuleToModule(_ context.Context, from, to string, coins sdk.Coins) error {
	return f.move(moduleAddress(from), moduleAddress(to), coins)
}

type fixture struct {
	t    *testing.T
	k    Keeper
	ctx  sdk.Context
	key  *storetypes.KVStoreKey
	host *fakeHost
	msgs types.MsgServer
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	host := &fakeHost{enabled: true, balances: map[string]uint64{}, blocked: map[string]bool{string(moduleAddress(types.ModuleName)): true}, custody: map[string]bool{}}
	f := newFixtureWithHub(t, host, host)
	require.NoError(t, f.k.InitGenesis(f.ctx, *types.DefaultGenesis()))
	return f
}

func newFixtureWithHub(t *testing.T, host *fakeHost, hub types.HubKeeper) *fixture {
	t.Helper()
	key := storetypes.NewKVStoreKey(types.StoreKey)
	ctx := testutil.DefaultContextWithDB(t, key, storetypes.NewTransientStoreKey("t")).Ctx.WithBlockHeight(7)
	cdc := codec.NewProtoCodec(codectypes.NewInterfaceRegistry())
	k := NewKeeper(runtime.NewKVStoreService(key), cdc, addresscodec.NewBech32Codec("trueopen"), moduleAddress("gov"), host, host, hub)
	k.SetVotingReaders(host, host)
	f := &fixture{t: t, k: k, ctx: ctx, key: key, host: host, msgs: NewMsgServerImpl(k)}
	f.at(testDay, 100)
	return f
}

// at moves the clock to a second of a UTC day.
func (f *fixture) at(day, second uint64) {
	f.ctx = f.ctx.WithBlockTime(time.Unix(int64(day*secondsPerDay+second), 0).UTC())
}

func (f *fixture) account(i int, balance uint64) string {
	raw := sdk.AccAddress(address.Module(fmt.Sprintf("account-%d", i))[:20])
	f.host.balances[string(raw)] = balance
	text, err := f.k.addressCodec.BytesToString(raw)
	require.NoError(f.t, err)
	return text
}

func (f *fixture) balance(addr string) uint64 {
	raw, err := f.k.addressCodec.StringToBytes(addr)
	require.NoError(f.t, err)
	return f.host.balances[string(raw)]
}

// store returns every key and value the module holds.
func (f *fixture) store() map[string]string {
	rows := map[string]string{}
	iterator := f.ctx.KVStore(f.key).Iterator(nil, nil)
	defer func() { _ = iterator.Close() }()
	for ; iterator.Valid(); iterator.Next() {
		rows[string(iterator.Key())] = string(iterator.Value())
	}
	return rows
}

// requireRoundTrip exports the state, imports it into an empty store and
// compares the two stores key by key, indexes included.
func (f *fixture) requireRoundTrip() {
	f.t.Helper()
	exported, err := f.k.ExportGenesis(f.ctx)
	require.NoError(f.t, err)
	second := newFixtureWithHub(f.t, f.host, f.host)
	second.ctx = second.ctx.WithBlockHeight(f.ctx.BlockHeight() + 1) // a new chain starts above the exported heights
	require.NoError(f.t, second.k.InitGenesis(second.ctx, *exported))
	require.Equal(f.t, f.store(), second.store())
	again, err := second.k.ExportGenesis(second.ctx)
	require.NoError(f.t, err)
	first, err := f.k.cdc.MarshalJSON(exported)
	require.NoError(f.t, err)
	other, err := f.k.cdc.MarshalJSON(again)
	require.NoError(f.t, err)
	require.Equal(f.t, string(first), string(other))
}

func (f *fixture) deposit(depositor, beneficiary string, amount uint64) (*types.MsgDepositRealStakeResponse, error) {
	return f.msgs.DepositRealStake(f.ctx, &types.MsgDepositRealStake{
		DepositorAddress: depositor, Role: channel, Amount: shared.NewAmount(amount), BeneficiaryAddress: beneficiary,
	})
}

func (f *fixture) unbond(owner string, amount uint64) (*types.MsgRequestUnbondResponse, error) {
	return f.msgs.RequestUnbond(f.ctx, &types.MsgRequestUnbond{OwnerAddress: owner, Role: channel, Amount: shared.NewAmount(amount)})
}

func (f *fixture) withdraw(owner string) *types.MsgWithdrawUnbondedResponse {
	f.t.Helper()
	response, err := f.msgs.WithdrawUnbonded(f.ctx, &types.MsgWithdrawUnbonded{OwnerAddress: owner})
	require.NoError(f.t, err)
	return response
}

func (f *fixture) propose(channel, payer string) *types.MsgProposePayerResponse {
	f.t.Helper()
	response, err := f.msgs.ProposePayer(f.ctx, &types.MsgProposePayer{ChannelAddress: channel, PayerAddress: payer})
	require.NoError(f.t, err)
	return response
}

func (f *fixture) accept(channel, payer string) (*types.MsgAcceptPayerResponse, error) {
	return f.msgs.AcceptPayer(f.ctx, &types.MsgAcceptPayer{ChannelAddress: channel, PayerAddress: payer})
}

func (f *fixture) unbind(sender, channel, payer string) (*types.MsgUnbindPayerResponse, error) {
	return f.msgs.UnbindPayer(f.ctx, &types.MsgUnbindPayer{SenderAddress: sender, ChannelAddress: channel, PayerAddress: payer})
}

// bind offers and accepts, and returns the effective day.
func (f *fixture) bind(channel, payer string) uint64 {
	f.t.Helper()
	f.propose(channel, payer)
	response, err := f.accept(channel, payer)
	require.NoError(f.t, err)
	return response.EffectiveDay
}

func (f *fixture) slot(channel string) *types.QueryChannelSlotResponse {
	f.t.Helper()
	response, err := NewQueryServerImpl(f.k).ChannelSlot(f.ctx, &types.QueryChannelSlotRequest{ChannelAddress: channel})
	require.NoError(f.t, err)
	return response
}

func (f *fixture) reserve(payer string, day, amount uint64) (string, uint64) {
	f.t.Helper()
	channel, reserved, err := f.k.ReserveQuota(f.ctx, payer, day, amount)
	require.NoError(f.t, err)
	return channel, reserved
}

func (f *fixture) usage(channel string, day uint64) (used, reserved, highest uint64) {
	f.t.Helper()
	usage, _, err := f.k.channelUsage(f.ctx, channel, day)
	require.NoError(f.t, err)
	return usage.used, usage.reserved, usage.highest
}

func (f *fixture) endBlock() {
	f.t.Helper()
	require.NoError(f.t, f.k.pruneChannelUsage(f.ctx))
}

// requireVotingPower compares the voting snapshots with every stake.
func (f *fixture) requireVotingPower() {
	f.t.Helper()
	require.NoError(f.t, f.k.CheckVotingPower(f.ctx))
}

// sortByBytes puts addresses in store order, which is not that of their text.
func (f *fixture) sortByBytes(addresses []string) {
	slices.SortFunc(addresses, func(a, b string) int {
		left, err := f.k.addressCodec.StringToBytes(a)
		require.NoError(f.t, err)
		right, err := f.k.addressCodec.StringToBytes(b)
		require.NoError(f.t, err)
		return bytes.Compare(left, right)
	})
}
