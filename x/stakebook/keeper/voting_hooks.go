package keeper

import (
	"context"

	sdk "github.com/cosmos/cosmos-sdk/types"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"

	"github.com/TrueOpen/node/x/stakebook/types"
)

// GovHooks follows the proposals of x/gov. Its error refuses the submission, deposit
// or vote it is called for.
type GovHooks struct{ k Keeper }

var _ govtypes.GovHooks = GovHooks{}

func (k Keeper) GovHooks() GovHooks { return GovHooks{k} }

// AfterProposalSubmission fixes who can vote on the proposal, and with how much.
func (h GovHooks) AfterProposalSubmission(ctx context.Context, proposalID uint64) error {
	if !h.k.Enabled(ctx) {
		return nil
	}
	if err := h.k.CheckProposalWiring(); err != nil {
		return err
	}
	proposal, err := h.k.votingWiring.source.Proposal(ctx, proposalID)
	if err != nil {
		return err
	}
	active, err := h.k.StakeVotingActive.Get(ctx)
	if err != nil {
		return err
	}
	if active && proposal.Expedited {
		return types.ErrProposalSnapshot.Wrap("stake voting has no expedited proposals")
	}
	return h.k.SnapshotProposal(ctx, proposalID, proposal.Tier)
}

// AfterProposalDeposit fixes the pass rule when the deposit started the voting.
func (h GovHooks) AfterProposalDeposit(ctx context.Context, proposalID uint64, _ sdk.AccAddress) error {
	known, err := h.follows(ctx, proposalID)
	if err != nil || !known {
		return err
	}
	proposal, err := h.k.votingWiring.source.Proposal(ctx, proposalID)
	if err != nil || !proposal.Voting {
		return err
	}
	return h.k.StartProposalVoting(ctx, proposalID)
}

func (h GovHooks) AfterProposalVote(ctx context.Context, proposalID uint64, voter sdk.AccAddress) error {
	known, err := h.follows(ctx, proposalID)
	if err != nil || !known {
		return err
	}
	vote, err := h.k.votingWiring.source.Vote(ctx, proposalID, voter)
	if err != nil {
		return err
	}
	if err := h.k.StartProposalVoting(ctx, proposalID); err != nil {
		return err
	}
	return h.k.RecordVote(ctx, proposalID, voter, vote.Options)
}

func (h GovHooks) AfterProposalFailedMinDeposit(ctx context.Context, proposalID uint64) error {
	return h.k.CloseProposal(ctx, proposalID)
}

// AfterProposalVotingPeriodEnded leaves an expedited proposal open that failed and is
// now voted on again as an ordinary one.
func (h GovHooks) AfterProposalVotingPeriodEnded(ctx context.Context, proposalID uint64) error {
	known, err := h.follows(ctx, proposalID)
	if err != nil || !known {
		return err
	}
	proposal, err := h.k.votingWiring.source.Proposal(ctx, proposalID)
	if err != nil || proposal.Voting {
		return err
	}
	return h.k.CloseProposal(ctx, proposalID)
}

// follows is false for a proposal from before this module was turned on. x/gov decides
// it alone.
func (h GovHooks) follows(ctx context.Context, proposalID uint64) (bool, error) {
	if !h.k.Enabled(ctx) {
		return false, nil
	}
	if err := h.k.CheckProposalWiring(); err != nil {
		return false, err
	}
	return h.k.ProposalVotes.Has(ctx, proposalID)
}
