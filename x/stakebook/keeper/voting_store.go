package keeper

import (
	"context"

	"cosmossdk.io/collections"

	"github.com/TrueOpen/node/x/stakebook/types"
)

// VotingStore holds the switch from validator voting to stake voting. The
// snapshot rows are added together with the rules that write them.
type VotingStore struct {
	StakeVotingActive collections.Item[bool]
}

func newVotingStore(sb *collections.SchemaBuilder) VotingStore {
	return VotingStore{
		StakeVotingActive: collections.NewItem(sb, types.StakeVotingActiveKey, "stake_voting_active", collections.BoolValue),
	}
}

func (s VotingStore) importVoting(ctx context.Context, gs types.GenesisState) error {
	return s.StakeVotingActive.Set(ctx, gs.StakeVotingActive)
}

func (s VotingStore) exportVoting(ctx context.Context, gs *types.GenesisState) (err error) {
	gs.StakeVotingActive, err = s.StakeVotingActive.Get(ctx)
	return err
}
