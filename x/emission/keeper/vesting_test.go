package keeper

import (
	"context"
	"errors"
	"math"
	"math/rand"
	"testing"
	"time"

	"cosmossdk.io/collections"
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

	"github.com/TrueOpen/node/x/emission/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// vestingHost is a bank that only knows the vesting account and who it paid.
type vestingHost struct {
	*fakeHost
	vesting uint64
	paid    map[string]uint64
	blocked sdk.AccAddress
	refuse  bool
}

func (h *vestingHost) GetBalance(_ context.Context, addr sdk.AccAddress, denom string) sdk.Coin {
	amount := sdkmath.ZeroInt()
	if addr.Equals(h.GetModuleAddress(types.VestingModuleName)) && denom == types.NativeDenom {
		amount = sdkmath.NewIntFromUint64(h.vesting)
	}
	return sdk.NewCoin(denom, amount)
}

func (h *vestingHost) BlockedAddr(addr sdk.AccAddress) bool {
	return h.blocked != nil && addr.Equals(h.blocked)
}

func (h *vestingHost) SendCoinsFromModuleToAccount(_ context.Context, sender string, to sdk.AccAddress, coins sdk.Coins) error {
	amount := coins.AmountOf(types.NativeDenom).Uint64()
	if h.refuse || sender != types.VestingModuleName || len(coins) != 1 || amount > h.vesting {
		return errors.New("refused")
	}
	h.vesting -= amount
	h.paid[to.String()] += amount
	return nil
}

type vestingFixture struct {
	Keeper
	ctx  sdk.Context
	key  *storetypes.KVStoreKey
	host *vestingHost
}

func newVestingFixture(t *testing.T) *vestingFixture {
	t.Helper()
	key := storetypes.NewKVStoreKey(types.StoreKey)
	ctx := testutil.DefaultContextWithDB(t, key, storetypes.NewTransientStoreKey("t")).Ctx
	host := &vestingHost{fakeHost: &fakeHost{enabled: true, moved: map[string]uint64{}}, paid: map[string]uint64{}}
	cdc := codec.NewProtoCodec(codectypes.NewInterfaceRegistry())
	k := NewKeeper(runtime.NewKVStoreService(key), cdc, addresscodec.NewBech32Codec(sdk.GetConfig().GetBech32AccountAddrPrefix()),
		address.Module("gov")[:20], host, host, host, nil)
	return &vestingFixture{Keeper: k, ctx: ctx, key: key, host: host}
}

// start imports grants with the matching balance.
func (f *vestingFixture) start(t *testing.T, grants ...types.VestingGrant) {
	t.Helper()
	outstanding, err := types.VestingOutstanding(grants)
	require.NoError(t, err)
	f.host.vesting = outstanding
	require.NoError(t, f.InitGenesis(f.ctx, vestingGenesis(grants...)))
}

func vestingGenesis(grants ...types.VestingGrant) types.GenesisState {
	gs := types.DefaultGenesis()
	gs.VestingGrants = grants
	return *gs
}

func (f *vestingFixture) at(t *testing.T, value string) {
	t.Helper()
	now, err := time.Parse(time.RFC3339, value)
	require.NoError(t, err)
	f.ctx = f.ctx.WithBlockTime(now).WithEventManager(sdk.NewEventManager())
}

func (f *vestingFixture) dump() map[string]string {
	rows := map[string]string{}
	iterator := f.ctx.KVStore(f.key).Iterator(nil, nil)
	defer func() { _ = iterator.Close() }()
	for ; iterator.Valid(); iterator.Next() {
		rows[string(iterator.Key())] = string(iterator.Value())
	}
	return rows
}

func (f *vestingFixture) grant(t *testing.T, id uint64) types.VestingGrant {
	t.Helper()
	grant, err := f.VestingGrants.Get(f.ctx, id)
	require.NoError(t, err)
	return grant
}

func holder(b byte) sdk.AccAddress { return append(make([]byte, 19), b) }

func grantOf(t *testing.T, id uint64, beneficiary sdk.AccAddress, total uint64, start string, cliff, linear uint32) types.VestingGrant {
	t.Helper()
	at, err := time.Parse(time.RFC3339, start)
	require.NoError(t, err)
	return types.VestingGrant{
		Id: id, Category: types.VestingCategory_VESTING_CATEGORY_TEAM, BeneficiaryAddress: beneficiary.String(),
		Total: shared.NewAmount(total), StartTime: uint64(at.Unix()), CliffMonths: cliff, LinearMonths: linear, Released: shared.NewAmount(0),
	}
}

const month = uint64(35_000_000) * types.UTO1PerTO1

func TestClaimVestedFirstAndLastMonth(t *testing.T) {
	f := newVestingFixture(t)
	f.start(t, grantOf(t, 1, holder(1), 24*month, "2027-01-15T08:00:00Z", 12, 24))
	server := NewMsgServerImpl(f.Keeper)
	for _, tc := range []struct {
		now  string
		want uint64
	}{
		{"2027-01-15T08:00:00Z", 0},
		{"2028-01-15T08:00:00Z", 0}, // the end of the cliff
		{"2028-02-15T07:59:59Z", 0},
		{"2028-02-15T08:00:00Z", month},
		{"2028-02-15T08:00:00Z", 0}, // the same release again
		{"2028-05-20T00:00:00Z", 3 * month},
		{"2030-01-15T07:59:59Z", 19 * month},
		{"2030-01-15T08:00:00Z", month},
		{"2099-01-01T00:00:00Z", 0},
	} {
		f.at(t, tc.now)
		before := f.host.vesting
		res, err := server.ClaimVested(f.ctx, &types.MsgClaimVested{BeneficiaryAddress: holder(1).String(), GrantId: 1})
		require.NoError(t, err, tc.now)
		require.Equal(t, shared.NewAmount(tc.want), res.Amount, tc.now)
		require.Equal(t, before-tc.want, f.host.vesting)
		require.Equal(t, f.grant(t, 1).Released, res.Released)
		require.Equal(t, vestingStatus(tc.want != 0), res.Status)
		if tc.want == 0 {
			require.Empty(t, f.ctx.EventManager().Events())
			continue
		}
		require.Len(t, f.ctx.EventManager().Events(), 1)
		event, err := sdk.ParseTypedEvent(f.ctx.EventManager().ABCIEvents()[0])
		require.NoError(t, err)
		require.Equal(t, &types.EventVestingReleased{
			GrantId: 1, BeneficiaryAddress: holder(1).String(), Amount: res.Amount, Released: res.Released,
			SourceAddress: f.host.GetModuleAddress(types.VestingModuleName).String(),
		}, event)
	}
	require.Zero(t, f.host.vesting, "a fully released grant leaves nothing behind")
	require.Equal(t, 24*month, f.host.paid[holder(1).String()])
}

func TestClaimVestedMonthEnds(t *testing.T) {
	for start, releases := range map[string][]string{
		"2027-01-28T10:00:00Z": {"2027-02-28T10:00:00Z", "2027-03-28T10:00:00Z", "2027-04-28T10:00:00Z"},
		"2027-01-29T10:00:00Z": {"2027-02-28T10:00:00Z", "2027-03-29T10:00:00Z", "2027-04-29T10:00:00Z"},
		"2028-01-29T10:00:00Z": {"2028-02-29T10:00:00Z", "2028-03-29T10:00:00Z", "2028-04-29T10:00:00Z"},
		"2028-02-29T10:00:00Z": {"2028-03-29T10:00:00Z", "2028-04-29T10:00:00Z", "2028-05-29T10:00:00Z"},
		"2027-01-30T10:00:00Z": {"2027-02-28T10:00:00Z", "2027-03-30T10:00:00Z", "2027-04-30T10:00:00Z"},
		"2028-01-31T10:00:00Z": {"2028-02-29T10:00:00Z", "2028-03-31T10:00:00Z", "2028-04-30T10:00:00Z"},
		"2100-01-31T10:00:00Z": {"2100-02-28T10:00:00Z", "2100-03-31T10:00:00Z", "2100-04-30T10:00:00Z"}, // not a leap year
	} {
		f := newVestingFixture(t)
		f.start(t, grantOf(t, 1, holder(1), 100, start, 0, 3))
		for i, release := range releases {
			f.at(t, release)
			f.ctx = f.ctx.WithBlockTime(f.ctx.BlockTime().Add(-time.Second))
			amount, err := f.ClaimVestedFor(f.ctx, holder(1), 1)
			require.NoError(t, err)
			require.Zero(t, amount, "a second before %s", release)
			f.at(t, release)
			amount, err = f.ClaimVestedFor(f.ctx, holder(1), 1)
			require.NoError(t, err)
			require.Equal(t, []uint64{33, 33, 34}[i], amount, release)
		}
		require.Zero(t, f.host.vesting)
	}
}

func TestBeneficiaryChange(t *testing.T) {
	f := newVestingFixture(t)
	f.start(t, grantOf(t, 1, holder(1), 24, "2027-01-15T00:00:00Z", 0, 24), grantOf(t, 2, holder(1), 24, "2027-01-15T00:00:00Z", 0, 24))
	server := NewMsgServerImpl(f.Keeper)
	propose := func(from, to sdk.AccAddress) (shared.MutationStatusV1, error) {
		res, err := server.ProposeBeneficiary(f.ctx, &types.MsgProposeBeneficiary{BeneficiaryAddress: from.String(), GrantId: 1, NewBeneficiaryAddress: to.String()})
		if err != nil {
			return 0, err
		}
		return res.Status, nil
	}
	accept := func(by sdk.AccAddress) error {
		_, err := server.AcceptBeneficiary(f.ctx, &types.MsgAcceptBeneficiary{NewBeneficiaryAddress: by.String(), GrantId: 1})
		return err
	}
	f.at(t, "2027-02-15T00:00:00Z")

	_, err := propose(holder(9), holder(9))
	require.ErrorIs(t, err, types.ErrNotBeneficiary)
	require.ErrorIs(t, accept(holder(2)), types.ErrNotPendingBeneficiary)
	require.ErrorIs(t, accept(holder(1)), types.ErrNotPendingBeneficiary)

	status, err := propose(holder(1), holder(2))
	require.NoError(t, err)
	require.Equal(t, vestingStatus(true), status)
	status, err = propose(holder(1), holder(2))
	require.NoError(t, err)
	require.Equal(t, vestingStatus(false), status)
	require.Len(t, f.ctx.EventManager().Events(), 1)

	// While the change is pending only the current beneficiary is paid.
	_, err = f.ClaimVestedFor(f.ctx, holder(2), 1)
	require.ErrorIs(t, err, types.ErrNotBeneficiary)
	amount, err := f.ClaimVestedFor(f.ctx, holder(1), 1)
	require.NoError(t, err)
	require.Equal(t, uint64(1), amount)
	_, err = propose(holder(2), holder(3))
	require.ErrorIs(t, err, types.ErrNotBeneficiary)

	// A later proposal replaces the first one, and a withdrawn one is dead.
	_, err = propose(holder(1), holder(3))
	require.NoError(t, err)
	require.ErrorIs(t, accept(holder(2)), types.ErrNotPendingBeneficiary)
	status, err = propose(holder(1), holder(1))
	require.NoError(t, err)
	require.Equal(t, vestingStatus(true), status)
	require.Empty(t, f.grant(t, 1).PendingBeneficiaryAddress)
	require.ErrorIs(t, accept(holder(3)), types.ErrNotPendingBeneficiary)

	_, err = propose(holder(1), holder(3))
	require.NoError(t, err)
	f.at(t, "2027-04-15T00:00:00Z")
	require.NoError(t, accept(holder(3)))
	event, err := sdk.ParseTypedEvent(f.ctx.EventManager().ABCIEvents()[0])
	require.NoError(t, err)
	require.Equal(t, &types.EventBeneficiaryChanged{GrantId: 1, OldBeneficiaryAddress: holder(1).String(), NewBeneficiaryAddress: holder(3).String()}, event)
	require.ErrorIs(t, accept(holder(3)), types.ErrNotPendingBeneficiary, "a proposal is accepted once")

	// The old beneficiary has lost every right, the new one also gets what was
	// released before the change and never claimed.
	_, err = f.ClaimVestedFor(f.ctx, holder(1), 1)
	require.ErrorIs(t, err, types.ErrNotBeneficiary)
	_, err = propose(holder(1), holder(1))
	require.ErrorIs(t, err, types.ErrNotBeneficiary)
	amount, err = f.ClaimVestedFor(f.ctx, holder(3), 1)
	require.NoError(t, err)
	require.Equal(t, uint64(2), amount)

	// The other grant of the old beneficiary is untouched.
	require.Equal(t, holder(1).String(), f.grant(t, 2).BeneficiaryAddress)
	require.Equal(t, map[string][]uint64{holder(1).String(): {2}, holder(3).String(): {1}}, f.index(t))
}

func (f *vestingFixture) index(t *testing.T) map[string][]uint64 {
	t.Helper()
	index := map[string][]uint64{}
	require.NoError(t, f.VestingByBeneficiary.Walk(f.ctx, nil, func(key collections.Pair[[]byte, uint64]) (bool, error) {
		owner := sdk.AccAddress(key.K1()).String()
		index[owner] = append(index[owner], key.K2())
		return false, nil
	}))
	return index
}

func TestVestingRefusals(t *testing.T) {
	f := newVestingFixture(t)
	f.start(t, grantOf(t, 1, holder(1), 24, "2027-01-15T00:00:00Z", 0, 24))
	f.at(t, "2027-03-15T00:00:00Z")
	before := f.dump()
	server := NewMsgServerImpl(f.Keeper)

	_, err := f.ClaimVestedFor(f.ctx, holder(1), 7)
	require.ErrorIs(t, err, types.ErrGrantNotFound)
	require.ErrorIs(t, f.ProposeBeneficiaryFor(f.ctx, holder(1), 7, holder(2)), types.ErrGrantNotFound)
	require.ErrorIs(t, f.AcceptBeneficiaryFor(f.ctx, holder(1), 7), types.ErrGrantNotFound)
	_, err = f.ClaimVestedFor(f.ctx, nil, 1)
	require.ErrorIs(t, err, types.ErrNotBeneficiary)
	require.ErrorIs(t, f.ProposeBeneficiaryFor(f.ctx, holder(1), 1, nil), types.ErrInvalidBeneficiary)
	require.ErrorIs(t, f.AcceptBeneficiaryFor(f.ctx, nil, 1), types.ErrInvalidBeneficiary)
	_, err = server.ClaimVested(f.ctx, &types.MsgClaimVested{GrantId: 1})
	require.ErrorIs(t, err, types.ErrInvalidBeneficiary)
	_, err = server.ProposeBeneficiary(f.ctx, &types.MsgProposeBeneficiary{BeneficiaryAddress: holder(1).String(), GrantId: 1, NewBeneficiaryAddress: "cosmos1x"})
	require.ErrorIs(t, err, types.ErrInvalidBeneficiary)
	_, err = server.AcceptBeneficiary(f.ctx, &types.MsgAcceptBeneficiary{GrantId: 1})
	require.ErrorIs(t, err, types.ErrInvalidBeneficiary)

	// A refused payment leaves the grant as it was, even if the caller goes on.
	f.host.refuse = true
	_, err = f.ClaimVestedFor(f.ctx, holder(1), 1)
	require.ErrorContains(t, err, "refused")

	require.Equal(t, before, f.dump())
	require.Empty(t, f.ctx.EventManager().Events())
}

func TestVestingDisabledWritesNothing(t *testing.T) {
	f := newVestingFixture(t)
	f.start(t, grantOf(t, 1, holder(1), 24, "2027-01-15T00:00:00Z", 0, 24))
	f.at(t, "2028-01-15T00:00:00Z")
	require.NoError(t, f.ProposeBeneficiaryFor(f.ctx, holder(1), 1, holder(2)))
	f.at(t, "2028-01-15T00:00:00Z")
	f.host.enabled = false
	before := f.dump()
	server := NewMsgServerImpl(f.Keeper)
	_, err := server.ClaimVested(f.ctx, &types.MsgClaimVested{BeneficiaryAddress: holder(1).String(), GrantId: 1})
	require.ErrorIs(t, err, types.ErrDisabled)
	_, err = server.ProposeBeneficiary(f.ctx, &types.MsgProposeBeneficiary{BeneficiaryAddress: holder(1).String(), GrantId: 1, NewBeneficiaryAddress: holder(3).String()})
	require.ErrorIs(t, err, types.ErrDisabled)
	_, err = server.AcceptBeneficiary(f.ctx, &types.MsgAcceptBeneficiary{NewBeneficiaryAddress: holder(2).String(), GrantId: 1})
	require.ErrorIs(t, err, types.ErrDisabled)
	require.Equal(t, before, f.dump())
	require.Empty(t, f.ctx.EventManager().Events())
	require.Empty(t, f.host.paid)
}

func TestVestingGenesisRefusals(t *testing.T) {
	good := func() types.VestingGrant { return grantOf(t, 1, holder(1), 24, "2027-01-15T00:00:00Z", 12, 24) }
	for name, tc := range map[string]struct {
		balance uint64
		prepare func(*vestingFixture, *types.GenesisState)
		want    string
	}{
		"account short":       {23, nil, "the grants have 24 left to pay"},
		"account over":        {25, nil, "the grants have 24 left to pay"},
		"balance, no grant":   {24, func(_ *vestingFixture, gs *types.GenesisState) { gs.VestingGrants = nil }, "the grants have 0 left to pay"},
		"released not netted": {24, func(_ *vestingFixture, gs *types.GenesisState) { gs.VestingGrants[0].Released = shared.NewAmount(1) }, "have 23 left"},
		"duplicate id":        {48, func(_ *vestingFixture, gs *types.GenesisState) { gs.VestingGrants = append(gs.VestingGrants, good()) }, "duplicate key"},
		"invalid row":         {24, func(_ *vestingFixture, gs *types.GenesisState) { gs.VestingGrants[0].StartTime = 0 }, "vesting_grants[0]: start_time"},
		"sum overflows": {24, func(_ *vestingFixture, gs *types.GenesisState) {
			gs.VestingGrants = append(gs.VestingGrants, grantOf(t, 2, holder(1), math.MaxUint64, "2027-01-15T00:00:00Z", 12, 24))
		}, "exceeds uint64"},
		"other address prefix": {24, func(_ *vestingFixture, gs *types.GenesisState) {
			gs.VestingGrants[0].BeneficiaryAddress = sdk.MustBech32ifyAddressBytes("other", holder(1))
		}, "beneficiary_address"},
		"other pending prefix": {24, func(_ *vestingFixture, gs *types.GenesisState) {
			gs.VestingGrants[0].PendingBeneficiaryAddress = sdk.MustBech32ifyAddressBytes("other", holder(2))
		}, "pending_beneficiary_address"},
		"unpayable beneficiary": {24, func(f *vestingFixture, _ *types.GenesisState) { f.host.blocked = holder(1) }, "cannot receive coins"},
		"no balance access":     {24, func(f *vestingFixture, _ *types.GenesisState) { f.bankKeeper = f.host.fakeHost }, "reports no balances"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newVestingFixture(t)
			f.host.vesting = tc.balance
			gs := vestingGenesis(good())
			if tc.prepare != nil {
				tc.prepare(f, &gs)
			}
			require.ErrorContains(t, f.InitGenesis(f.ctx, gs), tc.want)
		})
	}
}

func TestVestingGrantsQuery(t *testing.T) {
	f := newVestingFixture(t)
	f.start(t,
		grantOf(t, 1, holder(1), 24, "2027-01-31T00:00:00Z", 0, 24),
		grantOf(t, 2, holder(2), 24, "2027-01-31T00:00:00Z", 12, 24),
		grantOf(t, 300, holder(1), 24, "2027-01-31T00:00:00Z", 0, 2),
	)
	f.at(t, "2027-02-28T00:00:00Z")
	_, err := f.ClaimVestedFor(f.ctx, holder(1), 1)
	require.NoError(t, err)
	f.at(t, "2027-04-01T00:00:00Z")
	server := NewQueryServerImpl(f.Keeper)
	unix := func(value string) uint64 {
		at, err := time.Parse(time.RFC3339, value)
		require.NoError(t, err)
		return uint64(at.Unix())
	}
	one := types.VestingGrantView{Grant: f.grant(t, 1), Claimable: shared.NewAmount(1), Locked: shared.NewAmount(22), NextReleaseTime: unix("2027-04-30T00:00:00Z")}
	two := types.VestingGrantView{Grant: f.grant(t, 2), Claimable: shared.NewAmount(0), Locked: shared.NewAmount(24), NextReleaseTime: unix("2028-02-29T00:00:00Z")}
	three := types.VestingGrantView{Grant: f.grant(t, 300), Claimable: shared.NewAmount(24), Locked: shared.NewAmount(0)}
	for beneficiary, want := range map[string][]types.VestingGrantView{
		"":                 {one, two, three},
		holder(1).String(): {one, three},
		holder(2).String(): {two},
		holder(3).String(): {},
	} {
		res, err := server.VestingGrants(f.ctx, &types.QueryVestingGrantsRequest{BeneficiaryAddress: beneficiary})
		require.NoError(t, err)
		require.Equal(t, want, res.Grants)
	}
	_, err = server.VestingGrants(f.ctx, &types.QueryVestingGrantsRequest{BeneficiaryAddress: "x"})
	require.ErrorIs(t, err, types.ErrInvalidBeneficiary)
}

// TestVestingRandomWalk mixes claims and changes of address over the life of
// several grants, moving the state through an export and import on the way.
func TestVestingRandomWalk(t *testing.T) {
	for seed := int64(1); seed <= 20; seed++ {
		random := rand.New(rand.NewSource(seed))
		f := newVestingFixture(t)
		var grants []types.VestingGrant
		var total uint64
		for id := uint64(1); id <= 4; id++ {
			amount := 1 + uint64(random.Int63n(int64(types.MaxSupply/4)))
			grants = append(grants, grantOf(t, id, holder(byte(1+random.Intn(3))), amount, "2027-08-31T17:30:00Z", uint32(random.Intn(13)), uint32(1+random.Intn(24))))
			total += amount
		}
		f.start(t, grants...)
		f.at(t, "2027-08-31T17:30:00Z")
		for step := 0; step < 400; step++ {
			f.ctx = f.ctx.WithBlockTime(f.ctx.BlockTime().Add(time.Duration(random.Int63n(int64(7 * 24 * time.Hour)))))
			id, who, other := uint64(1+random.Intn(4)), holder(byte(1+random.Intn(3))), holder(byte(1+random.Intn(3)))
			before := f.grant(t, id)
			owner := before.BeneficiaryAddress == who.String()
			switch random.Intn(4) {
			case 0, 1:
				paidBefore := f.host.paid[who.String()]
				amount, err := f.ClaimVestedFor(f.ctx, who, id)
				require.Equal(t, owner, err == nil)
				require.Equal(t, paidBefore+amount, f.host.paid[who.String()])
			case 2:
				require.Equal(t, owner, f.ProposeBeneficiaryFor(f.ctx, who, id, other) == nil)
			case 3:
				require.Equal(t, before.PendingBeneficiaryAddress == who.String(), f.AcceptBeneficiaryFor(f.ctx, who, id) == nil)
			}
			f.checkVesting(t, total)
			if step%100 == 50 {
				f = f.reimport(t)
				f.checkVesting(t, total)
			}
		}
		f.at(t, "2035-01-01T00:00:00Z")
		for id := uint64(1); id <= 4; id++ {
			owner, err := sdk.AccAddressFromBech32(f.grant(t, id).BeneficiaryAddress)
			require.NoError(t, err)
			_, err = f.ClaimVestedFor(f.ctx, owner, id)
			require.NoError(t, err)
			require.Equal(t, f.grant(t, id).Total, f.grant(t, id).Released)
		}
		require.Zero(t, f.host.vesting)
		f.checkVesting(t, total)
		f.reimport(t)
	}
}

// checkVesting holds after every step: the account covers the grants exactly,
// nothing is created or lost, nothing is paid ahead of the schedule, and the
// index names every grant once.
func (f *vestingFixture) checkVesting(t *testing.T, total uint64) {
	t.Helper()
	gs, err := f.ExportGenesis(f.ctx)
	require.NoError(t, err)
	outstanding, err := types.VestingOutstanding(gs.VestingGrants)
	require.NoError(t, err)
	require.Equal(t, outstanding, f.host.vesting)
	var paid uint64
	for _, amount := range f.host.paid {
		paid += amount
	}
	require.Equal(t, total, paid+f.host.vesting)
	want := map[string][]uint64{}
	for _, grant := range gs.VestingGrants {
		terms, released, err := grant.Schedule()
		require.NoError(t, err)
		_, err = terms.Claimable(released, f.ctx.BlockTime().Unix())
		require.NoError(t, err)
		want[grant.BeneficiaryAddress] = append(want[grant.BeneficiaryAddress], grant.Id)
	}
	require.Equal(t, want, f.index(t))
}

// reimport starts a new store from the export and compares every byte.
func (f *vestingFixture) reimport(t *testing.T) *vestingFixture {
	t.Helper()
	exported, err := f.ExportGenesis(f.ctx)
	require.NoError(t, err)
	next := newVestingFixture(t)
	next.ctx = next.ctx.WithBlockTime(f.ctx.BlockTime())
	next.host = f.host
	next.bankKeeper = f.host
	next.authKeeper = f.host
	next.hubKeeper = f.host
	require.NoError(t, next.InitGenesis(next.ctx, *exported))
	again, err := next.ExportGenesis(next.ctx)
	require.NoError(t, err)
	first, err := f.cdc.MarshalJSON(exported)
	require.NoError(t, err)
	second, err := f.cdc.MarshalJSON(again)
	require.NoError(t, err)
	require.Equal(t, string(first), string(second))
	require.Equal(t, f.dump(), next.dump())
	return next
}
