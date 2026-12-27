package keeper

import (
	"context"
	"encoding/binary"
	"fmt"
	"math/big"
	"math/rand"
	"strings"
	"testing"
	"time"

	"cosmossdk.io/collections"
	corestore "cosmossdk.io/core/store"
	storetypes "cosmossdk.io/store/types"
	"github.com/cosmos/cosmos-sdk/codec"
	addresscodec "github.com/cosmos/cosmos-sdk/codec/address"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	"github.com/cosmos/cosmos-sdk/runtime"
	"github.com/cosmos/cosmos-sdk/testutil"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/address"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	"github.com/TrueOpen/node/x/shared/modulekit"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/stakebook/types"
)

const (
	srcGPU       = types.VotingPowerSource_VOTING_POWER_SOURCE_GPU
	srcGateway   = types.VotingPowerSource_VOTING_POWER_SOURCE_GATEWAY
	srcSelf      = types.VotingPowerSource_VOTING_POWER_SOURCE_VALIDATOR_SELF
	srcGiven     = types.VotingPowerSource_VOTING_POWER_SOURCE_DELEGATION
	srcDelegated = types.VotingPowerSource_VOTING_POWER_SOURCE_DELEGATED_TO_VALIDATOR
	srcChannel   = types.VotingPowerSource_VOTING_POWER_SOURCE_CHANNEL

	voteRoutine = types.VoteTier_VOTE_TIER_ROUTINE
	voteHigh    = types.VoteTier_VOTE_TIER_HIGH
)

type (
	votingPruneKey = collections.Pair[uint64, votingKey]
	votingVoterKey = collections.Pair[uint64, string]
)

// votingHost stands in for x/hub, x/custody and x/gov.
type votingHost struct {
	enabled bool
	custody map[string]bool
	ended   map[uint64]bool
	govErr  error
	asked   int
}

func (h *votingHost) GetHubParams(sdk.Context) hubtypes.HubParamsSnapshot {
	return hubtypes.HubParamsSnapshot{NativeTokenEnabled: h.enabled}
}

func (h *votingHost) IsCustodyAccount(_ context.Context, addr sdk.AccAddress) (bool, error) {
	return h.custody[string(addr)], nil
}

func (h *votingHost) IsProposalOpen(_ context.Context, id uint64) (bool, error) {
	h.asked++
	return !h.ended[id], h.govErr
}

// votingWriteCounter counts the store writes of the keeper.
type votingWriteCounter struct {
	corestore.KVStoreService
	sets, deletes, gets, iterators int
}

type votingCountedStore struct {
	corestore.KVStore
	c *votingWriteCounter
}

func (w *votingWriteCounter) OpenKVStore(ctx context.Context) corestore.KVStore {
	return votingCountedStore{w.KVStoreService.OpenKVStore(ctx), w}
}
func (w *votingWriteCounter) reset() { w.sets, w.deletes, w.gets, w.iterators = 0, 0, 0, 0 }
func (s votingCountedStore) Get(key []byte) ([]byte, error) {
	s.c.gets++
	return s.KVStore.Get(key)
}
func (s votingCountedStore) Set(key, value []byte) error {
	s.c.sets++
	return s.KVStore.Set(key, value)
}
func (s votingCountedStore) Delete(key []byte) error {
	s.c.deletes++
	return s.KVStore.Delete(key)
}
func (s votingCountedStore) Iterator(start, end []byte) (corestore.Iterator, error) {
	s.c.iterators++
	return s.KVStore.Iterator(start, end)
}
func (s votingCountedStore) ReverseIterator(start, end []byte) (corestore.Iterator, error) {
	s.c.iterators++
	return s.KVStore.ReverseIterator(start, end)
}

type votingFixture struct {
	Keeper
	t      testing.TB
	ctx    sdk.Context
	host   *votingHost
	writes *votingWriteCounter
}

// newVotingFixture is a keeper at height 10 with an empty store.
func newVotingFixture(t testing.TB) *votingFixture {
	f := newBlankVotingFixture(t, 10)
	require.NoError(t, f.InitGenesis(f.ctx, *types.DefaultGenesis()))
	return f
}

func newBlankVotingFixture(t testing.TB, height int64) *votingFixture {
	t.Helper()
	key := storetypes.NewKVStoreKey(types.StoreKey)
	ctx := testutil.DefaultContextWithDB(t, key, storetypes.NewTransientStoreKey("voting")).Ctx.WithBlockHeight(height)
	ctx, _ = ctx.CacheContext() // block work runs on a cache of the store
	host := &votingHost{enabled: true, custody: map[string]bool{}, ended: map[uint64]bool{}}
	writes := &votingWriteCounter{KVStoreService: runtime.NewKVStoreService(key)}
	cdc := codec.NewProtoCodec(codectypes.NewInterfaceRegistry())
	k := NewKeeper(writes, cdc, addresscodec.NewBech32Codec("trueopen"), address.Module("gov")[:20], &bootstrapFakeBase{}, &bootstrapFakeBase{}, host)
	require.Error(t, k.CheckVotingWiring())
	k.SetVotingReaders(host, host)
	require.NoError(t, k.CheckVotingWiring())
	return &votingFixture{Keeper: k, t: t, ctx: ctx, host: host, writes: writes}
}

func voterAddr(n int) sdk.AccAddress {
	raw := make([]byte, 20)
	binary.BigEndian.PutUint64(raw, uint64(n))
	return raw
}

func (f *votingFixture) str(addr sdk.AccAddress) string {
	s, err := f.addressCodec.BytesToString(addr)
	require.NoError(f.t, err)
	return s
}

func (f *votingFixture) at(height int64) { f.ctx = f.ctx.WithBlockHeight(height) }

func (f *votingFixture) height() uint64 { return uint64(f.ctx.BlockHeight()) }

func (f *votingFixture) stake(holder sdk.AccAddress, source types.VotingPowerSource, power uint64) {
	f.t.Helper()
	require.NoError(f.t, f.onRealStakeChanged(f.ctx, holder, source, "", power, ""))
}

func (f *votingFixture) pool(validator sdk.AccAddress, power uint64, shares string) {
	f.t.Helper()
	require.NoError(f.t, f.onRealStakeChanged(f.ctx, validator, srcDelegated, "", power, shares))
}

func (f *votingFixture) delegate(delegator, validator sdk.AccAddress, shares string) {
	f.t.Helper()
	require.NoError(f.t, f.onRealStakeChanged(f.ctx, delegator, srcGiven, f.str(validator), 0, shares))
}

func (f *votingFixture) powerAt(holder sdk.AccAddress, height uint64) uint64 {
	f.t.Helper()
	power, err := f.VotingPowerAt(f.ctx, holder, height)
	require.NoError(f.t, err)
	return power
}

func (f *votingFixture) power(holder sdk.AccAddress) uint64 {
	f.t.Helper()
	return f.powerAt(holder, f.height())
}

func (f *votingFixture) total() uint64 {
	f.t.Helper()
	total, err := f.TotalVotingPowerAt(f.ctx, f.height())
	require.NoError(f.t, err)
	return total
}

func (f *votingFixture) voter(proposal uint64, holder sdk.AccAddress) VoterPower {
	f.t.Helper()
	power, err := f.ProposalVoterPower(f.ctx, proposal, holder)
	require.NoError(f.t, err)
	return power
}

func (f *votingFixture) activate() {
	f.t.Helper()
	require.NoError(f.t, f.StakeVotingActive.Set(f.ctx, true))
}

// propose creates a proposal whose first deposit starts its voting.
func (f *votingFixture) propose(id uint64, tier types.VoteTier) {
	f.t.Helper()
	require.NoError(f.t, f.SnapshotProposal(f.ctx, id, tier))
	require.NoError(f.t, f.StartProposalVoting(f.ctx, id))
}

func (f *votingFixture) prune() {
	f.t.Helper()
	require.NoError(f.t, f.pruneVotingCheckpoints(f.ctx))
}

func (f *votingFixture) rows() int {
	f.t.Helper()
	rows, err := modulekit.ExportRows(f.ctx, "rows", f.VotingCheckpoints)
	require.NoError(f.t, err)
	return len(rows)
}

func (f *votingFixture) queue() []string {
	f.t.Helper()
	keys := []string{}
	require.NoError(f.t, f.VotingPruneQueue.Walk(f.ctx, nil, func(key votingPruneKey) (bool, error) {
		keys = append(keys, fmt.Sprint(key.K1(), key.K2().K1(), key.K2().K2(), key.K2().K3(), key.K2().K4()))
		return false, nil
	}))
	return keys
}

func TestVotingSnapshotIsTheBlockBeforeTheProposal(t *testing.T) {
	f := newVotingFixture(t)
	early, late := voterAddr(1), voterAddr(2)
	f.stake(early, srcChannel, 100)

	f.at(11)
	f.stake(late, srcChannel, 1_000) // same block, ahead of the proposal
	f.propose(1, voteRoutine)
	f.stake(early, srcChannel, 5_000) // same block, after it

	f.at(12)
	f.stake(early, srcChannel, 0) // left right after
	f.stake(late, srcGateway, 9_000)

	vote, err := f.ProposalVotes.Get(f.ctx, 1)
	require.NoError(t, err)
	require.Equal(t, uint64(10), vote.SnapshotHeight)
	require.Equal(t, shared.NewAmount(100), vote.TotalPower)
	require.Equal(t, VoterPower{Own: 100}, f.voter(1, early))
	require.Equal(t, VoterPower{}, f.voter(1, late))
	require.Equal(t, uint64(10_000), f.power(late))
	require.Zero(t, f.power(early))
	require.Equal(t, uint64(10_000), f.total())
	require.Equal(t, uint64(6_000), func() uint64 { v, err := f.TotalVotingPowerAt(f.ctx, 11); require.NoError(t, err); return v }())
}

func TestVotingRuleIsFixedWhenVotingStarts(t *testing.T) {
	f := newVotingFixture(t)
	server := &queryServer{k: f.Keeper}
	tier := func(id uint64) *types.QueryProposalTierResponse {
		t.Helper()
		got, err := server.ProposalTier(f.ctx, &types.QueryProposalTierRequest{ProposalId: id})
		require.NoError(t, err)
		return got
	}
	setQuorums := func(low, high uint32) (types.VoteTierParams, types.VoteTierParams) {
		t.Helper()
		params, err := f.Params.Get(f.ctx)
		require.NoError(t, err)
		params.RoutineTier.QuorumBps, params.HighTier.QuorumBps = low, high
		require.NoError(t, f.Params.Set(f.ctx, params))
		return params.RoutineTier, params.HighTier
	}
	f.stake(voterAddr(1), srcChannel, 100)
	f.at(11)
	require.NoError(t, f.SnapshotProposal(f.ctx, 1, voteRoutine))
	require.NoError(t, f.SnapshotProposal(f.ctx, 2, voteHigh))
	created := tier(1).Vote
	require.Zero(t, created.TierParams)
	_, err := f.OverrideValidators(f.ctx, 1, voterAddr(1))
	require.ErrorIs(t, err, types.ErrProposalSnapshot, "no vote before voting starts")
	_, err = f.ProposalVoterPower(f.ctx, 1, voterAddr(1))
	require.ErrorIs(t, err, types.ErrProposalSnapshot)
	_, err = f.ProposalPassRule(f.ctx, 1)
	require.ErrorIs(t, err, types.ErrProposalSnapshot, "no tally with an empty rule")

	// During the deposit period a parameter change applies.
	f.at(12)
	low, high := setQuorums(1_111, 2_222)
	f.stake(voterAddr(1), srcChannel, 900)
	require.Equal(t, low, tier(1).Rule)
	require.Equal(t, high, tier(2).Rule)
	require.Zero(t, tier(1).Vote.TierParams)
	require.NoError(t, f.StartProposalVoting(f.ctx, 1))
	require.NoError(t, f.StartProposalVoting(f.ctx, 2))
	started := tier(1).Vote
	require.Equal(t, low, started.TierParams)
	started.TierParams = types.VoteTierParams{}
	require.Equal(t, created, started, "the snapshot is still the one of the creation")

	// During voting it does not, even if a later deposit calls again.
	f.at(13)
	newLow, _ := setQuorums(1, 2)
	f.activate()
	require.NoError(t, f.StartProposalVoting(f.ctx, 1))
	require.Equal(t, low, tier(1).Rule)
	require.Equal(t, low, tier(1).Vote.TierParams)
	require.Equal(t, high, tier(2).Rule)
	rule, err := f.ProposalPassRule(f.ctx, 1)
	require.NoError(t, err)
	require.Equal(t, low, rule)
	require.False(t, tier(1).Vote.StakeVoting, "a switch does not reach earlier proposals")

	require.ErrorIs(t, f.SnapshotProposal(f.ctx, 1, voteHigh), types.ErrProposalSnapshot)
	require.ErrorIs(t, f.SnapshotProposal(f.ctx, 3, types.VoteTier_VOTE_TIER_UNSPECIFIED), types.ErrProposalSnapshot)
	require.ErrorIs(t, f.SnapshotProposal(f.ctx.WithBlockHeight(0), 3, voteHigh), types.ErrProposalSnapshot)
	require.ErrorIs(t, f.StartProposalVoting(f.ctx, 3), types.ErrProposalSnapshot)
	f.propose(3, voteRoutine)
	require.True(t, tier(3).Vote.StakeVoting)
	require.Equal(t, newLow, tier(3).Rule)
	require.NoError(t, f.CloseProposal(f.ctx, 3))
	require.ErrorIs(t, f.StartProposalVoting(f.ctx, 3), types.ErrProposalSnapshot)
}

// A proposal exported during its deposit period still takes the rule in force
// when its voting starts.
func TestVotingRuleSurvivesGenesis(t *testing.T) {
	f := newVotingFixture(t)
	f.at(11)
	require.NoError(t, f.SnapshotProposal(f.ctx, 1, voteRoutine))
	f.propose(2, voteHigh)
	exported, err := f.ExportGenesis(f.ctx)
	require.NoError(t, err)
	exported.Params.RoutineTier.QuorumBps, exported.Params.HighTier.QuorumBps = 7, 8

	imported := newBlankVotingFixture(t, 12)
	require.NoError(t, imported.InitGenesis(imported.ctx, *exported))
	for id, quorum := range map[uint64]uint32{1: 7, 2: types.DefaultParams().HighTier.QuorumBps} {
		require.NoError(t, imported.StartProposalVoting(imported.ctx, id))
		vote, err := imported.ProposalVotes.Get(imported.ctx, id)
		require.NoError(t, err)
		require.Equal(t, quorum, vote.TierParams.QuorumBps)
	}
}

func TestVotingPowerSourcesAndTotal(t *testing.T) {
	f := newVotingFixture(t)
	v, d := voterAddr(1), voterAddr(2)
	require.NoError(t, f.OnServiceBondChanged(f.ctx, v, 1))
	f.stake(v, srcGateway, 10)
	f.stake(v, srcSelf, 100)
	f.stake(v, srcChannel, 1_000)
	f.pool(v, 10_000, "20000")
	f.delegate(d, v, "5000")
	f.stake(d, srcChannel, 7)

	require.Equal(t, uint64(11_111), f.power(v))
	require.Equal(t, uint64(2_507), f.power(d))
	require.Equal(t, uint64(11_118), f.total(), "the delegated total counts once")

	server := &queryServer{k: f.Keeper}
	got, err := server.VotingPower(f.ctx, &types.QueryVotingPowerRequest{Address: f.str(d)})
	require.NoError(t, err)
	require.Equal(t, &types.QueryVotingPowerResponse{
		Power: shared.NewAmount(2_507), Height: 10,
		Parts: []types.VotingPowerPart{{Source: srcGiven, Power: shared.NewAmount(2_500)}, {Source: srcChannel, Power: shared.NewAmount(7)}},
	}, got)

	f.at(11)
	f.propose(5, voteRoutine)
	f.at(12)
	f.stake(d, srcChannel, 70)
	got, err = server.VotingPower(f.ctx, &types.QueryVotingPowerRequest{Address: f.str(d), ProposalId: 5})
	require.NoError(t, err)
	require.Equal(t, uint64(10), got.Height)
	require.Equal(t, shared.NewAmount(2_507), got.Power)

	for _, req := range []*types.QueryVotingPowerRequest{nil, {Address: "x"}} {
		_, err = server.VotingPower(f.ctx, req)
		require.Equal(t, codes.InvalidArgument, status.Code(err))
	}
	_, err = server.VotingPower(f.ctx, &types.QueryVotingPowerRequest{Address: f.str(d), ProposalId: 6})
	require.Equal(t, codes.NotFound, status.Code(err))
	_, err = server.ProposalTier(f.ctx, nil)
	require.Equal(t, codes.InvalidArgument, status.Code(err))
	_, err = server.ProposalTier(f.ctx, &types.QueryProposalTierRequest{ProposalId: 6})
	require.Equal(t, codes.NotFound, status.Code(err))
}

// The stake books carry bootstrap funds and unbonding entries next to real
// stake. Only the real part is voting power, and CheckVotingPower reads the
// same fields, so it catches a caller that passes more.
func TestVotingIgnoresBootstrapUnbondingAndCustody(t *testing.T) {
	f := newVotingFixture(t)
	n, zero := shared.NewAmount, shared.NewAmount(0)
	out := []types.UnbondingEntry{{Id: 1, Amount: n(50), StartTime: 1, MatureTime: 2}}
	channel, gateway, validator, custody := voterAddr(1), voterAddr(2), voterAddr(3), voterAddr(4)
	require.NoError(t, f.ChannelStakes.Set(f.ctx, f.str(channel), types.ChannelStake{ChannelAddress: f.str(channel), Real: n(10), Bootstrap: n(900), Unbonding: out}))
	require.NoError(t, f.GatewayStakes.Set(f.ctx, f.str(gateway), types.GatewayStake{GatewayAddress: f.str(gateway), Real: zero, Bootstrap: n(900), Unbonding: out}))
	require.NoError(t, f.ValidatorStakes.Set(f.ctx, f.str(validator), types.ValidatorStake{
		ValidatorAddress: f.str(validator), SelfReal: n(30), SelfBootstrap: n(900), DelegatedTotal: zero, Unbonding: out,
	}))
	require.ErrorIs(t, f.CheckVotingPower(f.ctx), types.ErrVotingBook)
	f.stake(channel, srcChannel, 10)
	f.stake(gateway, srcGateway, 0)
	f.stake(validator, srcSelf, 30)
	require.NoError(t, f.CheckVotingPower(f.ctx))
	require.Equal(t, uint64(40), f.total())
	require.Zero(t, f.power(gateway))

	f.stake(channel, srcChannel, 10+900)
	require.ErrorIs(t, f.CheckVotingPower(f.ctx), types.ErrVotingBook, "bootstrap counted")
	f.stake(channel, srcChannel, 10)
	f.stake(gateway, srcGateway, 50)
	require.ErrorContains(t, f.CheckVotingPower(f.ctx), "have no stake", "unbonding counted")
	f.stake(gateway, srcGateway, 0)

	f.host.custody[string(custody)] = true
	before := f.rows()
	for _, source := range []types.VotingPowerSource{srcGPU, srcGateway, srcSelf, srcChannel} {
		f.stake(custody, source, 1_000)
	}
	f.pool(custody, 1_000, "1000")
	f.delegate(custody, validator, "1000")
	require.Equal(t, before, f.rows())
	require.Zero(t, f.power(custody))
	require.Equal(t, uint64(40), f.total())
	require.NoError(t, f.CheckVotingPower(f.ctx))
}

func TestVotingSlashReachesEveryDelegator(t *testing.T) {
	f := newVotingFixture(t)
	v, a, b := voterAddr(1), voterAddr(2), voterAddr(3)
	f.pool(v, 1_000, "1000")
	f.delegate(a, v, "667")
	f.delegate(b, v, "333")
	f.at(11)
	f.propose(1, voteRoutine)

	f.at(12)
	f.pool(v, 700, "1000")
	require.Equal(t, uint64(466), f.power(a)) // 466.9
	require.Equal(t, uint64(233), f.power(b)) // 233.1
	require.Equal(t, uint64(700), f.total())
	require.Equal(t, uint64(667), f.voter(1, a).Own, "the snapshot is before the slash")

	f.at(13)
	f.propose(2, voteRoutine)
	require.Equal(t, uint64(466), f.voter(2, a).Own)
	f.pool(v, 0, "1000")
	require.Zero(t, f.power(a))
	f.pool(v, 0, "0")
	require.Zero(t, f.power(a), "no shares in total, no division")
}

func TestVotingSharesUseLargeIntegers(t *testing.T) {
	f := newVotingFixture(t)
	v, a := voterAddr(1), voterAddr(2)
	largest := new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 256), big.NewInt(1))
	f.pool(v, ^uint64(0), largest.String())
	f.delegate(a, v, largest.String())
	require.Equal(t, ^uint64(0), f.power(a))

	require.ErrorIs(t, f.onRealStakeChanged(f.ctx, a, srcChannel, "", 1, ""), types.ErrInvalidVotingPower)
	tooLarge := new(big.Int).Add(largest, big.NewInt(1)).String()
	for _, shares := range []string{tooLarge, "-1", "+1", "01", "1.0", "x", strings.Repeat("9", 81)} {
		require.ErrorIs(t, f.onRealStakeChanged(f.ctx, a, srcGiven, f.str(v), 0, shares), types.ErrInvalidVotingPower, shares)
	}
}

func TestVotingRefusesMalformedChanges(t *testing.T) {
	f := newVotingFixture(t)
	a, v := voterAddr(1), f.str(voterAddr(2))
	for name, change := range map[string]struct {
		source    types.VotingPowerSource
		validator string
		power     uint64
		shares    string
	}{
		"no source":                   {0, "", 1, ""},
		"unknown source":              {7, "", 1, ""},
		"delegation with power":       {srcGiven, v, 1, "1"},
		"delegation to nobody":        {srcGiven, "", 0, "1"},
		"delegation to a non address": {srcGiven, "x", 0, "1"},
		"pool with a validator":       {srcDelegated, v, 1, "1"},
		"channel with shares":         {srcChannel, "", 1, "1"},
		"channel with a validator":    {srcChannel, v, 1, ""},
	} {
		t.Run(name, func(t *testing.T) {
			f.writes.reset()
			require.ErrorIs(t, f.onRealStakeChanged(f.ctx, a, change.source, change.validator, change.power, change.shares), types.ErrInvalidVotingPower)
			require.Zero(t, f.writes.sets+f.writes.deletes)
		})
	}
	require.ErrorIs(t, f.onRealStakeChanged(f.ctx, nil, srcGiven, "x", 0, "1"), types.ErrInvalidVotingPower)
}

func TestVotingOverrideTakesFromTheValidatorOnce(t *testing.T) {
	f := newVotingFixture(t)
	f.activate()
	v1, v2, a, b, plain := voterAddr(1), voterAddr(2), voterAddr(3), voterAddr(4), voterAddr(5)
	f.stake(v1, srcSelf, 50)
	f.pool(v1, 900, "1000")
	f.pool(v2, 100, "100")
	f.delegate(a, v1, "501")
	f.delegate(a, v2, "100")
	f.delegate(b, v1, "499")
	f.stake(a, srcChannel, 3)
	f.stake(plain, srcChannel, 4)
	f.at(11)
	f.propose(1, voteHigh)
	f.propose(2, voteHigh)
	f.at(12)
	// What happens after the snapshot changes nothing.
	f.delegate(a, v2, "0")
	f.pool(v2, 0, "0")
	f.pool(v1, 1, "1000")

	require.Equal(t, VoterPower{Own: 50, Self: 50, Delegated: 900}, f.voter(1, v1))
	taken, err := f.OverrideValidators(f.ctx, 1, a)
	require.NoError(t, err)
	require.ElementsMatch(t, []DelegationPower{{f.str(v1), 450}, {f.str(v2), 100}}, taken)
	again, err := f.OverrideValidators(f.ctx, 1, a)
	require.NoError(t, err)
	require.Empty(t, again)
	taken, err = f.OverrideValidators(f.ctx, 1, plain)
	require.NoError(t, err)
	require.Empty(t, taken)

	require.Equal(t, uint64(553), f.voter(1, a).Total())
	require.Equal(t, VoterPower{Own: 50, Self: 50, Delegated: 900, Overridden: 450}, f.voter(1, v1))
	require.Equal(t, uint64(500), f.voter(1, v1).Total())
	require.Zero(t, f.voter(1, v2).Total())
	require.Equal(t, uint64(950), f.voter(2, v1).Total(), "another proposal is untouched")

	_, err = f.OverrideValidators(f.ctx, 1, b)
	require.NoError(t, err)
	require.Equal(t, uint64(51), f.voter(1, v1).Total(), "the rounding dust stays with the validator")
	sum := f.voter(1, v1).Total() + f.voter(1, v2).Total() + f.voter(1, a).Total() + f.voter(1, b).Total() + f.voter(1, plain).Total()
	vote, err := f.ProposalVotes.Get(f.ctx, 1)
	require.NoError(t, err)
	require.Equal(t, shared.NewAmount(sum), vote.TotalPower)

	_, err = f.OverrideValidators(f.ctx, 9, a)
	require.ErrorIs(t, err, types.ErrProposalSnapshot)
	require.NoError(t, f.CloseProposal(f.ctx, 1))
	_, err = f.OverrideValidators(f.ctx, 1, b)
	require.ErrorIs(t, err, types.ErrProposalSnapshot)
	_, err = f.ProposalVoterPower(f.ctx, 1, b)
	require.ErrorIs(t, err, types.ErrProposalSnapshot)
	require.ErrorIs(t, f.RestoreProposalVoter(f.ctx, 1, b, nil), types.ErrProposalSnapshot)
}

func TestVotingSelfDelegationCountsOnce(t *testing.T) {
	f := newVotingFixture(t)
	f.activate()
	v := voterAddr(1)
	f.pool(v, 100, "100")
	f.delegate(v, v, "40")
	require.Equal(t, uint64(100), f.power(v))
	f.at(11)
	f.propose(1, voteRoutine)
	taken, err := f.OverrideValidators(f.ctx, 1, v)
	require.NoError(t, err)
	require.Empty(t, taken)
	require.Equal(t, uint64(100), f.voter(1, v).Total())
}

func TestVotingOverrideIsOffWhileValidatorsVoteEqually(t *testing.T) {
	f := newVotingFixture(t)
	v, a := voterAddr(1), voterAddr(2)
	f.pool(v, 100, "100")
	f.delegate(a, v, "40")
	f.at(11)
	f.propose(1, voteRoutine)
	f.writes.reset()
	taken, err := f.OverrideValidators(f.ctx, 1, a)
	require.NoError(t, err)
	require.Empty(t, taken)
	require.NoError(t, f.RestoreProposalVoter(f.ctx, 1, a, nil))
	require.Zero(t, f.writes.sets)
}

// The total has to be there at the end of every block for 14 days.
func TestStakeVotingWaitsForTheStakeToStay(t *testing.T) {
	const days = 24 * time.Hour
	f := newVotingFixture(t)
	threshold, err := shared.ParseAmount(types.DefaultParams().StakeVotingActivationTotal)
	require.NoError(t, err)
	require.EqualValues(t, 14, types.DefaultParams().StakeVotingActivationDays)
	start := time.Unix(1_800_000_000, 0).UTC()
	block := func(after time.Duration) (active bool) {
		t.Helper()
		f.at(f.ctx.BlockHeight() + 1)
		f.ctx = f.ctx.WithBlockTime(start.Add(after))
		require.NoError(t, f.EndBlocker(f.ctx))
		active, err := f.StakeVotingActive.Get(f.ctx)
		require.NoError(t, err)
		return active
	}
	since := func() uint64 {
		t.Helper()
		var state types.GenesisState
		require.NoError(t, f.exportVoting(f.ctx, &state))
		return state.StakeVotingSinceTime
	}
	whale := voterAddr(1)
	f.stake(whale, srcChannel, threshold-1)
	require.False(t, block(0))
	require.Zero(t, since())
	f.stake(whale, srcChannel, threshold)
	require.False(t, block(1*days))
	require.Equal(t, uint64(start.Add(1*days).Unix()), since())
	require.False(t, block(15*days-time.Second))
	f.stake(whale, srcChannel, threshold-1)
	require.False(t, block(15*days), "one block below starts it again")
	require.Zero(t, since())
	f.stake(whale, srcChannel, threshold)
	require.False(t, block(16*days))

	// An export keeps the count.
	var state types.GenesisState
	require.NoError(t, f.exportVoting(f.ctx, &state))
	copied := newBlankVotingFixture(t, f.ctx.BlockHeight()+1)
	genesis := types.DefaultGenesis()
	genesis.StakeVotingSinceTime, genesis.VotingCheckpoints, genesis.VotingTotalCheckpoints = state.StakeVotingSinceTime, state.VotingCheckpoints, state.VotingTotalCheckpoints
	require.NoError(t, copied.importVoting(copied.ctx, *genesis))
	kept, err := copied.StakeVotingSinceTime.Get(copied.ctx)
	require.NoError(t, err)
	require.Equal(t, uint64(start.Add(16*days).Unix()), kept)
	require.True(t, genesis.Issued())
	require.NoError(t, genesis.Validate())
	genesis.StakeVotingActive = true
	require.ErrorContains(t, genesis.Validate(), "stake_voting_since_time")

	require.False(t, block(30*days-time.Second))
	f.ctx = f.ctx.WithEventManager(sdk.NewEventManager())
	require.True(t, block(30*days))
	require.Len(t, f.ctx.EventManager().Events(), 1)
	require.Zero(t, since())
	f.stake(whale, srcChannel, 0)
	require.True(t, block(31*days), "not reversed")
	require.Len(t, f.ctx.EventManager().Events(), 1)
}

func TestVotingWritesNothingWithoutTheNativeToken(t *testing.T) {
	f := newVotingFixture(t)
	f.host.enabled = false
	f.writes.reset()
	require.NoError(t, f.OnServiceBondChanged(f.ctx, voterAddr(1), 5))
	require.NoError(t, f.onRealStakeChanged(f.ctx, voterAddr(1), srcChannel, "", 5, ""))
	f.propose(1, voteRoutine)
	require.NoError(t, f.CloseProposal(f.ctx, 1))
	require.NoError(t, f.EndBlocker(f.ctx))
	require.Zero(t, f.writes.sets+f.writes.deletes)
}

func TestVotingPruneKeepsWhatOpenProposalsRead(t *testing.T) {
	f := newVotingFixture(t)
	f.activate()
	v, a, gone := voterAddr(1), voterAddr(2), voterAddr(3)
	change := func(n uint64) {
		f.stake(a, srcChannel, n)
		f.pool(v, 100*n, fmt.Sprint(100*n))
		f.delegate(a, v, fmt.Sprint(10*n))
	}
	f.stake(gone, srcChannel, 77)
	change(10)
	f.at(11)
	f.propose(1, voteRoutine) // reads height 10
	f.stake(gone, srcChannel, 0)
	for h := int64(12); h < 40; h++ {
		f.at(h)
		change(uint64(h))
		if h == 20 {
			f.propose(2, voteRoutine) // reads height 19
		}
		f.prune()
		require.Equal(t, uint64(110), f.voter(1, a).Own)
		require.Equal(t, uint64(1_000), f.voter(1, v).Delegated)
		require.Equal(t, uint64(77), f.voter(1, gone).Own)
	}
	before := f.rows()
	_, err := f.OverrideValidators(f.ctx, 1, a)
	require.NoError(t, err)

	f.host.ended[2] = true // held back by proposal 1
	f.prune()
	require.Equal(t, before, f.rows())
	f.host.ended[2] = false
	require.NoError(t, f.CloseProposal(f.ctx, 1))
	require.NoError(t, f.CloseProposal(f.ctx, 1))
	require.NoError(t, f.CloseProposal(f.ctx, 99))
	f.prune()
	require.Less(t, f.rows(), before)
	require.Equal(t, uint64(19*11), f.voter(2, a).Own)
	require.Zero(t, f.voter(2, gone).Own)
	_, err = f.VotingPowerAt(f.ctx, a, 18)
	require.ErrorIs(t, err, types.ErrVotingPowerUnavailable, "a pruned height is refused, not read as zero")
	_, err = f.TotalVotingPowerAt(f.ctx, f.height()+1)
	require.ErrorIs(t, err, types.ErrVotingPowerUnavailable)
	_, err = f.ProposalVotes.Get(f.ctx, 1)
	require.NoError(t, err, "the tally stays")
	validatorVotes, err := modulekit.ExportRows(f.ctx, "votes", f.ProposalValidatorVotes)
	require.NoError(t, err)
	require.Empty(t, validatorVotes)

	f.host.ended[2] = true // cancelled: x/gov calls no hook
	f.at(41)
	f.prune()
	require.Equal(t, 3, f.rows(), "one row for each live stake, none for the one that left")
	require.Empty(t, f.queue())
	totals, err := modulekit.ExportRows(f.ctx, "totals", f.VotingTotalCheckpoints)
	require.NoError(t, err)
	require.Len(t, totals, 1)
	require.Equal(t, uint64(39*11), f.power(a))
}

func TestVotingPruneIsBounded(t *testing.T) {
	f := newVotingFixture(t)
	f.activate()
	const holders = 450
	v := voterAddr(1)
	f.pool(v, holders, fmt.Sprint(holders))
	for i := range holders {
		f.delegate(voterAddr(10+i), v, "1")
	}
	f.at(11)
	f.propose(1, voteRoutine)
	for i := range holders {
		_, err := f.OverrideValidators(f.ctx, 1, voterAddr(10+i))
		require.NoError(t, err)
	}
	require.Zero(t, f.voter(1, v).Total())
	f.at(12)
	for i := range holders {
		f.delegate(voterAddr(10+i), v, "0")
	}
	f.pool(v, 0, "0")
	require.Equal(t, 2*holders+2, f.rows())
	f.host.ended[1] = true
	for block := int64(13); f.rows() > 0; block++ {
		require.Less(t, block, int64(20))
		f.at(block)
		f.writes.reset()
		f.prune()
		require.LessOrEqual(t, f.writes.deletes, 4*maxVotingPrunePerBlock+10)
		require.Zero(t, f.power(voterAddr(10)), "half pruned reads the same")
	}
	voters := 0
	require.NoError(t, f.ProposalVoters.Walk(f.ctx, nil, func(votingVoterKey, govv1.Vote) (bool, error) { voters++; return false, nil }))
	require.Zero(t, voters)

	// Many ended proposals: a bounded number of lookups in one block.
	for id := uint64(100); id < 125; id++ {
		f.propose(id, voteRoutine)
		f.host.ended[id] = true
	}
	f.host.asked = 0
	f.prune()
	require.Equal(t, maxProposalChecksPerBlock, f.host.asked)
	f.host.govErr = fmt.Errorf("gov store")
	require.ErrorContains(t, f.pruneVotingCheckpoints(f.ctx), "gov store")
}

// The number of writes and reads must not depend on the number of stakers.
func TestVotingCostPerChange(t *testing.T) {
	for _, delegators := range []int{10, 20_000} {
		f := newVotingFixture(t)
		f.activate()
		v := voterAddr(1)
		started := time.Now()
		f.pool(v, uint64(delegators)*1_000, fmt.Sprint(delegators*1_000))
		for i := range delegators {
			f.delegate(voterAddr(10+i), v, "1000")
			f.stake(voterAddr(10+i), srcChannel, 5)
		}
		t.Logf("%d stake changes in one block took %s", 2*delegators, time.Since(started))
		cost := func(what string, wantSets int, run func()) {
			f.writes.reset()
			run()
			t.Logf("%d delegators, %s: %d sets, %d deletes, %d gets, %d iterators", delegators, what, f.writes.sets, f.writes.deletes, f.writes.gets, f.writes.iterators)
			require.Equal(t, wantSets, f.writes.sets, what)
			require.Zero(t, f.writes.deletes, what)
			require.LessOrEqual(t, f.writes.gets+f.writes.iterators, 16, what)
		}
		someone := voterAddr(10 + delegators/2)
		f.at(11)
		cost("first stake of an address", 2, func() { f.stake(voterAddr(5), srcChannel, 9) })
		cost("change of a stake", 3, func() { f.stake(someone, srcChannel, 9) })
		cost("second change in the block", 2, func() { f.stake(someone, srcChannel, 8) })
		cost("unchanged stake", 0, func() { f.stake(someone, srcChannel, 8) })
		cost("full exit", 4, func() { f.stake(voterAddr(11), srcChannel, 0) })
		cost("delegation, both calls", 5, func() {
			f.delegate(someone, v, "2000")
			f.pool(v, uint64(delegators)*1_000+1_000, fmt.Sprint(delegators*1_000+1_000))
		})
		f.at(12)
		cost("slash of all delegators", 3, func() { f.pool(v, uint64(delegators)*900, fmt.Sprint(delegators*1_000+1_000)) })
		f.at(13)
		cost("proposal", 2, func() { require.NoError(t, f.SnapshotProposal(f.ctx, 1, voteRoutine)) })
		cost("start of voting", 1, func() { require.NoError(t, f.StartProposalVoting(f.ctx, 1)) })
		cost("query of one address", 0, func() { f.voter(1, someone) })
		cost("override", 2, func() {
			_, err := f.OverrideValidators(f.ctx, 1, someone)
			require.NoError(t, err)
		})
	}
}

func TestVotingGenesisRoundTrip(t *testing.T) {
	f := newVotingFixture(t)
	f.activate()
	rng := rand.New(rand.NewSource(7))
	v := voterAddr(1)
	for h := int64(11); h < 60; h++ {
		f.at(h)
		if h == 20 || h == 40 {
			f.propose(uint64(h), voteRoutine)
			_, err := f.OverrideValidators(f.ctx, uint64(h), voterAddr(10))
			require.NoError(t, err)
		}
		n := uint64(rng.Intn(4)) * 100
		f.stake(voterAddr(2+rng.Intn(4)), srcChannel, n)
		f.stake(voterAddr(2+rng.Intn(4)), srcChannel, uint64(rng.Intn(2)))
		f.pool(v, 1_000+n, "1000")
		f.delegate(voterAddr(10), v, fmt.Sprint(100+n))
		f.prune()
	}
	exported, err := f.ExportGenesis(f.ctx)
	require.NoError(t, err)
	require.NotEmpty(t, exported.ProposalValidatorVotes)
	raw, err := f.cdc.MarshalJSON(exported)
	require.NoError(t, err)

	imported := newBlankVotingFixture(t, 60)
	var gs types.GenesisState
	require.NoError(t, imported.cdc.UnmarshalJSON(raw, &gs))
	require.NoError(t, imported.InitGenesis(imported.ctx, gs))
	again, err := imported.ExportGenesis(imported.ctx)
	require.NoError(t, err)
	rawAgain, err := imported.cdc.MarshalJSON(again)
	require.NoError(t, err)
	require.Equal(t, string(raw), string(rawAgain))
	require.Equal(t, f.queue(), imported.queue())

	// Without the marker the same delegator would take its power twice.
	require.NoError(t, imported.RestoreProposalVoter(imported.ctx, 20, voterAddr(10), nil))
	taken, err := imported.OverrideValidators(imported.ctx, 20, voterAddr(10))
	require.NoError(t, err)
	require.Empty(t, taken)
	f.at(60)
	for _, id := range []uint64{20, 40} {
		for i := range 12 {
			require.Equal(t, f.voter(id, voterAddr(i)), imported.voter(id, voterAddr(i)))
		}
	}
	// Both go on alike.
	for _, chain := range []*votingFixture{f, imported} {
		chain.stake(voterAddr(2), srcChannel, 12_345)
		chain.host.ended[20] = true
		chain.prune()
	}
	require.Equal(t, f.queue(), imported.queue())
	require.Equal(t, f.total(), imported.total())
}

func TestVotingGenesisRefusals(t *testing.T) {
	n := shared.NewAmount
	f := newVotingFixture(t)
	a, v := f.str(voterAddr(1)), f.str(voterAddr(2))
	zero := n(0)
	good := func() *types.GenesisState {
		gs := types.DefaultGenesis()
		gs.VotingCheckpoints = []types.VotingCheckpoint{
			{Address: a, Height: 9, Power: zero, Source: srcGiven, ValidatorAddress: v, Shares: "5"},
			{Address: v, Height: 9, Power: n(7), Source: srcDelegated, Shares: "5"},
		}
		gs.VotingTotalCheckpoints = []types.VotingTotalCheckpoint{{Height: 9, Power: n(7)}}
		gs.ProposalVotes = []types.ProposalVoteState{{
			ProposalId: 1, Tier: voteRoutine, SnapshotHeight: 9, TotalPower: n(7), YesPower: zero, NoPower: zero, AbstainPower: zero, VetoPower: zero,
		}}
		gs.ProposalValidatorVotes = []types.ProposalValidatorVoteState{{ProposalId: 1, ValidatorAddress: v, OverriddenPower: n(7)}}
		return gs
	}
	for name, tc := range map[string]struct {
		change func(*types.GenesisState)
		want   string
	}{
		"good":                     {func(*types.GenesisState) {}, ""},
		"checkpoint in the future": {func(gs *types.GenesisState) { gs.VotingCheckpoints[0].Height = 10 }, "first height"},
		"total in the future":      {func(gs *types.GenesisState) { gs.VotingTotalCheckpoints[0].Height = 10 }, "first height"},
		"delegation with power":    {func(gs *types.GenesisState) { gs.VotingCheckpoints[0].Power = n(1) }, "not power"},
		"empty shares":             {func(gs *types.GenesisState) { gs.VotingCheckpoints[0].Shares = "" }, "canonical"},
		"duplicate": {func(gs *types.GenesisState) {
			gs.VotingCheckpoints = append(gs.VotingCheckpoints, gs.VotingCheckpoints[0])
		}, "duplicate"},
		"wrong total":     {func(gs *types.GenesisState) { gs.VotingTotalCheckpoints[0].Power = n(8) }, "add up to 7"},
		"no total":        {func(gs *types.GenesisState) { gs.VotingTotalCheckpoints = nil }, "add up to 7"},
		"too many shares": {func(gs *types.GenesisState) { gs.VotingCheckpoints[0].Shares = "6" }, "more than its total shares"},
		"no tier":         {func(gs *types.GenesisState) { gs.ProposalVotes[0].Tier = 0 }, "invalid tier"},
		"half a rule":     {func(gs *types.GenesisState) { gs.ProposalVotes[0].TierParams.QuorumBps = 1 }, "invalid pass rule"},
		"rule over 100%": {func(gs *types.GenesisState) {
			gs.ProposalVotes[0].TierParams = types.VoteTierParams{QuorumBps: 10_001, ThresholdNumerator: 1, ThresholdDenominator: 2}
		}, "invalid pass rule"},
		"snapshot in the future":    {func(gs *types.GenesisState) { gs.ProposalVotes[0].SnapshotHeight = 10 }, "snapshot height"},
		"override without proposal": {func(gs *types.GenesisState) { gs.ProposalValidatorVotes[0].ProposalId = 2 }, "has no snapshot"},
	} {
		t.Run(name, func(t *testing.T) {
			gs := good()
			tc.change(gs)
			blank := newBlankVotingFixture(t, 10)
			err := blank.InitGenesis(blank.ctx, *gs)
			if tc.want == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.want)
		})
	}
}

// Random changes against a model that keeps every height, with pruning on.
func TestVotingMatchesAModel(t *testing.T) {
	for seed := int64(1); seed <= 20; seed++ {
		f := newVotingFixture(t)
		f.activate()
		rng := rand.New(rand.NewSource(seed))
		const people, validators = 8, 3
		type book struct {
			own    [people]uint64
			pool   [validators]uint64
			shares [people][validators]uint64
		}
		power := func(b book, who int) VoterPower {
			p := VoterPower{Own: b.own[who]}
			for v := range validators {
				var all uint64
				for d := range people {
					all += b.shares[d][v]
				}
				if v != who && all > 0 {
					p.Own += b.shares[who][v] * b.pool[v] / all
				}
				if v == who {
					p.Delegated = b.pool[v]
				}
			}
			return p
		}
		var now book
		history := map[uint64]book{10: now}
		open := map[uint64]uint64{}
		nextID := uint64(1)
		for h := uint64(11); h < 120; h++ {
			f.at(int64(h))
			for range rng.Intn(4) {
				who, v := rng.Intn(people), rng.Intn(validators)
				switch rng.Intn(4) {
				case 0:
					now.own[who] = uint64(rng.Intn(3) * rng.Intn(1_000))
					f.stake(voterAddr(1+who), srcChannel, now.own[who])
				case 1, 2:
					now.shares[who][v] = uint64(rng.Intn(3) * rng.Intn(1_000))
					f.delegate(voterAddr(1+who), voterAddr(1+v), fmt.Sprint(now.shares[who][v]))
					now.pool[v] = uint64(rng.Intn(5_000))
				default:
					now.pool[v] /= 2
				}
				var all uint64
				for d := range people {
					all += now.shares[d][v]
				}
				f.pool(voterAddr(1+v), now.pool[v], fmt.Sprint(all))
			}
			if rng.Intn(6) == 0 {
				f.propose(nextID, voteRoutine)
				open[nextID] = h - 1
				nextID++
			}
			for id := uint64(1); id < nextID; id++ {
				if _, isOpen := open[id]; isOpen && rng.Intn(15) == 0 {
					f.host.ended[id] = true
					if rng.Intn(2) == 0 {
						require.NoError(t, f.CloseProposal(f.ctx, id))
					}
					delete(open, id)
				}
			}
			history[h] = now
			f.prune()
			for id, snapshot := range open {
				var sum uint64
				b := history[snapshot]
				for who := range people {
					want := power(b, who)
					require.Equal(t, want, f.voter(id, voterAddr(1+who)), "seed %d height %d proposal %d", seed, h, id)
					sum += b.own[who]
				}
				for v := range validators {
					sum += b.pool[v]
				}
				total, err := f.TotalVotingPowerAt(f.ctx, snapshot)
				require.NoError(t, err)
				require.Equal(t, sum, total)
			}
		}
		for id := range open {
			f.host.ended[id] = true
		}
		f.at(200)
		for range 10 {
			f.prune()
		}
		require.Empty(t, f.queue())
		require.LessOrEqual(t, f.rows(), people+validators+people*validators)
	}
}
