package keeper

import (
	"context"
	"errors"
	"fmt"

	"cosmossdk.io/collections"
	"cosmossdk.io/core/address"
	"github.com/cosmos/cosmos-sdk/codec"
	sdk "github.com/cosmos/cosmos-sdk/types"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"

	"github.com/TrueOpen/node/x/shared/modulekit"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/stakebook/types"
)

// Prefixes 69-72. None of these rows is in the genesis state; importVoting
// rebuilds the first two.
var (
	votingPruneQueuePrefix = collections.NewPrefix(69)
	openProposalsPrefix    = collections.NewPrefix(70)
	proposalVotersPrefix   = collections.NewPrefix(71)
	endedProposalsPrefix   = collections.NewPrefix(72)
)

// votingKey is (address, source, validator, height). The validator is empty
// for every source but DELEGATION, so it is a plain string here.
type votingKey = collections.Quad[string, uint32, string, uint64]

// VotingStore holds the switch from validator voting to stake voting, the
// voting power snapshots and the tallies.
type VotingStore struct {
	StakeVotingActive collections.Item[bool]
	// StakeVotingSinceTime is not there while the total is below the threshold.
	StakeVotingSinceTime   collections.Item[uint64]
	VotingCheckpoints      collections.Map[votingKey, types.VotingCheckpoint]
	VotingTotalCheckpoints collections.Map[uint64, types.VotingTotalCheckpoint]
	ProposalVotes          collections.Map[uint64, types.ProposalVoteState]
	ProposalValidatorVotes collections.Map[collections.Pair[uint64, string], types.ProposalValidatorVoteState]

	// VotingPruneQueue is keyed by height and checkpoint: once no read can go
	// below the height, the checkpoint is not needed any more.
	VotingPruneQueue collections.KeySet[collections.Pair[uint64, votingKey]]
	// OpenProposals is keyed by snapshot height and proposal, so its first row
	// is the oldest snapshot still in use.
	OpenProposals collections.KeySet[collections.Pair[uint64, uint64]]
	// ProposalVoters holds, by proposal and voter, who voted and how. What a voter
	// delegated is then already taken from its validators. x/gov has the same votes,
	// but only the newest of each voter once it calls its hook.
	ProposalVoters collections.Map[collections.Pair[uint64, string], govv1.Vote]
	// EndedProposals still have ProposalVoters or ProposalValidatorVotes rows
	// to delete.
	EndedProposals collections.KeySet[uint64]

	votingWiring *votingWiring
}

func newVotingStore(sb *collections.SchemaBuilder, cdc codec.Codec, addressCodec address.Codec) VotingStore {
	addressKey := shared.AddressStringKeyCodec{AddressCodec: addressCodec}
	checkpointKey := collections.QuadKeyCodec(addressKey, collections.Uint32Key, collections.StringKey, collections.Uint64Key)
	return VotingStore{
		StakeVotingActive:      collections.NewItem(sb, types.StakeVotingActiveKey, "stake_voting_active", collections.BoolValue),
		StakeVotingSinceTime:   collections.NewItem(sb, types.StakeVotingSinceTimeKey, "stake_voting_since_time", collections.Uint64Value),
		VotingCheckpoints:      collections.NewMap(sb, types.VotingCheckpointsPrefix, "voting_checkpoints", checkpointKey, codec.CollValue[types.VotingCheckpoint](cdc)),
		VotingTotalCheckpoints: collections.NewMap(sb, types.VotingTotalCheckpointsPrefix, "voting_total_checkpoints", collections.Uint64Key, codec.CollValue[types.VotingTotalCheckpoint](cdc)),
		ProposalVotes:          collections.NewMap(sb, types.ProposalVotesPrefix, "proposal_votes", collections.Uint64Key, codec.CollValue[types.ProposalVoteState](cdc)),
		ProposalValidatorVotes: collections.NewMap(sb, types.ProposalValidatorVotesPrefix, "proposal_validator_votes",
			collections.PairKeyCodec(collections.Uint64Key, addressKey), codec.CollValue[types.ProposalValidatorVoteState](cdc)),
		VotingPruneQueue: collections.NewKeySet(sb, votingPruneQueuePrefix, "voting_prune_queue", collections.PairKeyCodec(collections.Uint64Key, checkpointKey)),
		OpenProposals:    collections.NewKeySet(sb, openProposalsPrefix, "open_proposals", collections.PairKeyCodec(collections.Uint64Key, collections.Uint64Key)),
		ProposalVoters:   collections.NewMap(sb, proposalVotersPrefix, "proposal_voters", collections.PairKeyCodec(collections.Uint64Key, addressKey), codec.CollValue[govv1.Vote](cdc)),
		EndedProposals:   collections.NewKeySet(sb, endedProposalsPrefix, "ended_proposals", collections.Uint64Key),
		votingWiring:     &votingWiring{},
	}
}

func votingKeyOf(v types.VotingCheckpoint) votingKey {
	return collections.Join4(v.Address, uint32(v.Source), v.ValidatorAddress, v.Height)
}

func (s VotingStore) importVoting(ctx context.Context, gs types.GenesisState) error {
	if err := s.StakeVotingActive.Set(ctx, gs.StakeVotingActive); err != nil {
		return err
	}
	if gs.StakeVotingSinceTime != 0 {
		if err := s.StakeVotingSinceTime.Set(ctx, gs.StakeVotingSinceTime); err != nil {
			return err
		}
	}
	// A row at or above the first height of this chain would hide the changes
	// made below it.
	firstHeight := uint64(max(sdk.UnwrapSDKContext(ctx).BlockHeight(), 1))
	for i, v := range gs.VotingCheckpoints {
		if v.Height >= firstHeight {
			return fmt.Errorf("voting_checkpoints[%d]: height %d is not below the first height %d", i, v.Height, firstHeight)
		}
		shares, err := checkVotingRow(v)
		if err != nil {
			return fmt.Errorf("voting_checkpoints[%d]: %w", i, err)
		}
		if shares != v.Shares {
			return fmt.Errorf("voting_checkpoints[%d]: shares %q are not canonical", i, v.Shares)
		}
	}
	for i, v := range gs.VotingTotalCheckpoints {
		if v.Height >= firstHeight {
			return fmt.Errorf("voting_total_checkpoints[%d]: height %d is not below the first height %d", i, v.Height, firstHeight)
		}
	}
	if err := modulekit.ImportRows(ctx, "voting_checkpoints", s.VotingCheckpoints, gs.VotingCheckpoints, votingKeyOf); err != nil {
		return err
	}
	if err := modulekit.ImportRows(ctx, "voting_total_checkpoints", s.VotingTotalCheckpoints, gs.VotingTotalCheckpoints,
		func(v types.VotingTotalCheckpoint) uint64 { return v.Height }); err != nil {
		return err
	}
	if err := modulekit.ImportRows(ctx, "proposal_votes", s.ProposalVotes, gs.ProposalVotes,
		func(v types.ProposalVoteState) uint64 { return v.ProposalId }); err != nil {
		return err
	}
	if err := modulekit.ImportRows(ctx, "proposal_validator_votes", s.ProposalValidatorVotes, gs.ProposalValidatorVotes,
		func(v types.ProposalValidatorVoteState) collections.Pair[uint64, string] {
			return collections.Join(v.ProposalId, v.ValidatorAddress)
		}); err != nil {
		return err
	}
	for i, v := range gs.ProposalVotes {
		if !votedTier(v.Tier) || v.SnapshotHeight >= firstHeight {
			return fmt.Errorf("proposal_votes[%d]: invalid tier or snapshot height", i)
		}
		// Empty means that voting has not started.
		if rule := v.TierParams; rule != (types.VoteTierParams{}) &&
			(rule.QuorumBps == 0 || rule.QuorumBps > 10_000 || rule.ThresholdDenominator == 0 || rule.ThresholdNumerator >= rule.ThresholdDenominator) {
			return fmt.Errorf("proposal_votes[%d]: invalid pass rule", i)
		}
		// The genesis state does not say which proposals have ended. All count
		// as open until releaseEndedProposals asks x/gov.
		if err := s.OpenProposals.Set(ctx, collections.Join(v.SnapshotHeight, v.ProposalId)); err != nil {
			return err
		}
	}
	for i, v := range gs.ProposalValidatorVotes {
		known, err := s.ProposalVotes.Has(ctx, v.ProposalId)
		if err != nil {
			return err
		}
		if !known {
			return fmt.Errorf("proposal_validator_votes[%d]: proposal %d has no snapshot", i, v.ProposalId)
		}
	}
	return s.indexImportedCheckpoints(ctx)
}

// indexImportedCheckpoints rebuilds the prune queue and checks the newest rows
// against each other: a total that is not the sum of its parts would later
// make an honest withdrawal fail.
func (s VotingStore) indexImportedCheckpoints(ctx context.Context) error {
	latest, replaced, err := s.latestCheckpoints(ctx)
	if err != nil {
		return err
	}
	for _, r := range replaced {
		if err := s.queueCheckpoint(ctx, r.row, r.byHeight); err != nil {
			return err
		}
	}
	var sum uint64
	delegated := map[string]*votingShareBook{}
	for _, row := range latest {
		if emptyVotingRow(row) {
			if err := s.queueCheckpoint(ctx, row, row.Height); err != nil {
				return err
			}
		}
		power, err := shared.ParseAmount(row.Power)
		if err != nil {
			return err
		}
		if sum+power < sum {
			return types.ErrVotingBook.Wrap("the total voting power overflows")
		}
		sum += power
		switch row.Source {
		case types.VotingPowerSource_VOTING_POWER_SOURCE_DELEGATION:
			held := &votingSharesOf(delegated, row.ValidatorAddress).held
			shares, err := parseVotingShares(row.Shares)
			if err != nil {
				return err
			}
			held.Add(held, shares)
		case types.VotingPowerSource_VOTING_POWER_SOURCE_DELEGATED_TO_VALIDATOR:
			shares, err := parseVotingShares(row.Shares)
			if err != nil {
				return err
			}
			votingSharesOf(delegated, row.Address).total.Set(shares)
		}
	}
	total, err := s.totalAt(ctx, ^uint64(0))
	if err != nil {
		return err
	}
	if total != sum {
		return types.ErrVotingBook.Wrapf("the newest total is %d, its parts add up to %d", total, sum)
	}
	for _, row := range latest {
		if row.Source == types.VotingPowerSource_VOTING_POWER_SOURCE_DELEGATION && !votingSharesOf(delegated, row.ValidatorAddress).covered() {
			return types.ErrVotingBook.Wrapf("the delegators of %s hold more than its total shares", row.ValidatorAddress)
		}
	}
	return nil
}

// replacedCheckpoint is a row and the height of the one after it.
type replacedCheckpoint struct {
	row      types.VotingCheckpoint
	byHeight uint64
}

// latestCheckpoints returns, in key order, the newest row of every (address,
// source, validator) and the older rows.
func (s VotingStore) latestCheckpoints(ctx context.Context) (latest []types.VotingCheckpoint, replaced []replacedCheckpoint, err error) {
	err = s.VotingCheckpoints.Walk(ctx, nil, func(_ votingKey, row types.VotingCheckpoint) (bool, error) {
		if n := len(latest); n > 0 {
			last := latest[n-1]
			if last.Address == row.Address && last.Source == row.Source && last.ValidatorAddress == row.ValidatorAddress {
				latest[n-1] = row
				replaced = append(replaced, replacedCheckpoint{row: last, byHeight: row.Height})
				return false, nil
			}
		}
		latest = append(latest, row)
		return false, nil
	})
	return latest, replaced, err
}

func (s VotingStore) exportVoting(ctx context.Context, gs *types.GenesisState) (err error) {
	if gs.StakeVotingActive, err = s.StakeVotingActive.Get(ctx); err != nil {
		return err
	}
	if gs.StakeVotingSinceTime, err = s.StakeVotingSinceTime.Get(ctx); err != nil && !errors.Is(err, collections.ErrNotFound) {
		return err
	}
	if gs.VotingCheckpoints, err = modulekit.ExportRows(ctx, "voting_checkpoints", s.VotingCheckpoints); err != nil {
		return err
	}
	if gs.VotingTotalCheckpoints, err = modulekit.ExportRows(ctx, "voting_total_checkpoints", s.VotingTotalCheckpoints); err != nil {
		return err
	}
	if gs.ProposalVotes, err = modulekit.ExportRows(ctx, "proposal_votes", s.ProposalVotes); err != nil {
		return err
	}
	gs.ProposalValidatorVotes, err = modulekit.ExportRows(ctx, "proposal_validator_votes", s.ProposalValidatorVotes)
	return err
}
