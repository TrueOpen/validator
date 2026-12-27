package app

import (
	"testing"

	"cosmossdk.io/collections"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	"github.com/stretchr/testify/require"

	emissionkeeper "github.com/TrueOpen/node/x/emission/keeper"
	emissiontypes "github.com/TrueOpen/node/x/emission/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	stakebookkeeper "github.com/TrueOpen/node/x/stakebook/keeper"
	stakebooktypes "github.com/TrueOpen/node/x/stakebook/types"
	timelockkeeper "github.com/TrueOpen/node/x/timelock/keeper"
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

func TestGenesisStakesNeedTheirCoins(t *testing.T) {
	app := newTestApp(t)
	state, _ := nativeTokenGenesis(t, app)
	var gs stakebooktypes.GenesisState
	app.AppCodec().MustUnmarshalJSON(state[stakebooktypes.ModuleName], &gs)
	gs.NextUnbondingId = 3
	gs.GatewayStakes = []stakebooktypes.GatewayStake{{GatewayAddress: gs.ChannelStakes[0].ChannelAddress, Real: shared.NewAmount(0), Bootstrap: shared.NewAmount(0),
		Unbonding: []stakebooktypes.UnbondingEntry{{Id: 2, Amount: shared.NewAmount(1), StartTime: 1, MatureTime: 2}}}}
	state[stakebooktypes.ModuleName] = app.AppCodec().MustMarshalJSON(&gs)
	require.ErrorContains(t, initChain(app, state), "less than the 22 of all stakes")
}

// Without x/staking behind the stakebook no validator earns and nobody can delegate.
func TestStakebookSeesTheConsensusValidators(t *testing.T) {
	app, ctx, _, cons := doubleSignChain(t)
	_, err := app.StakebookKeeper.RewardValidators(ctx)
	require.NoError(t, err)
	_, _, err = app.StakebookKeeper.RewardSigner(ctx, cons)
	require.NoError(t, err)
	require.NoError(t, app.StakebookKeeper.CheckOperatorWiring())
	require.ErrorContains(t, stakebookkeeper.Keeper{}.CheckOperatorWiring(), "SetOperatorLinks was not called")
	require.NoError(t, app.StakebookKeeper.CheckBootstrapWiring())
	require.ErrorContains(t, stakebookkeeper.Keeper{}.CheckBootstrapWiring(), "SetBootstrapOperatorCheck was not called")
	require.NoError(t, app.TimelockKeeper.CheckWiring())
	require.ErrorContains(t, timelockkeeper.Keeper{}.CheckWiring(), "SetCancellerCheck was not called")
}

func TestActivateEconomicsLeavesOtherChainsAlone(t *testing.T) {
	plain := newTestApp(t)
	state, valHash := minimalGenesisMap(t, plain)
	require.NoError(t, initChain(plain, state))
	commitFirstBlocks(t, plain, valHash, 1)
	ctx := plain.NewUncachedContext(false, cmtproto.Header{ChainID: SimAppChainID, Height: 2})
	before, err := plain.HubKeeper.Params.Get(ctx)
	require.NoError(t, err)
	require.NoError(t, plain.activateEconomics(ctx, proposedEconomics()))
	after, err := plain.HubKeeper.Params.Get(ctx)
	require.NoError(t, err)
	require.Equal(t, before, after, "a chain without the native token is left alone")
}

// The hub copy x/stakebook holds must see open tasks. Without them it refuses to
// answer, and no bootstrap funds behind a GPU node ever come back.
func TestStakebookHubSeesTheTasks(t *testing.T) {
	app := newTestApp(t)
	state, valHash := nativeTokenGenesis(t, app)
	require.NoError(t, initChain(app, state))
	commitFirstBlocks(t, app, valHash, 1)
	ctx := app.NewContext(true)
	hub := ProvideStakebookHub(app.HubKeeper)
	hub.connect(app.TaskKeeper)
	busy, err := hub.HasOpenServiceDuties(ctx, sdk.AccAddress(make([]byte, 20)))
	require.NoError(t, err)
	require.False(t, busy)
	gateway, validator, err := hub.ProtocolFeeParts(ctx)
	require.NoError(t, err)
	require.Zero(t, gateway+validator)

	supply, err := emissionkeeper.NewQueryServerImpl(app.EmissionKeeper).Supply(ctx, &emissiontypes.QuerySupplyRequest{})
	require.NoError(t, err)
	require.Equal(t, shared.NewAmount(nativeGenesisSupply), supply.MintedTotal)
	day, err := app.EmissionKeeper.GenesisDay(ctx)
	require.NoError(t, err)
	require.Equal(t, uint64(20_500), day)
}
