package keeper

import (
	"context"

	"cosmossdk.io/collections"
)

const (
	// maxVotingPrunePerBlock bounds each of the three kinds of rows deleted in
	// one block. One stake change queues at most one checkpoint and, when the
	// stake is gone, one more.
	maxVotingPrunePerBlock = 200
	// maxProposalChecksPerBlock bounds the proposals looked up in x/gov.
	maxProposalChecksPerBlock = 10
)

// pruneVotingCheckpoints is the block step that deletes the rows no proposal
// can read.
func (k Keeper) pruneVotingCheckpoints(ctx context.Context) error {
	if err := k.releaseEndedProposals(ctx); err != nil {
		return err
	}
	if err := k.clearEndedProposals(ctx); err != nil {
		return err
	}
	floor, err := k.votingFloor(ctx)
	if err != nil {
		return err
	}
	due, err := votingKeyBatch(ctx, k.VotingPruneQueue.Iterate, new(collections.Range[collections.Pair[uint64, votingKey]]).
		EndExclusive(collections.PairPrefix[uint64, votingKey](floor+1)))
	if err != nil {
		return err
	}
	for _, entry := range due {
		if err := k.VotingCheckpoints.Remove(ctx, entry.K2()); err != nil {
			return err
		}
		if err := k.VotingPruneQueue.Remove(ctx, entry); err != nil {
			return err
		}
	}
	return k.pruneVotingTotals(ctx, floor)
}

// pruneVotingTotals keeps the total in force at floor and the later ones.
func (k Keeper) pruneVotingTotals(ctx context.Context, floor uint64) error {
	heights, err := k.firstTotalHeights(ctx, floor)
	if err != nil {
		return err
	}
	for i := 0; i+1 < len(heights); i++ {
		if err := k.VotingTotalCheckpoints.Remove(ctx, heights[i]); err != nil {
			return err
		}
	}
	return nil
}

func (k Keeper) firstTotalHeights(ctx context.Context, floor uint64) ([]uint64, error) {
	rows, err := k.VotingTotalCheckpoints.Iterate(ctx, new(collections.Range[uint64]).EndInclusive(floor))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var heights []uint64
	for ; rows.Valid() && len(heights) <= maxVotingPrunePerBlock; rows.Next() {
		height, err := rows.Key()
		if err != nil {
			return nil, err
		}
		heights = append(heights, height)
	}
	return heights, nil
}

// releaseEndedProposals closes proposals x/gov ended without telling: it calls
// no hook for a cancelled proposal and drops the error of a failed one. Only
// the oldest snapshot holds rows back, so it stops at the first open proposal.
func (k Keeper) releaseEndedProposals(ctx context.Context) error {
	if k.votingWiring.proposals == nil {
		return nil
	}
	for range maxProposalChecksPerBlock {
		oldest, found, err := firstVotingKey(ctx, k.OpenProposals, nil)
		if err != nil || !found {
			return err
		}
		open, err := k.votingWiring.proposals.IsProposalOpen(ctx, oldest.K2())
		if err != nil || open {
			return err
		}
		if err := k.CloseProposal(ctx, oldest.K2()); err != nil {
			return err
		}
	}
	return nil
}

// removeVote also removes the vote from x/gov, whose own tally did not run.
func (k Keeper) removeVote(ctx context.Context, key collections.Pair[uint64, string]) error {
	if k.votingWiring.source != nil {
		voter, err := k.addressCodec.StringToBytes(key.K2())
		if err != nil {
			return err
		}
		if err := k.votingWiring.source.RemoveVote(ctx, key.K1(), voter); err != nil {
			return err
		}
	}
	return k.ProposalVoters.Remove(ctx, key)
}

// clearEndedProposals deletes who voted on the oldest ended proposal.
func (k Keeper) clearEndedProposals(ctx context.Context) error {
	proposalID, found, err := firstVotingKey(ctx, k.EndedProposals, nil)
	if err != nil || !found {
		return err
	}
	voters, err := votingKeyBatch(ctx, k.ProposalVoters.Iterate, collections.NewPrefixedPairRange[uint64, string](proposalID))
	if err != nil {
		return err
	}
	for _, voter := range voters {
		if err := k.removeVote(ctx, voter); err != nil {
			return err
		}
	}
	if len(voters) == maxVotingPrunePerBlock {
		return nil
	}
	// At most one row per validator.
	if err := k.ProposalValidatorVotes.Clear(ctx, collections.NewPrefixedPairRange[uint64, string](proposalID)); err != nil {
		return err
	}
	return k.EndedProposals.Remove(ctx, proposalID)
}

// votingRows is an iterator over a map or a key set.
type votingRows[K any] interface {
	Valid() bool
	Next()
	Key() (K, error)
	Close() error
}

// votingKeyBatch returns up to maxVotingPrunePerBlock keys. The iterator is closed
// before the caller deletes them.
func votingKeyBatch[K any, I votingRows[K]](ctx context.Context, iterate func(context.Context, collections.Ranger[K]) (I, error), ranger collections.Ranger[K]) ([]K, error) {
	rows, err := iterate(ctx, ranger)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var found []K
	for ; rows.Valid() && len(found) < maxVotingPrunePerBlock; rows.Next() {
		key, err := rows.Key()
		if err != nil {
			return nil, err
		}
		found = append(found, key)
	}
	return found, nil
}
