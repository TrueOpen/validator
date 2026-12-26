package keeper

import (
	"context"

	"cosmossdk.io/collections"
	"cosmossdk.io/core/address"
	"github.com/cosmos/cosmos-sdk/codec"

	"github.com/TrueOpen/node/x/shared/modulekit"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/stakebook/types"
)

// votingKey is (address, source, validator, height). The validator is empty
// for every source but DELEGATION, so it is a plain string here.
type votingKey = collections.Quad[string, uint32, string, uint64]

// VotingStore holds the switch from validator voting to stake voting, the
// voting power snapshots and the tallies.
type VotingStore struct {
	StakeVotingActive      collections.Item[bool]
	VotingCheckpoints      collections.Map[votingKey, types.VotingCheckpoint]
	VotingTotalCheckpoints collections.Map[uint64, types.VotingTotalCheckpoint]
	ProposalVotes          collections.Map[uint64, types.ProposalVoteState]
	ProposalValidatorVotes collections.Map[collections.Pair[uint64, string], types.ProposalValidatorVoteState]
}

func newVotingStore(sb *collections.SchemaBuilder, cdc codec.Codec, addressCodec address.Codec) VotingStore {
	addressKey := shared.AddressStringKeyCodec{AddressCodec: addressCodec}
	return VotingStore{
		StakeVotingActive: collections.NewItem(sb, types.StakeVotingActiveKey, "stake_voting_active", collections.BoolValue),
		VotingCheckpoints: collections.NewMap(sb, types.VotingCheckpointsPrefix, "voting_checkpoints",
			collections.QuadKeyCodec(addressKey, collections.Uint32Key, collections.StringKey, collections.Uint64Key),
			codec.CollValue[types.VotingCheckpoint](cdc)),
		VotingTotalCheckpoints: collections.NewMap(sb, types.VotingTotalCheckpointsPrefix, "voting_total_checkpoints", collections.Uint64Key, codec.CollValue[types.VotingTotalCheckpoint](cdc)),
		ProposalVotes:          collections.NewMap(sb, types.ProposalVotesPrefix, "proposal_votes", collections.Uint64Key, codec.CollValue[types.ProposalVoteState](cdc)),
		ProposalValidatorVotes: collections.NewMap(sb, types.ProposalValidatorVotesPrefix, "proposal_validator_votes",
			collections.PairKeyCodec(collections.Uint64Key, addressKey), codec.CollValue[types.ProposalValidatorVoteState](cdc)),
	}
}

func (s VotingStore) importVoting(ctx context.Context, gs types.GenesisState) error {
	if err := s.StakeVotingActive.Set(ctx, gs.StakeVotingActive); err != nil {
		return err
	}
	if err := modulekit.ImportRows(ctx, "voting_checkpoints", s.VotingCheckpoints, gs.VotingCheckpoints,
		func(v types.VotingCheckpoint) votingKey {
			return collections.Join4(v.Address, uint32(v.Source), v.ValidatorAddress, v.Height)
		}); err != nil {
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
	return modulekit.ImportRows(ctx, "proposal_validator_votes", s.ProposalValidatorVotes, gs.ProposalValidatorVotes,
		func(v types.ProposalValidatorVoteState) collections.Pair[uint64, string] {
			return collections.Join(v.ProposalId, v.ValidatorAddress)
		})
}

func (s VotingStore) exportVoting(ctx context.Context, gs *types.GenesisState) (err error) {
	if gs.StakeVotingActive, err = s.StakeVotingActive.Get(ctx); err != nil {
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
