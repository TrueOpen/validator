package app

import (
	"bytes"
	"testing"
	"time"

	"cosmossdk.io/collections"
	sdkmath "cosmossdk.io/math"
	upgradetypes "cosmossdk.io/x/upgrade/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	"github.com/stretchr/testify/require"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	stakebookkeeper "github.com/TrueOpen/node/x/stakebook/keeper"
	stakebooktypes "github.com/TrueOpen/node/x/stakebook/types"
	tasktypes "github.com/TrueOpen/node/x/task/types"
	timelocktypes "github.com/TrueOpen/node/x/timelock/types"
)

// nativeChain is a running chain with the native token, just before the upgrade.
func nativeChain(t *testing.T) (*App, sdk.Context) {
	t.Helper()
	app := newTestApp(t)
	state, valHash := nativeTokenGenesis(t, app)
	require.NoError(t, initChain(app, state))
	commitFirstBlocks(t, app, valHash, 1)
	return app, app.NewUncachedContext(false, cmtproto.Header{ChainID: SimAppChainID, Height: 2, Time: time.Unix(20_600*86_400, 0).UTC()})
}

func testAccount(b byte) sdk.AccAddress { return append(sdk.AccAddress{b}, make([]byte, 19)...) }

// Under the fee rule a chain has at the upgrade, a gateway gets its matured stake
// back, but not while an order it accepted before the upgrade is open.
func TestEconModulesUpgradeHoldsAGatewayToItsOpenOrders(t *testing.T) {
	app, ctx := nativeChain(t)
	params, err := app.TaskKeeper.Params.Get(ctx)
	require.NoError(t, err)
	require.NotEqual(t, uint64(tasktypes.TaskFeeRuleVersionV5), uint64(params.Fee.FeeRuleVersion))
	gateway := testAccount(77)
	require.NoError(t, app.StakebookKeeper.GatewayStakes.Set(ctx, gateway.String(), stakebooktypes.GatewayStake{
		GatewayAddress: gateway.String(), Real: shared.NewAmount(0), Bootstrap: shared.NewAmount(0),
		Unbonding: []stakebooktypes.UnbondingEntry{{Id: 1, Amount: shared.NewAmount(5), StartTime: 1, MatureTime: 100}},
	}))
	task := tasktypes.TaskKey(bytes.Repeat([]byte{3}, 32))
	require.NoError(t, app.TaskKeeper.TaskCore.Set(ctx, task, tasktypes.TaskCoreState{TaskId: task}))
	require.NoError(t, app.TaskKeeper.TaskBudget.Set(ctx, task, tasktypes.TaskBudgetState{TaskId: task, RoutingFeePayee: gateway.String()}))

	require.ErrorContains(t, app.econModulesUpgrade().afterMigrations(ctx), "less than the 26 of all stakes")
	require.NoError(t, app.BankKeeper.SendCoinsFromAccountToModule(ctx, testAccount(1), stakebooktypes.ModuleName, sdk.NewCoins(sdk.NewInt64Coin(shared.NativeDenom, 5))))
	require.NoError(t, app.econModulesUpgrade().afterMigrations(ctx))

	withdraw := func() string {
		res, err := stakebookkeeper.NewMsgServerImpl(app.StakebookKeeper).WithdrawUnbonded(ctx, &stakebooktypes.MsgWithdrawUnbonded{OwnerAddress: gateway.String()})
		require.NoError(t, err)
		return res.Amount.AtomicUnits
	}
	require.Equal(t, "0", withdraw(), "the order is open")
	require.NoError(t, app.TaskKeeper.Econ.GatewayOpenOrders.Clear(ctx, nil))
	require.Equal(t, "5", withdraw())
	require.Equal(t, sdkmath.NewInt(5), app.BankKeeper.GetBalance(ctx, gateway, shared.NativeDenom).Amount)
}

func TestEconModulesUpgradeChecksTheReferencesBetweenModules(t *testing.T) {
	app, ctx := nativeChain(t)
	require.NoError(t, app.HubKeeper.BuilderSetTaskRef.Set(ctx,
		hubtypes.NewBuilderSetTaskRefKey(bytes.Repeat([]byte{0x60}, 32), 1),
		hubtypes.BuilderSetTaskRefState{TaskId: bytes.Repeat([]byte{0x61}, 32), BuilderSetVersion: 1, AcquiredHeight: 1},
	))
	require.ErrorContains(t, app.econModulesUpgrade().afterMigrations(ctx), "BuilderSet task reference is non-canonical")
}

// A proposal from before the upgrade was not held to the timelock. x/gov would run
// its messages in the block it passes in.
func TestEconModulesUpgradeEndsProposalsThatSkipTheTimelock(t *testing.T) {
	app, ctx := nativeChain(t)
	depositor, voter := testAccount(1), testAccount(2)
	deposit := sdk.NewCoins(sdk.NewInt64Coin(shared.NativeDenom, 9))
	content, err := govv1.NewLegacyContent(&hubtypes.ReplaceBuilderSetV1{}, "gov")
	require.NoError(t, err)
	propose := func(id uint64, voting bool, messages ...sdk.Msg) {
		now := ctx.BlockTime()
		proposal, err := govv1.NewProposal(messages, id, now, now.Add(time.Hour), "", "title", "summary", depositor, false)
		require.NoError(t, err)
		require.NoError(t, app.GovKeeper.SetProposal(ctx, proposal))
		require.NoError(t, app.GovKeeper.InactiveProposalsQueue.Set(ctx, collections.Join(now.Add(time.Hour), id), id))
		require.NoError(t, app.BankKeeper.SendCoinsFromAccountToModule(ctx, depositor, govtypes.ModuleName, deposit))
		require.NoError(t, app.GovKeeper.SetDeposit(ctx, govv1.NewDeposit(id, depositor, deposit)))
		if voting {
			require.NoError(t, app.GovKeeper.ActivateVotingPeriod(ctx, proposal))
			require.NoError(t, app.GovKeeper.Votes.Set(ctx, collections.Join(id, voter), govv1.NewVote(id, voter, govv1.NewNonSplitVoteOption(govv1.OptionYes), "")))
		}
	}
	before := app.BankKeeper.GetBalance(ctx, depositor, shared.NativeDenom).Amount
	params := &hubtypes.MsgUpdateHubParams{}
	propose(11, true, params)
	propose(12, false, &stakebooktypes.MsgUpdateStakebookParams{})
	propose(13, true, content)
	propose(14, true, &timelocktypes.MsgQueueTimelocked{Messages: mustPack(t, params)})
	propose(15, false, &upgradetypes.MsgSoftwareUpgrade{})

	require.NoError(t, app.econModulesUpgrade().afterMigrations(ctx))
	failed := map[string]string{}
	for _, event := range ctx.EventManager().Events() {
		if result, ok := event.GetAttribute(govtypes.AttributeKeyProposalResult); ok && result.Value == govtypes.AttributeValueProposalFailed {
			id, _ := event.GetAttribute(govtypes.AttributeKeyProposalID)
			failed[id.Value] = event.Type
		}
	}
	require.Equal(t, map[string]string{
		"11": govtypes.EventTypeActiveProposal, "12": govtypes.EventTypeInactiveProposal, "13": govtypes.EventTypeActiveProposal,
	}, failed)
	for id, open := range map[uint64]bool{11: false, 12: false, 13: false, 14: true, 15: true} {
		proposal, err := app.GovKeeper.Proposals.Get(ctx, id)
		require.NoError(t, err)
		require.Equal(t, open, proposal.Status != govv1.StatusFailed, id)
		require.Equal(t, open, proposal.FailedReason == "", id)
		has, err := app.GovKeeper.Deposits.Has(ctx, collections.Join(id, depositor))
		require.NoError(t, err)
		require.Equal(t, open, has, id)
		has, err = app.GovKeeper.Votes.Has(ctx, collections.Join(id, voter))
		require.NoError(t, err)
		require.Equal(t, id == 14, has, id)
	}
	require.Equal(t, before.SubRaw(18), app.BankKeeper.GetBalance(ctx, depositor, shared.NativeDenom).Amount, "three deposits came back")
	queued := 0
	for _, queue := range []collections.Map[collections.Pair[time.Time, uint64], uint64]{app.GovKeeper.ActiveProposalsQueue, app.GovKeeper.InactiveProposalsQueue} {
		require.NoError(t, queue.Walk(ctx, nil, func(_ collections.Pair[time.Time, uint64], id uint64) (bool, error) {
			require.NotContains(t, []uint64{11, 12, 13}, id)
			queued++
			return false, nil
		}))
	}
	require.Equal(t, 3, queued, "proposals 1, 14 and 15 stay open")
}
