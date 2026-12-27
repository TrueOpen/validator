package keeper

import (
	"context"
	"errors"
	"fmt"
	"math/big"

	"cosmossdk.io/collections"
	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/stakebook/types"
)

// ProposalView is what this module has to know of a proposal in x/gov.
type ProposalView struct {
	Tier      types.VoteTier
	Voting    bool
	Expedited bool
}

// ProposalSource reads the proposals and votes of x/gov, and removes votes that were
// counted.
type ProposalSource interface {
	Proposal(ctx context.Context, proposalID uint64) (ProposalView, error)
	Vote(ctx context.Context, proposalID uint64, voter sdk.AccAddress) (govv1.Vote, error)
	RemoveVote(ctx context.Context, proposalID uint64, voter sdk.AccAddress) error
}

// SetProposalSource is called once while the app is built.
func (k Keeper) SetProposalSource(source ProposalSource) { k.votingWiring.source = source }

// CheckProposalWiring fails when the app forgot SetProposalSource. Every proposal is
// then refused, and none is counted by stake.
func (k Keeper) CheckProposalWiring() error {
	if k.votingWiring.source == nil {
		return fmt.Errorf("stakebook: SetProposalSource was not called")
	}
	return nil
}

// votePowers is voting power by option: yes, abstain, no and no with veto, which are
// the values 1-4 of x/gov's VoteOption.
type votePowers [4]uint64

func (p votePowers) sum() (sum uint64) {
	for _, power := range p {
		sum += power
	}
	return sum
}

// split divides power by the weights of a vote, rounding every part down.
func split(power uint64, options []*govv1.WeightedVoteOption) (parts votePowers, err error) {
	whole := sdkmath.LegacyNewDecFromInt(sdkmath.NewIntFromUint64(power))
	for _, option := range options {
		weight, err := sdkmath.LegacyNewDecFromStr(option.Weight)
		if err != nil {
			return parts, err
		}
		if option.Option < govv1.OptionYes || option.Option > govv1.OptionNoWithVeto {
			return parts, types.ErrVotingBook.Wrapf("vote option %d", option.Option)
		}
		parts[option.Option-1] += whole.Mul(weight).TruncateInt().Uint64()
	}
	if parts.sum() > power {
		return parts, types.ErrVotingBook.Wrap("a vote counts for more than its power")
	}
	return parts, nil
}

func talliedPowers(vote types.ProposalVoteState) (tally votePowers, err error) {
	for i, amount := range []shared.Amount{vote.YesPower, vote.AbstainPower, vote.NoPower, vote.VetoPower} {
		if tally[i], err = shared.ParseAmount(amount); err != nil {
			return tally, err
		}
	}
	return tally, nil
}

// replace takes what a voter counted for so far out of the tally and puts in what it
// counts for now.
func (p *votePowers) replace(before, after votePowers) error {
	for i := range p {
		if p[i] < before[i] {
			return types.ErrVotingBook.Wrapf("the tally %d is below a part of it, %d", p[i], before[i])
		}
		p[i] = p[i] - before[i] + after[i]
	}
	return nil
}

// RecordVote counts a vote that x/gov accepted, or a changed vote again. The tally of
// a proposal is at all times the sum over its voters of their power, split by their
// options, so ending the vote does not have to read them. It does nothing for a
// proposal that equal validator votes decide.
func (k Keeper) RecordVote(ctx context.Context, proposalID uint64, voter sdk.AccAddress, options []*govv1.WeightedVoteOption) error {
	vote, err := k.votingProposal(ctx, proposalID)
	if err != nil || !vote.StakeVoting {
		return err
	}
	tally, err := talliedPowers(vote)
	if err != nil {
		return err
	}
	address, err := k.addressCodec.BytesToString(voter)
	if err != nil {
		return err
	}
	power, err := k.ProposalVoterPower(ctx, proposalID, voter)
	if err != nil {
		return err
	}
	params, err := k.Params.Get(ctx)
	if err != nil {
		return err
	}
	least, err := shared.ParseAmount(params.MinVotePower)
	if err != nil {
		return err
	}
	if power.Total() < max(least, 1) {
		// A validator also has a vote as one of the validators.
		validator, err := k.isValidator(ctx, voter)
		if err != nil {
			return err
		}
		if !validator {
			return types.ErrVotePowerTooLow.Wrapf("%s had %d at height %d, a vote needs %d", address, power.Total(), vote.SnapshotHeight, max(least, 1))
		}
	}
	previous, err := k.votedOptions(ctx, proposalID, address)
	if err != nil {
		return err
	}
	before, err := split(power.Total(), previous)
	if err != nil {
		return err
	}
	after, err := split(power.Total(), options)
	if err != nil {
		return err
	}
	if err := tally.replace(before, after); err != nil {
		return err
	}
	// Those the voter delegated to voted for its power until now.
	taken, err := k.OverrideValidators(ctx, proposalID, voter)
	if err != nil {
		return err
	}
	for _, delegation := range taken {
		if err := k.lowerValidatorVote(ctx, proposalID, delegation, &tally); err != nil {
			return err
		}
	}
	if err := k.ProposalVoters.Set(ctx, collections.Join(proposalID, address), govv1.Vote{
		ProposalId: proposalID, Voter: address, Options: options,
	}); err != nil {
		return err
	}
	if power.asValidator() > 0 {
		if err := k.ProposalValidatorVotes.Set(ctx, collections.Join(proposalID, address), types.ProposalValidatorVoteState{
			ProposalId: proposalID, ValidatorAddress: address, OverriddenPower: shared.NewAmount(power.Overridden),
		}); err != nil {
			return err
		}
	}
	vote.YesPower, vote.AbstainPower = shared.NewAmount(tally[0]), shared.NewAmount(tally[1])
	vote.NoPower, vote.VetoPower = shared.NewAmount(tally[2]), shared.NewAmount(tally[3])
	return k.ProposalVotes.Set(ctx, proposalID, vote)
}

// lowerValidatorVote takes one delegation, which is already in the overridden power of
// its validator, out of what that validator voted.
func (k Keeper) lowerValidatorVote(ctx context.Context, proposalID uint64, delegation DelegationPower, tally *votePowers) error {
	options, err := k.votedOptions(ctx, proposalID, delegation.Validator)
	if err != nil || len(options) == 0 {
		return err
	}
	validator, err := k.addressCodec.StringToBytes(delegation.Validator)
	if err != nil {
		return err
	}
	left, err := k.ProposalVoterPower(ctx, proposalID, validator)
	if err != nil {
		return err
	}
	before, err := split(left.Total()+delegation.Power, options)
	if err != nil {
		return err
	}
	after, err := split(left.Total(), options)
	if err != nil {
		return err
	}
	return tally.replace(before, after)
}

// votedOptions is how address voted, or nothing.
func (k Keeper) votedOptions(ctx context.Context, proposalID uint64, address string) ([]*govv1.WeightedVoteOption, error) {
	vote, err := k.ProposalVoters.Get(ctx, collections.Join(proposalID, address))
	if errors.Is(err, collections.ErrNotFound) {
		return nil, nil
	}
	return vote.Options, err
}

func (k Keeper) isValidator(ctx context.Context, address sdk.AccAddress) (bool, error) {
	set, err := k.consensusValidators()
	if err != nil {
		return false, err
	}
	_, err = set.GetValidator(ctx, sdk.ValAddress(address))
	if errors.Is(err, stakingtypes.ErrNoValidatorFound) {
		return false, nil
	}
	return err == nil, err
}

// StakeTally is the result of a proposal that real stake decides.
type StakeTally struct {
	Yes, Abstain, No, Veto uint64
	// Total is all voting power at the snapshot, whether it voted or not.
	Total uint64
	// Passes is the rule of the proposal's tier, and while the real stake is below
	// what stake voting started with, the yes of more than half of the validators.
	Passes bool
}

// Voted is the power that took part.
func (t StakeTally) Voted() uint64 { return t.Yes + t.Abstain + t.No + t.Veto }

// StakeTally counts a proposal. active is false when equal validator votes decide it,
// which includes every proposal from before the switch. What a validator votes with as
// a validator does not count while it is jailed or no longer in the active set; other
// stake of the same address, and delegators who vote themselves, still count.
//
// validators are the accounts of all validators that can vote at this moment. When the
// real stake, the smaller of now and the snapshot, is below the threshold of stake
// voting, more than half of them have to say yes too, so that little stake alone never
// decides. Without any stake only they decide.
func (k Keeper) StakeTally(ctx context.Context, proposalID uint64, validators []sdk.AccAddress) (result StakeTally, active bool, err error) {
	known, err := k.ProposalVotes.Has(ctx, proposalID)
	if err != nil || !known {
		return result, false, err
	}
	vote, err := k.ProposalVotes.Get(ctx, proposalID)
	if err != nil || !vote.StakeVoting {
		return result, false, err
	}
	// From here on the stake decides, also when something cannot be read.
	rule, err := k.ProposalPassRule(ctx, proposalID)
	if err != nil {
		return result, true, err
	}
	tally, err := talliedPowers(vote)
	if err != nil {
		return result, true, err
	}
	voted, err := k.proposalValidators(ctx, proposalID)
	if err != nil {
		return result, true, err
	}
	for _, validator := range voted {
		if err := k.dropInactive(ctx, proposalID, validator, &tally); err != nil {
			return result, true, err
		}
	}
	result.Yes, result.Abstain, result.No, result.Veto = tally[0], tally[1], tally[2], tally[3]
	if result.Total, err = shared.ParseAmount(vote.TotalPower); err != nil {
		return result, true, err
	}
	if result.Voted() > result.Total {
		return StakeTally{}, true, types.ErrVotingBook.Wrapf("%d of %d voted on proposal %d", result.Voted(), result.Total, proposalID)
	}
	result.Passes = passes(result, rule)
	stake, threshold, err := k.currentStake(ctx)
	if err != nil {
		return StakeTally{}, true, err
	}
	if stake = min(stake, result.Total); stake >= threshold {
		return result, true, nil
	}
	count, err := k.validatorTally(ctx, proposalID, validators)
	if err != nil {
		return StakeTally{}, true, err
	}
	if stake == 0 {
		return count, true, nil
	}
	result.Passes = result.Passes && count.Passes
	return result, true, nil
}

// validatorTally counts one vote for each of the validators, in millionths, because a
// vote can be split.
func (k Keeper) validatorTally(ctx context.Context, proposalID uint64, validators []sdk.AccAddress) (result StakeTally, err error) {
	const one = 1_000_000
	var tally votePowers
	for _, validator := range validators {
		address, err := k.addressCodec.BytesToString(validator)
		if err != nil {
			return result, err
		}
		options, err := k.votedOptions(ctx, proposalID, address)
		if err != nil {
			return result, err
		}
		parts, err := split(one, options)
		if err != nil {
			return result, err
		}
		for i := range tally {
			tally[i] += parts[i]
		}
	}
	result = StakeTally{Yes: tally[0], Abstain: tally[1], No: tally[2], Veto: tally[3], Total: uint64(len(validators)) * one}
	result.Passes = 2*result.Yes > result.Total
	return result, nil
}

func (k Keeper) proposalValidators(ctx context.Context, proposalID uint64) (validators []string, err error) {
	err = k.ProposalValidatorVotes.Walk(ctx, collections.NewPrefixedPairRange[uint64, string](proposalID),
		func(key collections.Pair[uint64, string], _ types.ProposalValidatorVoteState) (bool, error) {
			validators = append(validators, key.K2())
			return false, nil
		})
	return validators, err
}

func (k Keeper) dropInactive(ctx context.Context, proposalID uint64, address string, tally *votePowers) error {
	options, err := k.votedOptions(ctx, proposalID, address)
	if err != nil || len(options) == 0 {
		return err
	}
	raw, err := k.addressCodec.StringToBytes(address)
	if err != nil {
		return err
	}
	set, err := k.consensusValidators()
	if err != nil {
		return err
	}
	validator, err := set.GetValidator(ctx, raw)
	if err == nil && validator.IsBonded() && !validator.IsJailed() {
		return nil
	}
	if err != nil && !errors.Is(err, stakingtypes.ErrNoValidatorFound) {
		return err
	}
	power, err := k.ProposalVoterPower(ctx, proposalID, raw)
	if err != nil {
		return err
	}
	before, err := split(power.Total(), options)
	if err != nil {
		return err
	}
	after, err := split(power.Total()-power.asValidator(), options)
	if err != nil {
		return err
	}
	return tally.replace(before, after)
}

// passes applies a tier: enough of all power took part, and enough of those who did
// not abstain said yes.
func passes(tally StakeTally, rule types.VoteTierParams) bool {
	times := func(a uint64, b uint32) *big.Int {
		return new(big.Int).Mul(new(big.Int).SetUint64(a), new(big.Int).SetUint64(uint64(b)))
	}
	decided := tally.Voted() - tally.Abstain
	return decided > 0 && times(tally.Voted(), 10_000).Cmp(times(tally.Total, rule.QuorumBps)) >= 0 &&
		times(tally.Yes, rule.ThresholdDenominator).Cmp(times(decided, rule.ThresholdNumerator)) > 0
}

// activateStakeVoting is the block step that moves voting to real stake, once and for
// good, when the total has been at the threshold at the end of every block for
// stake_voting_activation_days. A lower total starts the count again. Proposals that
// already have a snapshot keep equal validator votes.
func (k Keeper) activateStakeVoting(ctx context.Context) error {
	active, err := k.StakeVotingActive.Get(ctx)
	if err != nil || active {
		return err
	}
	since, err := k.StakeVotingSinceTime.Get(ctx)
	counting := err == nil
	if err != nil && !errors.Is(err, collections.ErrNotFound) {
		return err
	}
	total, threshold, err := k.currentStake(ctx)
	if err != nil {
		return err
	}
	if total < threshold {
		if !counting {
			return nil
		}
		return k.StakeVotingSinceTime.Remove(ctx)
	}
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	now := uint64(max(sdkCtx.BlockTime().Unix(), 0))
	if !counting || since > now {
		since = now
		if err := k.StakeVotingSinceTime.Set(ctx, since); err != nil {
			return err
		}
	}
	params, err := k.Params.Get(ctx)
	if err != nil {
		return err
	}
	if now-since < uint64(params.StakeVotingActivationDays)*secondsPerDay {
		return nil
	}
	if err := k.StakeVotingActive.Set(ctx, true); err != nil {
		return err
	}
	if err := k.StakeVotingSinceTime.Remove(ctx); err != nil {
		return err
	}
	return sdkCtx.EventManager().EmitTypedEvent(&types.EventStakeVotingActivated{
		TotalRealStake: shared.NewAmount(total), Height: uint64(sdkCtx.BlockHeight()),
	})
}

// currentStake is all real stake at this moment, and what stake voting asks for.
func (k Keeper) currentStake(ctx context.Context) (total, threshold uint64, err error) {
	params, err := k.Params.Get(ctx)
	if err != nil {
		return 0, 0, err
	}
	if threshold, err = shared.ParseAmount(params.StakeVotingActivationTotal); err != nil {
		return 0, 0, err
	}
	total, err = k.totalAt(ctx, uint64(sdk.UnwrapSDKContext(ctx).BlockHeight()))
	return total, threshold, err
}
