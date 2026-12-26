package app

import (
	"testing"

	"cosmossdk.io/collections"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	"github.com/stretchr/testify/require"
)

func TestProposalReaderFollowsGov(t *testing.T) {
	app := newTestApp(t)
	state, valHash := nativeTokenGenesis(t, app)
	require.NoError(t, initChain(app, state))
	commitFirstBlocks(t, app, valHash, 1)
	ctx := app.NewContextLegacy(true, cmtproto.Header{Height: 2, ChainID: SimAppChainID})

	reader := openProposals{app.GovKeeper}
	open, err := reader.IsProposalOpen(ctx, 9)
	require.NoError(t, err)
	require.False(t, open, "x/gov does not know the proposal")
	for status, want := range map[govv1.ProposalStatus]bool{
		govv1.StatusDepositPeriod: true, govv1.StatusVotingPeriod: true,
		govv1.StatusPassed: false, govv1.StatusRejected: false, govv1.StatusFailed: false,
	} {
		require.NoError(t, app.GovKeeper.Proposals.Set(ctx, 9, govv1.Proposal{Id: 9, Status: status}))
		open, err = reader.IsProposalOpen(ctx, 9)
		require.NoError(t, err)
		require.Equal(t, want, open, status.String())
	}
}

func TestCustodyAccountsHaveNoVotingPower(t *testing.T) {
	app := newTestApp(t)
	state, valHash := nativeTokenGenesis(t, app)
	require.NoError(t, initChain(app, state))
	commitFirstBlocks(t, app, valHash, 1)
	ctx := app.NewContextLegacy(true, cmtproto.Header{Height: 2, ChainID: SimAppChainID})

	custody, err := app.CustodyKeeper.Custodies.Get(ctx, 1)
	require.NoError(t, err)
	account, err := sdk.AccAddressFromBech32(custody.Address)
	require.NoError(t, err)
	other := sdk.AccAddress(make([]byte, 20))
	for _, holder := range []sdk.AccAddress{account, other} {
		require.NoError(t, app.StakebookKeeper.OnServiceBondChanged(ctx, holder, 1_000))
	}
	power, err := app.StakebookKeeper.VotingPowerAt(ctx, account, 2)
	require.NoError(t, err)
	require.Zero(t, power)
	power, err = app.StakebookKeeper.VotingPowerAt(ctx, other, 2)
	require.NoError(t, err)
	require.Equal(t, uint64(1_000), power)
}

// x/gov calls no hook when a proposal is cancelled. The block step must notice,
// or no checkpoint would ever be pruned.
func TestBlocksReleaseAProposalGovDoesNotHave(t *testing.T) {
	app := newTestApp(t)
	state, valHash := nativeTokenGenesis(t, app)
	var gov govv1.GenesisState
	app.AppCodec().MustUnmarshalJSON(state[govtypes.ModuleName], &gov)
	for _, inGov := range []bool{true, false} {
		if !inGov {
			app = newTestApp(t)
			gov.Proposals = nil
			state[govtypes.ModuleName] = app.AppCodec().MustMarshalJSON(&gov)
		}
		require.NoError(t, initChain(app, state))
		commitFirstBlocks(t, app, valHash, 3)
		open, err := app.StakebookKeeper.OpenProposals.Has(app.NewContext(true), collections.Join(uint64(0), uint64(1)))
		require.NoError(t, err)
		require.Equal(t, inGov, open)
	}
}
