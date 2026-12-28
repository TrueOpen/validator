package app

import (
	"testing"
	"time"

	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"
)

// validatorChain is a running chain whose one validator is run by testAccount(8).
func validatorChain(t *testing.T) (*App, sdk.Context) {
	t.Helper()
	app := newTestApp(t)
	state, valHash := minimalGenesisMap(t, app)
	var staking stakingtypes.GenesisState
	app.AppCodec().MustUnmarshalJSON(state[stakingtypes.ModuleName], &staking)
	require.Len(t, staking.Validators, 1)
	staking.Validators[0].OperatorAddress = sdk.ValAddress(testAccount(8)).String()
	for i := range staking.Delegations {
		staking.Delegations[i].ValidatorAddress = staking.Validators[0].OperatorAddress
	}
	state[stakingtypes.ModuleName] = app.AppCodec().MustMarshalJSON(&staking)
	require.NoError(t, initChain(app, state))
	commitFirstBlocks(t, app, valHash, 1)
	return app, app.NewUncachedContext(false, cmtproto.Header{ChainID: SimAppChainID, Height: 50, Time: time.Unix(1_800_000_000, 0).UTC()})
}

// Three validators with one vote each. More than half of them have to say yes when the
// chain has real value. Elsewhere one is enough for x/gov.
func TestMostValidatorsHaveToSayYes(t *testing.T) {
	app, ctx := validatorChain(t)
	delegations, err := app.StakingKeeper.GetAllDelegations(ctx)
	require.NoError(t, err)
	require.Len(t, delegations, 1)
	first, err := app.StakingKeeper.GetValidator(ctx, sdk.ValAddress(testAccount(8)))
	require.NoError(t, err)
	// The others are copies of the validator of the genesis.
	voters := []sdk.AccAddress{sdk.MustAccAddressFromBech32(delegations[0].DelegatorAddress), testAccount(0x62), testAccount(0x63)}
	last := first
	for _, voter := range voters[1:] {
		last.OperatorAddress = sdk.ValAddress(voter).String()
		require.NoError(t, app.StakingKeeper.SetValidator(ctx, last))
		require.NoError(t, app.StakingKeeper.SetValidatorByPowerIndex(ctx, last))
		require.NoError(t, app.StakingKeeper.SetDelegation(ctx, stakingtypes.NewDelegation(voter.String(), last.OperatorAddress, last.DelegatorShares)))
	}
	passes := func(ctx sdk.Context, chainID string, options ...govv1.VoteOption) bool {
		t.Helper()
		ctx, _ = ctx.WithChainID(chainID).CacheContext()
		proposal, err := app.GovKeeper.SubmitProposal(ctx, []sdk.Msg{banktypes.NewMsgSetSendEnabled(app.GovKeeper.GetAuthority(), nil, nil)}, "", "t", "t", voters[0], false)
		require.NoError(t, err)
		require.NoError(t, app.GovKeeper.ActivateVotingPeriod(ctx, proposal))
		for i, option := range options {
			require.NoError(t, app.GovKeeper.AddVote(ctx, proposal.Id, voters[i], govv1.NewNonSplitVoteOption(option), ""))
		}
		proposal, err = app.GovKeeper.Proposals.Get(ctx, proposal.Id)
		require.NoError(t, err)
		passes, burn, _, err := app.GovKeeper.Tally(ctx, proposal)
		require.NoError(t, err)
		require.False(t, burn)
		return passes
	}
	const yes, abstain, no = govv1.OptionYes, govv1.OptionAbstain, govv1.OptionNo
	require.True(t, passes(ctx, "trueopen-testnet-1", yes), "one of three, as x/gov has it")
	require.False(t, passes(ctx, "trueopen-1", yes))
	require.False(t, passes(ctx, "trueopen-1", yes, abstain, abstain), "abstaining is no approval")
	require.True(t, passes(ctx, "trueopen-1", yes, yes))
	require.True(t, passes(ctx, "trueopen-1", yes, yes, no))
	require.False(t, passes(ctx, "trueopen-1", no, no, yes))
	require.False(t, passes(ctx, "trueopen-1"))

	// Two are left when one is jailed. One of two is not more than half.
	require.NoError(t, app.StakingKeeper.DeleteValidatorByPowerIndex(ctx, last))
	require.False(t, passes(ctx, "trueopen-1", yes))
	require.False(t, passes(ctx, "trueopen-1", yes, no, yes), "the third is jailed")
	require.True(t, passes(ctx, "trueopen-1", yes, yes))
}
