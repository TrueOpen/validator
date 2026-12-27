package keeper

import (
	"context"
	"errors"
	"math/rand"
	"testing"
	"time"

	sdk "github.com/cosmos/cosmos-sdk/types"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/stakebook/types"
)

// tallyHost is x/staking and x/gov of the tally tests.
type tallyHost struct {
	types.RewardHistory
	validators map[string]stakingtypes.Validator
	broken     error
	views      map[uint64]ProposalView
	votes      map[string]govv1.Vote
	removed    int
}

func (h *tallyHost) GetValidator(_ context.Context, addr sdk.ValAddress) (stakingtypes.Validator, error) {
	if h.broken != nil {
		return stakingtypes.Validator{}, h.broken
	}
	if validator, ok := h.validators[string(addr)]; ok {
		return validator, nil
	}
	return stakingtypes.Validator{}, stakingtypes.ErrNoValidatorFound
}
func (h *tallyHost) GetValidatorByConsAddr(ctx context.Context, cons sdk.ConsAddress) (stakingtypes.Validator, error) {
	return h.GetValidator(ctx, sdk.ValAddress(cons))
}
func (h *tallyHost) GetBondedValidatorsByPower(context.Context) ([]stakingtypes.Validator, error) {
	return nil, nil
}
func (h *tallyHost) Proposal(_ context.Context, id uint64) (ProposalView, error) {
	return h.views[id], nil
}
func (h *tallyHost) Vote(_ context.Context, _ uint64, voter sdk.AccAddress) (govv1.Vote, error) {
	return h.votes[string(voter)], nil
}
func (h *tallyHost) RemoveVote(context.Context, uint64, sdk.AccAddress) error {
	h.removed++
	return nil
}

func newTallyFixture(t testing.TB) (*votingFixture, *tallyHost) {
	f := newVotingFixture(t)
	host := &tallyHost{validators: map[string]stakingtypes.Validator{}, views: map[uint64]ProposalView{}, votes: map[string]govv1.Vote{}}
	f.SetOperatorLinks(host, host)
	require.Error(t, f.CheckProposalWiring())
	f.SetProposalSource(host)
	require.NoError(t, f.CheckProposalWiring())
	params, err := f.Params.Get(f.ctx)
	require.NoError(t, err)
	params.MinVotePower = shared.NewAmount(10)
	require.NoError(t, f.Params.Set(f.ctx, params))
	return f, host
}

func (h *tallyHost) set(validator sdk.AccAddress, status stakingtypes.BondStatus, jailed bool) {
	h.validators[string(validator)] = stakingtypes.Validator{Status: status, Jailed: jailed}
}

func vote(option govv1.VoteOption) []*govv1.WeightedVoteOption {
	return govv1.NewNonSplitVoteOption(option)
}

func (f *votingFixture) tally(id uint64) StakeTally {
	f.t.Helper()
	tally, active, err := f.StakeTally(f.ctx, id, f.voting())
	require.NoError(f.t, err)
	require.True(f.t, active)
	return tally
}

// voting are the validators x/gov counts.
func (f *votingFixture) voting() (validators []sdk.AccAddress) {
	set, err := f.consensusValidators()
	require.NoError(f.t, err)
	for address, validator := range set.(*tallyHost).validators {
		if validator.IsBonded() && !validator.Jailed {
			validators = append(validators, sdk.AccAddress(address))
		}
	}
	return validators
}

func TestStakeTallyFollowsEveryVote(t *testing.T) {
	const yes, abstain, no, veto = govv1.OptionYes, govv1.OptionAbstain, govv1.OptionNo, govv1.OptionNoWithVeto
	f, host := newTallyFixture(t)
	f.activate()
	v1, v2, a, b, small, idle := voterAddr(1), voterAddr(2), voterAddr(3), voterAddr(4), voterAddr(5), voterAddr(6)
	host.set(v1, stakingtypes.Bonded, false)
	host.set(v2, stakingtypes.Bonded, false)
	f.stake(v1, srcSelf, 100)
	f.stake(v1, srcChannel, 7)
	f.pool(v1, 900, "900")
	f.delegate(a, v1, "300")
	f.delegate(b, v1, "600")
	f.stake(a, srcGateway, 50)
	f.stake(v2, srcSelf, 500)
	f.stake(small, srcGPU, 9)
	f.stake(idle, srcGPU, 434)
	f.at(11)
	f.propose(1, voteRoutine)
	record := func(voter sdk.AccAddress, options []*govv1.WeightedVoteOption) {
		t.Helper()
		require.NoError(t, f.RecordVote(f.ctx, 1, voter, options))
	}
	want := func(yes, abstain, no, veto uint64) {
		t.Helper()
		got := f.tally(1)
		require.Equal(t, []uint64{yes, abstain, no, veto, 2_000}, []uint64{got.Yes, got.Abstain, got.No, got.Veto, got.Total})
	}

	want(0, 0, 0, 0)
	require.False(t, f.tally(1).Passes, "nobody voted")
	record(v1, vote(yes))
	want(1_007, 0, 0, 0)
	record(a, vote(no))
	want(707, 0, 350, 0)
	record(a, vote(abstain))
	want(707, 350, 0, 0)
	record(v1, vote(veto))
	want(0, 350, 0, 707)
	record(v1, vote(yes))
	record(b, []*govv1.WeightedVoteOption{{Option: yes, Weight: "0.333"}, {Option: no, Weight: "0.667"}})
	want(107+199, 350, 400, 0)
	record(v2, vote(yes))
	want(107+199+500, 350, 400, 0)
	require.True(t, f.tally(1).Passes)
	require.ErrorIs(t, f.RecordVote(f.ctx, 1, small, vote(yes)), types.ErrVotePowerTooLow)
	require.ErrorIs(t, f.RecordVote(f.ctx, 1, voterAddr(99), vote(yes)), types.ErrVotePowerTooLow)
	want(107+199+500, 350, 400, 0)

	// A validator that is out does not vote as a validator. Its delegators and its
	// other stake still do.
	for _, out := range []func(){
		func() { host.set(v1, stakingtypes.Bonded, true) },
		func() { host.set(v1, stakingtypes.Unbonding, false) },
		func() { host.set(v1, stakingtypes.Unbonded, false) },
		func() { delete(host.validators, string(v1)) },
	} {
		out()
		want(7+199+500, 350, 400, 0)
	}
	host.set(v2, stakingtypes.Bonded, true)
	want(7+199, 350, 400, 0)
	require.False(t, f.tally(1).Passes)
	host.set(v1, stakingtypes.Bonded, false)
	host.set(v2, stakingtypes.Bonded, false)
	want(107+199+500, 350, 400, 0)

	host.broken = errors.New("staking cannot be read")
	_, active, err := f.StakeTally(f.ctx, 1, nil)
	require.True(t, active, "never the other tally")
	require.ErrorIs(t, err, host.broken)
	host.broken = nil

	// The votes go when the snapshot is released, also those x/gov holds.
	require.NoError(t, f.CloseProposal(f.ctx, 1))
	f.at(12)
	for range 5 {
		f.prune()
	}
	require.Equal(t, 4, host.removed)
	empty, err := f.ProposalVoters.Iterate(f.ctx, nil)
	require.NoError(t, err)
	defer empty.Close()
	require.False(t, empty.Valid())
}

func TestStakeTallyPassRule(t *testing.T) {
	routine := types.VoteTierParams{QuorumBps: 1_500, ThresholdNumerator: 1, ThresholdDenominator: 2}
	high := types.VoteTierParams{QuorumBps: 2_500, ThresholdNumerator: 2, ThresholdDenominator: 3}
	for name, tc := range map[string]struct {
		tally StakeTally
		rule  types.VoteTierParams
		want  bool
	}{
		"quorum":                  {StakeTally{Yes: 150, Total: 1_000}, routine, true},
		"below quorum":            {StakeTally{Yes: 149, Total: 1_000}, routine, false},
		"abstaining helps quorum": {StakeTally{Yes: 1, Abstain: 149, Total: 1_000}, routine, true},
		"only abstaining":         {StakeTally{Abstain: 900, Total: 1_000}, routine, false},
		"half":                    {StakeTally{Yes: 200, No: 100, Veto: 100, Total: 1_000}, routine, false},
		"over half":               {StakeTally{Yes: 201, No: 200, Total: 1_000}, routine, true},
		"high below quorum":       {StakeTally{Yes: 249, Total: 1_000}, high, false},
		"high two thirds":         {StakeTally{Yes: 200, No: 100, Total: 1_000}, high, false},
		"high over two thirds":    {StakeTally{Yes: 201, No: 100, Total: 1_000}, high, true},
		"nothing at all":          {StakeTally{}, routine, false},
		"no overflow":             {StakeTally{Yes: 1 << 62, No: 1 << 61, Total: 1<<63 + 1<<62}, routine, true},
	} {
		require.Equal(t, tc.want, passes(tc.tally, tc.rule), name)
	}
}

// Votes, changed votes and delegators voting themselves, in any order, against a
// count from scratch.
func TestStakeTallyMatchesAModel(t *testing.T) {
	for seed := int64(1); seed <= 30; seed++ {
		f, host := newTallyFixture(t)
		f.activate()
		r := rand.New(rand.NewSource(seed))
		const people, validators = 9, 4
		var own, self [people]uint64
		var given [people][validators]uint64
		for v := range validators {
			host.set(voterAddr(v), stakingtypes.Bonded, r.Intn(4) == 0)
		}
		for who := range people {
			own[who] = uint64(10 + r.Intn(500))
			f.stake(voterAddr(who), srcChannel, own[who])
			if who < validators {
				self[who] = uint64(r.Intn(500))
				f.stake(voterAddr(who), srcSelf, self[who])
			}
		}
		for v := range validators {
			pool := uint64(0)
			for who := range people {
				if who != v {
					given[who][v] = uint64(r.Intn(3) * r.Intn(400))
				}
				pool += given[who][v]
				f.delegate(voterAddr(who), voterAddr(v), shared.NewAmount(given[who][v]).AtomicUnits)
			}
			f.pool(voterAddr(v), pool, shared.NewAmount(pool).AtomicUnits)
		}
		f.at(11)
		f.propose(1, voteRoutine)
		voted := map[int]int{}
		for range 40 {
			who := r.Intn(people)
			voted[who] = r.Intn(4)
			require.NoError(t, f.RecordVote(f.ctx, 1, voterAddr(who), vote(govv1.VoteOption(voted[who]+1))))
			var want [4]uint64
			for voter, option := range voted {
				power := own[voter]
				for v := range validators {
					power += given[voter][v]
				}
				if voter < validators && !host.validators[string(voterAddr(voter))].Jailed {
					power += self[voter]
					for delegator := range people {
						if _, himself := voted[delegator]; !himself {
							power += given[delegator][voter]
						}
					}
				}
				want[option] += power
			}
			got := f.tally(1)
			require.Equal(t, want, [4]uint64{got.Yes, got.Abstain, got.No, got.Veto}, "seed %d", seed)
		}
	}
}

func TestStakeVotingSwitchesByItselfOnce(t *testing.T) {
	f, host := newTallyFixture(t)
	threshold, err := shared.ParseAmount(types.DefaultParams().StakeVotingActivationTotal)
	require.NoError(t, err)
	require.Equal(t, uint64(210_000_000_000_000), threshold)
	host.views[1] = ProposalView{Tier: voteRoutine, Voting: true}
	host.views[2] = ProposalView{Tier: voteHigh, Voting: true}
	host.views[3] = ProposalView{Tier: voteHigh, Voting: true, Expedited: true}
	hooks := f.GovHooks()
	active := func() bool {
		t.Helper()
		yes, err := f.StakeVotingActive.Get(f.ctx)
		require.NoError(t, err)
		return yes
	}
	whale := voterAddr(1)
	host.votes[string(whale)] = govv1.Vote{Options: vote(govv1.OptionYes)}

	f.stake(whale, srcChannel, threshold-1)
	require.NoError(t, f.EndBlocker(f.ctx))
	require.False(t, active())
	f.at(11)
	require.NoError(t, hooks.AfterProposalSubmission(f.ctx, 1))
	require.NoError(t, hooks.AfterProposalSubmission(f.ctx, 3), "expedited, before the switch")
	f.stake(whale, srcChannel, threshold)
	require.NoError(t, f.EndBlocker(f.ctx))
	require.False(t, active(), "the stake has to stay")
	f.ctx = f.ctx.WithBlockTime(f.ctx.BlockTime().Add(14 * 24 * time.Hour))
	require.False(t, active(), "at the end of the block")
	require.NoError(t, f.EndBlocker(f.ctx))
	require.True(t, active())

	f.at(12)
	require.ErrorIs(t, hooks.AfterProposalSubmission(f.ctx, 4), types.ErrProposalSnapshot, "no tier")
	host.views[4] = ProposalView{Tier: voteHigh, Expedited: true}
	require.ErrorIs(t, hooks.AfterProposalSubmission(f.ctx, 4), types.ErrProposalSnapshot, "expedited")
	require.NoError(t, hooks.AfterProposalSubmission(f.ctx, 2))
	require.NoError(t, hooks.AfterProposalDeposit(f.ctx, 2, whale))

	f.at(13)
	for id := uint64(1); id <= 3; id++ {
		require.NoError(t, hooks.AfterProposalVote(f.ctx, id, whale))
	}
	require.NoError(t, hooks.AfterProposalVote(f.ctx, 9, whale), "a proposal nobody followed")
	require.Equal(t, StakeTally{Yes: threshold, Total: threshold, Passes: true}, f.tally(2))
	f.stake(whale, srcChannel, 0)
	require.NoError(t, f.EndBlocker(f.ctx))
	require.True(t, active(), "for good")
	require.Equal(t, StakeTally{}, f.tally(2), "no stake and no validators")
	for _, id := range []uint64{1, 3, 9} {
		_, byStake, err := f.StakeTally(f.ctx, id, nil)
		require.NoError(t, err)
		require.False(t, byStake, "proposal %d is from before the switch", id)
	}

	// An expedited proposal that failed goes on as an ordinary one.
	closed := func(id uint64) bool {
		t.Helper()
		ended, err := f.EndedProposals.Has(f.ctx, id)
		require.NoError(t, err)
		return ended
	}
	host.views[3] = ProposalView{Tier: voteHigh, Voting: true}
	require.NoError(t, hooks.AfterProposalVotingPeriodEnded(f.ctx, 3))
	require.False(t, closed(3))
	host.views[3] = ProposalView{Tier: voteHigh}
	require.NoError(t, hooks.AfterProposalVotingPeriodEnded(f.ctx, 3))
	require.True(t, closed(3))
	require.NoError(t, hooks.AfterProposalFailedMinDeposit(f.ctx, 1))
	require.True(t, closed(1))
	require.NoError(t, hooks.AfterProposalFailedMinDeposit(f.ctx, 9))
}

// After the switch, stake below the threshold decides only together with more than half
// of the validators, and no stake at all leaves it to them.
func TestLittleStakeNeedsMostValidators(t *testing.T) {
	const yes, abstain, no = govv1.OptionYes, govv1.OptionAbstain, govv1.OptionNo
	enough, err := shared.ParseAmount(types.DefaultParams().StakeVotingActivationTotal)
	require.NoError(t, err)
	whale := voterAddr(9)
	for name, tc := range map[string]struct {
		before, after uint64 // the stake at the snapshot and when the voting ends
		stake         govv1.VoteOption
		validators    []govv1.VoteOption
		out           int // validators that are jailed at the end
		want          bool
	}{
		"enough stake":                  {before: enough, after: enough, stake: yes, want: true},
		"enough stake says no":          {before: enough, after: enough, stake: no, validators: []govv1.VoteOption{yes, yes, yes}},
		"it left during the voting":     {before: enough, after: enough - 1, stake: yes, validators: []govv1.VoteOption{yes}},
		"it left, most agree":           {before: enough, after: enough - 1, stake: yes, validators: []govv1.VoteOption{yes, yes}, want: true},
		"it came during the voting":     {before: enough - 1, after: enough, stake: yes, validators: []govv1.VoteOption{yes, no, abstain}},
		"it came, most agree":           {before: enough - 1, after: enough, stake: yes, validators: []govv1.VoteOption{yes, no, yes}, want: true},
		"little stake says no":          {before: 10, after: 10, stake: no, validators: []govv1.VoteOption{yes, yes, yes}},
		"little stake does not vote":    {before: 10, after: 10, validators: []govv1.VoteOption{yes, yes, yes}},
		"no stake":                      {validators: []govv1.VoteOption{yes, yes}, want: true},
		"no stake, one agrees":          {validators: []govv1.VoteOption{yes, abstain, abstain}},
		"no stake at the end":           {before: enough, stake: no, validators: []govv1.VoteOption{yes, yes}, want: true},
		"no stake at the snapshot":      {after: enough, validators: []govv1.VoteOption{yes, yes}, want: true},
		"nobody":                        {},
		"one of two that are left":      {validators: []govv1.VoteOption{yes, no, yes}, out: 1},
		"both of the two that are left": {validators: []govv1.VoteOption{yes, yes, no}, out: 1, want: true},
	} {
		t.Run(name, func(t *testing.T) {
			f, host := newTallyFixture(t)
			f.activate()
			for i := range 3 {
				host.set(voterAddr(i), stakingtypes.Bonded, false)
			}
			f.stake(whale, srcChannel, tc.before)
			f.at(11)
			f.propose(1, voteRoutine)
			if tc.stake != 0 {
				require.NoError(t, f.RecordVote(f.ctx, 1, whale, vote(tc.stake)))
			}
			for i, option := range tc.validators {
				require.NoError(t, f.RecordVote(f.ctx, 1, voterAddr(i), vote(option)), "a validator without stake can vote")
			}
			require.ErrorIs(t, f.RecordVote(f.ctx, 1, voterAddr(8), vote(yes)), types.ErrVotePowerTooLow)
			f.at(12)
			f.stake(whale, srcChannel, tc.after)
			for i := range tc.out {
				host.set(voterAddr(2-i), stakingtypes.Bonded, true)
			}
			require.Equal(t, tc.want, f.tally(1).Passes)
		})
	}

	f, host := newTallyFixture(t)
	f.activate()
	for i := range 3 {
		host.set(voterAddr(i), stakingtypes.Bonded, false)
	}
	f.propose(1, voteHigh)
	half := []*govv1.WeightedVoteOption{{Option: yes, Weight: "0.5"}, {Option: no, Weight: "0.5"}}
	require.NoError(t, f.RecordVote(f.ctx, 1, voterAddr(0), vote(yes)))
	require.NoError(t, f.RecordVote(f.ctx, 1, voterAddr(1), half))
	require.Equal(t, StakeTally{Yes: 1_500_000, No: 500_000, Total: 3_000_000}, f.tally(1), "half is not enough")
	require.NoError(t, f.RecordVote(f.ctx, 1, voterAddr(1), vote(yes)))
	require.Equal(t, StakeTally{Yes: 2_000_000, Total: 3_000_000, Passes: true}, f.tally(1), "a changed vote")
}

// A chain without the native token has no snapshots, and x/gov never notices.
func TestGovHooksDoNothingWithoutTheNativeToken(t *testing.T) {
	f, _ := newTallyFixture(t)
	f.host.enabled = false
	f.writes.reset()
	hooks := f.GovHooks()
	require.NoError(t, hooks.AfterProposalSubmission(f.ctx, 1))
	require.NoError(t, hooks.AfterProposalDeposit(f.ctx, 1, voterAddr(1)))
	require.NoError(t, hooks.AfterProposalVote(f.ctx, 1, voterAddr(1)))
	require.NoError(t, hooks.AfterProposalVotingPeriodEnded(f.ctx, 1))
	require.NoError(t, hooks.AfterProposalFailedMinDeposit(f.ctx, 1))
	require.Zero(t, f.writes.sets+f.writes.deletes)
	_, byStake, err := f.StakeTally(f.ctx, 1, nil)
	require.NoError(t, err)
	require.False(t, byStake)
}

// Whether validators need a majority is fixed when voting starts, and never applies
// to a proposal that stake decides.
func TestValidatorMajorityIsFixedWhenVotingStarts(t *testing.T) {
	f, _ := newTallyFixture(t)
	set := func(on bool) {
		t.Helper()
		params, err := f.Params.Get(f.ctx)
		require.NoError(t, err)
		params.ValidatorVotesNeedMajority = on
		require.NoError(t, f.Params.Set(f.ctx, params))
	}
	needed := func(id uint64) bool {
		t.Helper()
		yes, err := f.NeedsValidatorMajority(f.ctx, id)
		require.NoError(t, err)
		return yes
	}
	require.False(t, types.DefaultParams().ValidatorVotesNeedMajority, "off unless a genesis or a vote says so")
	f.propose(1, voteRoutine)
	require.NoError(t, f.SnapshotProposal(f.ctx, 2, voteRoutine))
	set(true)
	require.NoError(t, f.StartProposalVoting(f.ctx, 2))
	f.propose(3, voteRoutine)
	f.activate()
	f.propose(4, voteRoutine)
	set(false)
	f.propose(5, voteRoutine)
	for id, want := range map[uint64]bool{1: false, 2: true, 3: true, 4: false, 5: false, 9: false} {
		require.Equal(t, want, needed(id), "proposal %d", id)
	}
}
