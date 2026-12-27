package keeper

import (
	"context"
	"errors"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/stakebook/types"
)

func votedTier(tier types.VoteTier) bool {
	return tier == types.VoteTier_VOTE_TIER_ROUTINE || tier == types.VoteTier_VOTE_TIER_HIGH
}

// ActivateStakeVoting moves voting to real stake, once and for good. Proposals
// that already have a snapshot keep equal validator votes.
func (k Keeper) ActivateStakeVoting(ctx context.Context) error {
	if !k.Enabled(ctx) {
		return types.ErrDisabled
	}
	active, err := k.StakeVotingActive.Get(ctx)
	if err != nil || active {
		return err
	}
	params, err := k.Params.Get(ctx)
	if err != nil {
		return err
	}
	threshold, err := shared.ParseAmount(params.StakeVotingActivationTotal)
	if err != nil {
		return err
	}
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	height := uint64(sdkCtx.BlockHeight())
	total, err := k.totalAt(ctx, height)
	if err != nil {
		return err
	}
	if total < threshold {
		return types.ErrStakeVotingThreshold.Wrapf("%d of %d", total, threshold)
	}
	if err := k.StakeVotingActive.Set(ctx, true); err != nil {
		return err
	}
	return sdkCtx.EventManager().EmitTypedEvent(&types.EventStakeVotingActivated{TotalRealStake: shared.NewAmount(total), Height: height})
}

// SnapshotProposal fixes the voting power of a proposal in the block that
// creates it. Power is read at the block before, so stake added in the same
// block, even ahead of the proposal, does not count. The pass rule stays empty
// until StartProposalVoting.
func (k Keeper) SnapshotProposal(ctx context.Context, proposalID uint64, tier types.VoteTier) error {
	if !k.Enabled(ctx) {
		return nil
	}
	height := sdk.UnwrapSDKContext(ctx).BlockHeight()
	if !votedTier(tier) || height < 1 {
		return types.ErrProposalSnapshot.Wrapf("tier %s at height %d", tier, height)
	}
	exists, err := k.ProposalVotes.Has(ctx, proposalID)
	if err != nil {
		return err
	}
	if exists {
		return types.ErrProposalSnapshot.Wrapf("proposal %d already has a snapshot", proposalID)
	}
	active, err := k.StakeVotingActive.Get(ctx)
	if err != nil {
		return err
	}
	snapshot := uint64(height - 1)
	total, err := k.TotalVotingPowerAt(ctx, snapshot)
	if err != nil {
		return err
	}
	zero := shared.NewAmount(0)
	if err := k.ProposalVotes.Set(ctx, proposalID, types.ProposalVoteState{
		ProposalId: proposalID, Tier: tier, SnapshotHeight: snapshot, TotalPower: shared.NewAmount(total),
		YesPower: zero, NoPower: zero, AbstainPower: zero, VetoPower: zero,
		StakeVoting: active,
	}); err != nil {
		return err
	}
	return k.OpenProposals.Set(ctx, collections.Join(snapshot, proposalID))
}

// StartProposalVoting fixes the pass rule of a proposal when its voting period
// starts: a parameter change before that applies, a later one does not. Only
// the first call counts, so it may follow every deposit made during voting.
func (k Keeper) StartProposalVoting(ctx context.Context, proposalID uint64) error {
	if !k.Enabled(ctx) {
		return nil
	}
	vote, err := k.openProposal(ctx, proposalID)
	if err != nil || votingStarted(vote) {
		return err
	}
	if vote.TierParams, err = k.tierRule(ctx, vote.Tier); err != nil {
		return err
	}
	params, err := k.Params.Get(ctx)
	if err != nil {
		return err
	}
	vote.ValidatorMajority = params.ValidatorVotesNeedMajority && !vote.StakeVoting
	return k.ProposalVotes.Set(ctx, proposalID, vote)
}

// NeedsValidatorMajority reports whether more than half of the validators have to
// vote for a proposal that equal validator votes decide. It is fixed when voting
// starts, and false for a proposal without a snapshot.
func (k Keeper) NeedsValidatorMajority(ctx context.Context, proposalID uint64) (bool, error) {
	vote, err := k.ProposalVotes.Get(ctx, proposalID)
	if errors.Is(err, collections.ErrNotFound) {
		return false, nil
	}
	return vote.ValidatorMajority, err
}

// votingStarted reports whether the pass rule is fixed. No valid rule has a
// zero denominator.
func votingStarted(vote types.ProposalVoteState) bool {
	return vote.TierParams.ThresholdDenominator != 0
}

// tierRule is the pass rule the parameters hold now.
func (k Keeper) tierRule(ctx context.Context, tier types.VoteTier) (types.VoteTierParams, error) {
	params, err := k.Params.Get(ctx)
	if err != nil {
		return types.VoteTierParams{}, err
	}
	if tier == types.VoteTier_VOTE_TIER_HIGH {
		return params.HighTier, nil
	}
	return params.RoutineTier, nil
}

// openProposal returns the snapshot of a proposal that has not ended.
func (k Keeper) openProposal(ctx context.Context, proposalID uint64) (types.ProposalVoteState, error) {
	vote, err := k.ProposalVotes.Get(ctx, proposalID)
	if errors.Is(err, collections.ErrNotFound) {
		return vote, types.ErrProposalSnapshot.Wrapf("proposal %d has no snapshot", proposalID)
	}
	if err != nil {
		return vote, err
	}
	open, err := k.OpenProposals.Has(ctx, collections.Join(vote.SnapshotHeight, proposalID))
	if err != nil {
		return vote, err
	}
	if !open {
		return vote, types.ErrProposalSnapshot.Wrapf("proposal %d has ended", proposalID)
	}
	return vote, nil
}

// votingProposal is openProposal for a proposal whose pass rule is fixed.
func (k Keeper) votingProposal(ctx context.Context, proposalID uint64) (types.ProposalVoteState, error) {
	vote, err := k.openProposal(ctx, proposalID)
	if err == nil && !votingStarted(vote) {
		err = types.ErrProposalSnapshot.Wrapf("voting on proposal %d has not started", proposalID)
	}
	return vote, err
}

// ProposalPassRule returns the pass rule the tally of an open proposal must
// use. It fails when the rule was never fixed, so that a missing
// StartProposalVoting call cannot pass a proposal with an empty rule.
func (k Keeper) ProposalPassRule(ctx context.Context, proposalID uint64) (types.VoteTierParams, error) {
	vote, err := k.votingProposal(ctx, proposalID)
	return vote.TierParams, err
}

// VoterPower is what one address votes with on one proposal.
type VoterPower struct {
	// Own is real stake and delegations given, at the snapshot.
	Own uint64
	// Self is the part of Own staked for the address's own validator.
	Self uint64
	// Delegated is what others delegated to the address, at the snapshot.
	Delegated uint64
	// Overridden is the part of Delegated whose delegators vote themselves.
	Overridden uint64
}

// asValidator is the power the address has because it is a validator.
func (p VoterPower) asValidator() uint64 { return p.Self + p.Delegated - p.Overridden }

// Total is the power that counts for the vote.
func (p VoterPower) Total() uint64 { return p.Own + p.Delegated - p.Overridden }

// ProposalVoterPower returns what voter votes with on a proposal in voting.
func (k Keeper) ProposalVoterPower(ctx context.Context, proposalID uint64, voter sdk.AccAddress) (VoterPower, error) {
	vote, err := k.votingProposal(ctx, proposalID)
	if err != nil {
		return VoterPower{}, err
	}
	powers, err := k.votingPowersAt(ctx, voter, vote.SnapshotHeight)
	if err != nil {
		return VoterPower{}, err
	}
	if _, err := powers.sum(); err != nil {
		return VoterPower{}, err
	}
	const delegated = types.VotingPowerSource_VOTING_POWER_SOURCE_DELEGATED_TO_VALIDATOR
	result := VoterPower{Delegated: powers[delegated], Self: powers[types.VotingPowerSource_VOTING_POWER_SOURCE_VALIDATOR_SELF]}
	powers[delegated] = 0
	if result.Own, err = powers.sum(); err != nil {
		return VoterPower{}, err
	}
	address, err := k.addressCodec.BytesToString(voter)
	if err != nil {
		return VoterPower{}, err
	}
	if result.Overridden, err = k.overriddenPower(ctx, proposalID, address); err != nil {
		return VoterPower{}, err
	}
	if result.Overridden > result.Delegated {
		return VoterPower{}, types.ErrVotingBook.Wrapf("%s lost %d of %d delegated power on proposal %d", address, result.Overridden, result.Delegated, proposalID)
	}
	return result, nil
}

func (k Keeper) overriddenPower(ctx context.Context, proposalID uint64, validator string) (uint64, error) {
	row, err := k.ProposalValidatorVotes.Get(ctx, collections.Join(proposalID, validator))
	if errors.Is(err, collections.ErrNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return shared.ParseAmount(row.OverriddenPower)
}

// OverrideValidators takes the delegated power of voter from its validators on
// one proposal, because voter votes itself. It returns what it took, so that
// the tally can lower the votes those validators already cast. Only the first
// call for a voter takes anything; a changed vote takes nothing more.
func (k Keeper) OverrideValidators(ctx context.Context, proposalID uint64, voter sdk.AccAddress) ([]DelegationPower, error) {
	vote, err := k.votingProposal(ctx, proposalID)
	if err != nil || !vote.StakeVoting {
		return nil, err
	}
	address, err := k.addressCodec.BytesToString(voter)
	if err != nil {
		return nil, err
	}
	voted, err := k.ProposalVoters.Has(ctx, collections.Join(proposalID, address))
	if err != nil || voted {
		return nil, err
	}
	taken, err := k.delegationPowersAt(ctx, address, vote.SnapshotHeight)
	if err != nil || len(taken) == 0 {
		return nil, err
	}
	for _, delegation := range taken {
		overridden, err := k.overriddenPower(ctx, proposalID, delegation.Validator)
		if err != nil {
			return nil, err
		}
		// The powers of all delegators add up to no more than the delegated
		// total, so this cannot overflow.
		if err := k.ProposalValidatorVotes.Set(ctx, collections.Join(proposalID, delegation.Validator), types.ProposalValidatorVoteState{
			ProposalId: proposalID, ValidatorAddress: delegation.Validator, OverriddenPower: shared.NewAmount(overridden + delegation.Power),
		}); err != nil {
			return nil, err
		}
	}
	return taken, k.ProposalVoters.Set(ctx, collections.Join(proposalID, address), govv1.Vote{ProposalId: proposalID, Voter: address})
}

// RestoreProposalVoter records how voter voted, without counting it again. The
// genesis state holds the tally and the overridden power but not whose they are,
// so after an import the app calls this for every vote x/gov holds.
func (k Keeper) RestoreProposalVoter(ctx context.Context, proposalID uint64, voter sdk.AccAddress, options []*govv1.WeightedVoteOption) error {
	vote, err := k.openProposal(ctx, proposalID)
	if err != nil || !vote.StakeVoting {
		return err
	}
	address, err := k.addressCodec.BytesToString(voter)
	if err != nil {
		return err
	}
	return k.ProposalVoters.Set(ctx, collections.Join(proposalID, address), govv1.Vote{ProposalId: proposalID, Voter: address, Options: options})
}

// CloseProposal releases the snapshot of a proposal that ended. The tally
// stays readable. It does nothing for a proposal without a snapshot or one
// closed before.
func (k Keeper) CloseProposal(ctx context.Context, proposalID uint64) error {
	vote, err := k.openProposal(ctx, proposalID)
	if errors.Is(err, types.ErrProposalSnapshot) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := k.OpenProposals.Remove(ctx, collections.Join(vote.SnapshotHeight, proposalID)); err != nil {
		return err
	}
	return k.EndedProposals.Set(ctx, proposalID)
}
