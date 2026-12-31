package keeper

import (
	"bytes"
	"context"
	"fmt"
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
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	"github.com/stretchr/testify/require"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	"github.com/TrueOpen/node/x/issuance/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

func init() {
	sdk.GetConfig().SetBech32PrefixForAccount("trueopen", "trueopenpub")
}

const (
	mintLimit  = uint64(100)
	dailyLimit = uint64(250)
	minBurn    = uint64(5)
	day        = types.SecondsPerDay
)

// startTime is midnight UTC, so that a test can place itself in the day.
var (
	startTime = time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	startDay  = uint64(startTime.Unix()) / day
	moduleAcc = authtypes.NewModuleAddress(types.ModuleName)
	supplyKey = []byte("supply")
)

func addressOf(b byte) string { return sdk.AccAddress(bytes.Repeat([]byte{b}, 20)).String() }

// host stands in for x/bank and x/hub. Its balances are in the store, so that a cache
// context drops them like the real bank does.
type host struct {
	key     storetypes.StoreKey
	blocked string
	bridged bool
	// credited is what the books of the treasury were told.
	credited uint64
}

func (h *host) GetHubParams(sdk.Context) hubtypes.HubParamsSnapshot {
	return hubtypes.HubParamsSnapshot{BusinessDenom: hubtypes.DefaultBusinessDenom}
}

func (h *host) HasBridgeRoute(context.Context) (bool, error) { return h.bridged, nil }

func (h *host) CreditTreasuryMint(_ context.Context, amount uint64) error {
	h.credited += amount
	return nil
}

func (h *host) BlockedAddr(address sdk.AccAddress) bool {
	return address.String() == h.blocked || address.Equals(treasury)
}

func (h *host) read(ctx context.Context, key []byte) uint64 {
	return sdk.BigEndianToUint64(sdk.UnwrapSDKContext(ctx).KVStore(h.key).Get(key))
}

func (h *host) write(ctx context.Context, key []byte, value uint64) {
	sdk.UnwrapSDKContext(ctx).KVStore(h.key).Set(key, sdk.Uint64ToBigEndian(value))
}

func (h *host) GetSupply(ctx context.Context, denom string) sdk.Coin {
	return sdk.NewCoin(denom, sdkmath.NewIntFromUint64(h.read(ctx, supplyKey)))
}

func amountOf(coins sdk.Coins) uint64 {
	return coins.AmountOf(hubtypes.DefaultBusinessDenom).Uint64()
}

func (h *host) move(ctx context.Context, from, to sdk.AccAddress, amount uint64) error {
	if h.read(ctx, from) < amount {
		return sdkerrors.ErrInsufficientFunds
	}
	h.write(ctx, from, h.read(ctx, from)-amount)
	h.write(ctx, to, h.read(ctx, to)+amount)
	return nil
}

func (h *host) MintCoins(ctx context.Context, _ string, coins sdk.Coins) error {
	h.write(ctx, moduleAcc, h.read(ctx, moduleAcc)+amountOf(coins))
	h.write(ctx, supplyKey, h.read(ctx, supplyKey)+amountOf(coins))
	return nil
}

func (h *host) BurnCoins(ctx context.Context, _ string, coins sdk.Coins) error {
	h.write(ctx, moduleAcc, h.read(ctx, moduleAcc)-amountOf(coins))
	h.write(ctx, supplyKey, h.read(ctx, supplyKey)-amountOf(coins))
	return nil
}

func (h *host) SendCoinsFromModuleToAccount(ctx context.Context, _ string, to sdk.AccAddress, coins sdk.Coins) error {
	return h.move(ctx, moduleAcc, to, amountOf(coins))
}

func (h *host) SendCoinsFromModuleToModule(ctx context.Context, _, to string, coins sdk.Coins) error {
	return h.move(ctx, moduleAcc, authtypes.NewModuleAddress(to), amountOf(coins))
}

func (h *host) SendCoinsFromAccountToModule(ctx context.Context, from sdk.AccAddress, _ string, coins sdk.Coins) error {
	return h.move(ctx, from, moduleAcc, amountOf(coins))
}

type fixture struct {
	t     *testing.T
	ctx   sdk.Context
	k     Keeper
	msg   types.MsgServer
	query types.QueryServer
	host  *host
	key   storetypes.StoreKey
	alice string
	bob   string
}

func testParams() types.IssuanceParamsV1 {
	return types.IssuanceParamsV1{
		SchemaVersion: 1, MintLimit: shared.NewAmount(mintLimit),
		DailyMintLimit: shared.NewAmount(dailyLimit), MinBurnAmount: shared.NewAmount(minBurn),
	}
}

func emptyFixture(t *testing.T) *fixture {
	t.Helper()
	key, bankKey := storetypes.NewKVStoreKey(types.StoreKey), storetypes.NewKVStoreKey("fakebank")
	ctx := testutil.DefaultContextWithKeys(
		map[string]*storetypes.KVStoreKey{types.StoreKey: key, "fakebank": bankKey}, nil, nil,
	).WithBlockTime(startTime).WithBlockHeight(10).WithEventManager(sdk.NewEventManager())
	h := &host{key: bankKey}
	k := NewKeeper(runtime.NewKVStoreService(key), codec.NewProtoCodec(codectypes.NewInterfaceRegistry()),
		addresscodec.NewBech32Codec("trueopen"), Dependencies{Bank: h, Hub: h})
	return &fixture{t: t, ctx: ctx, k: k, msg: NewMsgServerImpl(k), query: NewQueryServerImpl(k), host: h, key: key, alice: addressOf(1), bob: addressOf(2)}
}

// newFixture starts with a supply of 0, like a new chain.
func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := emptyFixture(t)
	gs := types.DefaultGenesis()
	gs.Params = testParams()
	require.NoError(t, f.k.InitGenesis(f.ctx, *gs))
	return f
}

// out is the withdrawal_reference number n.
func out(n int) string { return fmt.Sprintf("6f9619ff-8b86-4d01-b42d-%012x", n) }

func (f *fixture) at(seconds uint64) {
	f.ctx = f.ctx.WithBlockTime(startTime.Add(time.Duration(seconds) * time.Second)).WithBlockHeight(f.ctx.BlockHeight() + 1)
}

func (f *fixture) mint(to string, amount uint64, reference string) error {
	return f.k.MintFor(f.ctx, 1, to, amount, reference)
}

func (f *fixture) mustMint(to string, amount uint64, reference string) {
	f.t.Helper()
	require.NoError(f.t, f.mint(to, amount, reference))
}

func (f *fixture) burn(from string, amount uint64, reference string) (uint64, error) {
	response, err := f.msg.Burn(f.ctx, &types.MsgBurn{BurnerAddress: from, Amount: shared.NewAmount(amount), WithdrawalReference: reference})
	if err != nil {
		return 0, err
	}
	return response.Sequence, nil
}

func (f *fixture) mustBurn(from string, amount uint64, reference string) uint64 {
	f.t.Helper()
	sequence, err := f.burn(from, amount, reference)
	require.NoError(f.t, err)
	return sequence
}

func (f *fixture) balance(address string) uint64 {
	f.t.Helper()
	parsed, err := sdk.AccAddressFromBech32(address)
	require.NoError(f.t, err)
	return f.host.read(f.ctx, parsed)
}

func (f *fixture) totals() types.IssuanceTotals {
	f.t.Helper()
	totals, err := f.k.Totals.Get(f.ctx)
	require.NoError(f.t, err)
	return totals
}

func (f *fixture) events(name string) int {
	count := 0
	for _, event := range f.ctx.EventManager().Events() {
		if event.Type == "issuance.v1."+name {
			count++
		}
	}
	return count
}

// dump is every row of the issuance store.
func dump(ctx sdk.Context, key storetypes.StoreKey) map[string]string {
	rows := map[string]string{}
	iterator := ctx.KVStore(key).Iterator(nil, nil)
	defer func() { _ = iterator.Close() }()
	for ; iterator.Valid(); iterator.Next() {
		rows[string(iterator.Key())] = string(iterator.Value())
	}
	return rows
}
