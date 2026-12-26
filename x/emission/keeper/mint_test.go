package keeper

import (
	"context"
	"errors"
	"testing"

	storetypes "cosmossdk.io/store/types"
	"github.com/cosmos/cosmos-sdk/codec"
	addresscodec "github.com/cosmos/cosmos-sdk/codec/address"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	"github.com/cosmos/cosmos-sdk/runtime"
	"github.com/cosmos/cosmos-sdk/testutil"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/address"
	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/emission/types"
	hubtypes "github.com/TrueOpen/node/x/hub/types"
)

type fakeHost struct {
	enabled bool
	supply  uint64
	moved   map[string]uint64
	failOn  string
}

func (f *fakeHost) GetModuleAddress(name string) sdk.AccAddress { return address.Module(name)[:20] }
func (f *fakeHost) GetHubParams(sdk.Context) hubtypes.HubParamsSnapshot {
	return hubtypes.HubParamsSnapshot{NativeTokenEnabled: f.enabled}
}
func (f *fakeHost) IssueNative(_ context.Context, amount uint64) error {
	f.supply += amount
	return nil
}
func (f *fakeHost) NativeSupply(context.Context) (uint64, error) { return f.supply, nil }
func (f *fakeHost) SendCoinsFromModuleToModule(_ context.Context, _, recipient string, coins sdk.Coins) error {
	if recipient == f.failOn {
		return errors.New("refused")
	}
	f.moved[recipient] += coins.AmountOf(types.NativeDenom).Uint64()
	return nil
}
func (f *fakeHost) SendCoinsFromModuleToAccount(context.Context, string, sdk.AccAddress, sdk.Coins) error {
	return nil
}

func newMintFixture(t *testing.T) (Keeper, sdk.Context, *fakeHost) {
	t.Helper()
	key := storetypes.NewKVStoreKey(types.StoreKey)
	ctx := testutil.DefaultContextWithDB(t, key, storetypes.NewTransientStoreKey("t")).Ctx
	host := &fakeHost{enabled: true, moved: map[string]uint64{}}
	cdc := codec.NewProtoCodec(codectypes.NewInterfaceRegistry())
	k := NewKeeper(runtime.NewKVStoreService(key), cdc, addresscodec.NewBech32Codec("trueopen"), address.Module("gov")[:20], host, host, host, nil)
	gs := types.DefaultGenesis()
	require.NoError(t, k.InitGenesis(ctx, *gs))
	return k, ctx, host
}

func ledgerTotals(t *testing.T, k Keeper, ctx sdk.Context) types.MintTotals {
	t.Helper()
	ledger, err := k.MintLedger.Get(ctx)
	require.NoError(t, err)
	totals, err := ledger.Totals()
	require.NoError(t, err)
	return totals
}

func TestMintKeepsTheLedger(t *testing.T) {
	k, ctx, host := newMintFixture(t)
	require.NoError(t, k.mint(ctx, types.MintSource_MINT_SOURCE_SUPPLY_SIDE, 1, 100, 0, types.ModuleName))
	require.NoError(t, k.mint(ctx, types.MintSource_MINT_SOURCE_OVERFLOW, 1, 10, 3, types.OverflowVaultModuleName))
	require.Equal(t, types.MintTotals{SupplySide: 110, BuilderSide: 3}, ledgerTotals(t, k, ctx))
	require.Equal(t, uint64(113), host.supply)
	require.Equal(t, uint64(13), host.moved[types.OverflowVaultModuleName])
	require.Len(t, ctx.EventManager().Events(), 2)
}

func TestMintRefusals(t *testing.T) {
	supply, builder := types.MintSource_MINT_SOURCE_SUPPLY_SIDE, types.MintSource_MINT_SOURCE_BUILDER_SIDE
	for name, tc := range map[string]struct {
		source          types.MintSource
		supply, builder uint64
		prepare         func(*fakeHost)
		want            string
	}{
		"genesis source":      {types.MintSource_MINT_SOURCE_GENESIS, 1, 0, nil, "cannot mint after genesis"},
		"wrong side":          {supply, 1, 1, nil, "builder amount"},
		"supply-side cap":     {supply, types.MaxSupplySideMint + 1, 0, nil, "supply-side"},
		"builder-side cap":    {builder, 0, types.MaxBuilderSideMint + 1, nil, "builder-side"},
		"no native token":     {supply, 1, 0, func(h *fakeHost) { h.enabled = false }, "disabled"},
		"supply above ledger": {supply, 1, 0, func(h *fakeHost) { h.supply = 1 }, "exceeds the minted total"},
	} {
		t.Run(name, func(t *testing.T) {
			k, ctx, host := newMintFixture(t)
			if tc.prepare != nil {
				tc.prepare(host)
			}
			before := host.supply
			require.ErrorContains(t, k.mint(ctx, tc.source, 1, tc.supply, tc.builder, types.ModuleName), tc.want)
			require.Equal(t, before, host.supply)
			require.Zero(t, ledgerTotals(t, k, ctx))
		})
	}
}
