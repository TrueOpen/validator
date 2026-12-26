package keeper

import (
	"context"
	"errors"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/stakebook/types"
)

// VotingPower returns the power of one address now or at a proposal's
// snapshot. A snapshot is only kept until the proposal ends.
func (q *queryServer) VotingPower(ctx context.Context, req *types.QueryVotingPowerRequest) (*types.QueryVotingPowerResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "empty request")
	}
	holder, err := q.k.addressCodec.StringToBytes(req.Address)
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "address: %v", err)
	}
	height := uint64(sdk.UnwrapSDKContext(ctx).BlockHeight())
	if req.ProposalId != 0 {
		vote, err := q.k.openProposal(ctx, req.ProposalId)
		if errors.Is(err, types.ErrProposalSnapshot) {
			return nil, status.Error(codes.NotFound, err.Error())
		}
		if err != nil {
			return nil, err
		}
		height = vote.SnapshotHeight
	}
	powers, err := q.k.votingPowersAt(ctx, holder, height)
	if err != nil {
		return nil, err
	}
	total, err := powers.sum()
	if err != nil {
		return nil, err
	}
	response := &types.QueryVotingPowerResponse{Power: shared.NewAmount(total), Height: height}
	for source, power := range powers {
		if power > 0 {
			response.Parts = append(response.Parts, types.VotingPowerPart{Source: types.VotingPowerSource(source), Power: shared.NewAmount(power)})
		}
	}
	return response, nil
}

// ProposalTier returns the snapshot, the pass rule and the tally of one
// proposal. Before voting starts the rule is the one the parameters hold now,
// and vote.tier_params is empty. effective_time stays zero: only the timelock knows it.
func (q *queryServer) ProposalTier(ctx context.Context, req *types.QueryProposalTierRequest) (*types.QueryProposalTierResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "empty request")
	}
	vote, err := q.k.ProposalVotes.Get(ctx, req.ProposalId)
	if errors.Is(err, collections.ErrNotFound) {
		return nil, status.Errorf(codes.NotFound, "proposal %d has no snapshot", req.ProposalId)
	}
	if err != nil {
		return nil, err
	}
	rule := vote.TierParams
	if !votingStarted(vote) {
		if rule, err = q.k.tierRule(ctx, vote.Tier); err != nil {
			return nil, err
		}
	}
	return &types.QueryProposalTierResponse{Vote: vote, Rule: rule}, nil
}
