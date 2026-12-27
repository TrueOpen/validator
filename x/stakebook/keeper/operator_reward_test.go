package keeper

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"testing"
	"time"

	"cosmossdk.io/collections"
	"cosmossdk.io/log"
	storetypes "cosmossdk.io/store/types"
	abci "github.com/cometbft/cometbft/abci/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/cosmos/cosmos-sdk/codec"
	addresscodec "github.com/cosmos/cosmos-sdk/codec/address"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	"github.com/cosmos/cosmos-sdk/runtime"
	"github.com/cosmos/cosmos-sdk/testutil"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/address"
	"github.com/stretchr/testify/require"

	emissionkeeper "github.com/TrueOpen/node/x/emission/keeper"
	emissiontypes "github.com/TrueOpen/node/x/emission/types"
	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/stakebook/types"
)

var _ types.RewardHistory = emissionkeeper.Keeper{}

// rewardBank lets x/emission issue coins on the bank of these tests.
type rewardBank struct{ *operatorHost }

func (b rewardBank) IssueNative(_ context.Context, amount uint64) error {
	b.money["supply"] += amount
	b.money[emissiontypes.ModuleName] += amount
	return nil
}
func (b rewardBank) NativeSupply(context.Context) (uint64, error) { return b.money["supply"], nil }

// rewardHub is a hub whose candidate pool has no snapshot yet.
type rewardHub struct {
	*operatorHost
	emissiontypes.HubPoolKeeper
}

func (rewardHub) GetCurrentCandidatePool(sdk.Context) (hubtypes.CandidatePoolSnapshotState, bool) {
	return hubtypes.CandidatePoolSnapshotState{}, false
}

// rewardStakes is the real keeper. A set refuse makes
// x/emission fail to open its day.
type rewardStakes struct {
	Keeper
	refuse *bool
}

func (s rewardStakes) ValidatorDaySnapshot(ctx context.Context, validator sdk.AccAddress) (uint64, uint64, string, uint32, error) {
	if *s.refuse {
		return 0, 0, "", 0, errors.New("refused")
	}
	return s.Keeper.ValidatorDaySnapshot(ctx, validator)
}

// rewardFixture runs the real x/emission keeper on the real stakes. Validators 1
// to n meet the threshold and sign every block.
type rewardFixture struct {
	*operatorFixture
	n       int
	rewards emissionkeeper.Keeper
	refuse  bool
}

func newRewardFixture(t *testing.T, n int) *rewardFixture {
	host := newOperatorHost()
	key, emissionKey := storetypes.NewKVStoreKey(types.StoreKey), storetypes.NewKVStoreKey(emissiontypes.StoreKey)
	ctx := testutil.DefaultContextWithKeys(map[string]*storetypes.KVStoreKey{key.Name(): key, emissionKey.Name(): emissionKey}, nil, nil)
	k, ctx := operatorKeeperOn(t, host, ctx, key)
	f := &rewardFixture{n: n, operatorFixture: operatorFixtureOn(t, host, k, ctx, key)}
	f.rewards = emissionkeeper.NewKeeper(runtime.NewKVStoreService(emissionKey), codec.NewProtoCodec(codectypes.NewInterfaceRegistry()),
		addresscodec.NewBech32Codec(sdk.GetConfig().GetBech32AccountAddrPrefix()), address.Module("gov")[:20],
		host, rewardBank{host}, rewardHub{operatorHost: host}, rewardStakes{k, &f.refuse})
	k.SetOperatorLinks(host, f.rewards)

	genesis := emissiontypes.DefaultGenesis()
	genesis.Bucket = emissiontypes.BucketState{
		Water: shared.NewAmount(0), SupplySideStandard: shared.NewAmount(13_440_000 * emissiontypes.UTO1PerTO1),
		BuilderSideStandard: shared.NewAmount(3_780_000 * emissiontypes.UTO1PerTO1), ValidatorFloor: shared.NewAmount(300_000 * emissiontypes.UTO1PerTO1),
		Day: opStartDay - 1, GenesisDay: opStartDay,
	}
	for i, category := range []emissiontypes.BuilderCategory{
		emissiontypes.BuilderCategory_BUILDER_CATEGORY_TEAM, emissiontypes.BuilderCategory_BUILDER_CATEGORY_INVESTOR,
		emissiontypes.BuilderCategory_BUILDER_CATEGORY_FOUNDATION,
	} {
		genesis.BuilderPayees = append(genesis.BuilderPayees, emissiontypes.BuilderPayee{Category: category, PayeeAddress: opAddr(200 + i).String()})
	}
	require.NoError(t, f.rewards.InitGenesis(f.ctx, *genesis))
	for validator := 1; validator <= n; validator++ {
		f.validator(validator, opThreshold)
	}
	return f
}

func (f *rewardFixture) block() {
	var votes []abci.VoteInfo
	for n := 1; n <= f.n; n++ {
		votes = append(votes, abci.VoteInfo{Validator: abci.Validator{Address: opAddr(n), Power: 1}, BlockIdFlag: cmtproto.BlockIDFlagCommit})
	}
	f.ctx = f.ctx.WithVoteInfos(votes)
	require.NoError(f, f.rewards.BeginBlocker(f.ctx))
	f.endBlock()
}

func (f *rewardFixture) claim(n int) uint64 {
	before := f.host.money[f.user(n)]
	response, err := emissionkeeper.NewMsgServerImpl(f.rewards).ClaimRewards(f.ctx, &emissiontypes.MsgClaimRewards{ClaimerAddress: f.user(n), MaxDays: 30})
	require.NoError(f, err)
	amount, err := shared.ParseAmount(response.Amount)
	require.NoError(f, err)
	require.Equal(f, before+amount, f.host.money[f.user(n)])
	return amount
}

// delegatorPart is what a closed day gives the delegators of validator 1.
func (f *rewardFixture) delegatorPart(day uint64) uint64 {
	row, err := f.rewards.ValidatorDayRewards.Get(f.ctx, collections.Join(day, f.user(1)))
	require.NoError(f, err)
	amount, err := shared.ParseAmount(row.DelegatorMinted)
	require.NoError(f, err)
	return amount
}

// mature runs days until the rewards of the one before the present day are due.
func (f *rewardFixture) mature() {
	params, err := f.rewards.Params.Get(f.ctx)
	require.NoError(f, err)
	for day := uint32(1); day < params.RewardDelayDays; day++ {
		f.pass(opDay)
		f.block()
		f.block()
	}
}

func partOf(amount, shares, total uint64) uint64 {
	return new(big.Int).Div(new(big.Int).Mul(units(amount), units(shares)), units(total)).Uint64()
}

func TestDelegationEarnsFromTheNextDay(t *testing.T) {
	f := newRewardFixture(t, 2)
	f.block()
	require.NoError(t, f.delegate(3, 1, 2*opThreshold))
	require.NoError(t, f.delegate(4, 1, opThreshold))
	f.pass(opDay)
	f.block()
	f.pass(opDay / 2)
	f.block()
	require.NoError(t, f.delegate(5, 1, opThreshold))
	f.pass(opDay / 2)
	f.block() // the second day is closed
	require.Zero(t, f.delegatorPart(opStartDay), "nothing on the day it was made")
	part := f.delegatorPart(opStartDay + 1)
	require.Positive(t, part)
	require.Zero(t, f.claim(3), "not matured")
	f.mature()
	require.Equal(t, partOf(part, 2, 3), f.claim(3))
	require.Equal(t, partOf(part, 1, 3), f.claim(4))
	require.Zero(t, f.claim(5), "delegated during the second day")
	require.Zero(t, f.claim(3), "paid once")
	require.Positive(t, f.claim(1))
}

// TestDayOpenedLateKeepsItsShares fails the first block of a day, whose
// transactions then move delegations before the day is opened in the second.
func TestDayOpenedLateKeepsItsShares(t *testing.T) {
	for name, everybody := range map[string]bool{"one leaves": false, "everybody leaves": true} {
		t.Run(name, func(t *testing.T) {
			f := newRewardFixture(t, 2)
			f.block()
			require.NoError(t, f.delegate(3, 1, 2*opThreshold))
			require.NoError(t, f.delegate(4, 1, opThreshold))
			f.pass(opDay)
			f.refuse = true
			strict := f.ctx.Logger()
			f.ctx = f.ctx.WithLogger(log.NewNopLogger())
			f.block()
			f.ctx = f.ctx.WithLogger(strict)
			has, err := f.rewards.ValidatorDayRewards.Has(f.ctx, collections.Join(opStartDay+1, f.user(1)))
			require.NoError(t, err)
			require.False(t, has, "the day is not open")

			require.NoError(t, f.undelegate(3, 1, 2*opThreshold))
			if everybody {
				require.NoError(t, f.redelegate(4, 1, 2, opThreshold))
			} else {
				require.NoError(t, f.delegate(5, 1, 3*opThreshold))
			}
			f.refuse = false
			f.pass(time.Second)
			f.block()
			row, err := f.rewards.ValidatorDayRewards.Get(f.ctx, collections.Join(opStartDay+1, f.user(1)))
			require.NoError(t, err)
			require.Equal(t, units(3*opThreshold).String(), row.TotalShares)
			require.Equal(t, shared.NewAmount(3*opThreshold), row.DelegatedTotal)
			require.Equal(t, shared.NewAmount(4*opThreshold), row.WeightedStake)

			f.pass(time.Second)
			f.block()
			f.pass(opDay)
			f.block()
			part := f.delegatorPart(opStartDay + 1)
			require.Positive(t, part)
			f.mature()
			require.Equal(t, partOf(part, 2, 3), f.claim(3))
			require.Equal(t, partOf(part, 1, 3), f.claim(4))
			require.Zero(t, f.claim(5))
		})
	}
}

// TestDelegationPaysTheValidator lets x/emission share out one day. One of n
// validators with equal own stake is filled to the delegation cap; want is how
// much more it earns than when nobody has delegations. With commission c it breaks
// even at 1/c validators, whatever part of the income is shared out evenly.
func TestDelegationPaysTheValidator(t *testing.T) {
	for _, tc := range []struct {
		validators int
		commission uint32
		want       float64
	}{
		{7, 500, -19.1}, {7, 1_000, -8.8}, {10, 1_000, 0}, {15, 500, -5.0}, {15, 1_000, 10.0},
		{20, 500, 0}, {20, 1_000, 16.7}, {21, 500, 0.8}, {21, 1_000, 17.7},
	} {
		t.Run(fmt.Sprintf("%d validators, %d bps", tc.validators, tc.commission), func(t *testing.T) {
			f := newRewardFixture(t, tc.validators)
			f.block()
			require.NoError(t, f.delegate(99, 1, 10*opThreshold))
			book := f.book(1)
			book.row.CommissionBps = tc.commission
			require.NoError(t, f.k.saveValidator(f.ctx, book))
			f.pass(opDay)
			f.block()
			f.pass(opDay / 2)
			f.block()
			f.pass(opDay / 2)
			f.block()
			income, own := uint64(0), uint64(0)
			for n := 1; n <= tc.validators; n++ {
				row, err := f.rewards.ValidatorDayRewards.Get(f.ctx, collections.Join(opStartDay+1, f.user(n)))
				require.NoError(t, err)
				minted, err := shared.ParseAmount(row.MintedAmount)
				require.NoError(t, err)
				income += minted
				if n == 1 {
					own = minted - f.delegatorPart(opStartDay+1)
				}
			}
			require.Positive(t, income)
			alone := float64(income) / float64(tc.validators)
			require.InDelta(t, tc.want, 100*(float64(own)/alone-1), 0.06)
		})
	}
}
