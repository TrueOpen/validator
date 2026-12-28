package app

import (
	"bytes"
	"testing"
	"time"

	"cosmossdk.io/collections"
	upgradetypes "cosmossdk.io/x/upgrade/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	"github.com/stretchr/testify/require"

	custodykeeper "github.com/TrueOpen/node/x/custody/keeper"
	custodytypes "github.com/TrueOpen/node/x/custody/types"
	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	tasktypes "github.com/TrueOpen/node/x/task/types"
	timelocktypes "github.com/TrueOpen/node/x/timelock/types"
)

// One record out of line must not stop the chain at the height of the upgrade.
func TestUsdcModulesUpgradeGoesOnWithABadReference(t *testing.T) {
	app, ctx := custodyChain(t)
	require.NoError(t, app.HubKeeper.BuilderSetTaskRef.Set(ctx,
		hubtypes.NewBuilderSetTaskRefKey(bytes.Repeat([]byte{0x60}, 32), 1),
		hubtypes.BuilderSetTaskRefState{TaskId: bytes.Repeat([]byte{0x61}, 32), BuilderSetVersion: 1, AcquiredHeight: 1},
	))
	require.ErrorContains(t, app.EnsureCrossModuleReferences(ctx), "BuilderSet task reference is non-canonical")
	require.NoError(t, app.usdcModulesUpgrade().afterMigrations(ctx))
}

// Nor may a record of the Hub that this program cannot read.
func TestUsdcModulesUpgradeGoesOnWithUnreadableRecords(t *testing.T) {
	app, ctx := custodyChain(t)
	params, err := app.HubKeeper.Params.Get(ctx)
	require.NoError(t, err)
	params.SchemaVersion, params.Economics = hubtypes.HubParamsSchemaVersionV3, nil
	require.NoError(t, app.HubKeeper.Params.Set(ctx, params))
	store := ctx.KVStore(app.GetKey(hubtypes.StoreKey))
	model := func(fill byte) []byte {
		key, err := collections.EncodeKeyWithPrefix(app.HubKeeper.Model.GetPrefix(), app.HubKeeper.Model.KeyCodec(), bytes.Repeat([]byte{fill}, 32))
		require.NoError(t, err)
		return key
	}
	bond, err := collections.EncodeKeyWithPrefix(app.HubKeeper.ServiceBond.GetPrefix(), app.HubKeeper.ServiceBond.KeyCodec(), testAccount(3).String())
	require.NoError(t, err)
	unreadable := [][]byte{model(0x62), model(0x63), bond}
	for _, key := range unreadable {
		store.Set(key, []byte{0xff})
	}

	require.NoError(t, app.usdcModulesUpgrade().afterMigrations(ctx))
	params, err = app.HubKeeper.Params.Get(ctx)
	require.NoError(t, err)
	require.EqualValues(t, hubtypes.HubParamsSchemaVersionV4, params.SchemaVersion)
	var skipped []string
	for _, event := range ctx.EventManager().Events() {
		if event.Type == "hub_upgrade_record_skipped" {
			kind, _ := event.GetAttribute("kind")
			skipped = append(skipped, kind.Value)
		}
	}
	require.Equal(t, []string{"model", "model", "service_bond", "delisted_model", "delisted_model"}, skipped)
	for _, key := range unreadable {
		require.Equal(t, []byte{0xff}, store.Get(key))
	}
}

// A proposal from before the upgrade was not held to the timelock. x/gov would run
// its messages in the block it passes in.
func TestUsdcModulesUpgradeEndsProposalsThatSkipTheTimelock(t *testing.T) {
	app, ctx := custodyChain(t)
	depositor, voter := testAccount(1), testAccount(2)
	deposit := sdk.NewCoins(sdk.NewInt64Coin(hubtypes.DefaultBusinessDenom, 9))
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
	before := app.BankKeeper.GetBalance(ctx, depositor, hubtypes.DefaultBusinessDenom).Amount
	params := &hubtypes.MsgUpdateHubParams{}
	propose(11, true, params)
	propose(12, false, &tasktypes.MsgUpdateTaskParams{})
	propose(13, true, content)
	propose(14, true, &timelocktypes.MsgQueueTimelocked{Messages: mustPack(t, params)})
	propose(15, false, &upgradetypes.MsgCancelUpgrade{})

	require.NoError(t, app.usdcModulesUpgrade().afterMigrations(ctx))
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
	require.Equal(t, before.SubRaw(18), app.BankKeeper.GetBalance(ctx, depositor, hubtypes.DefaultBusinessDenom).Amount, "three deposits came back")
	queued := 0
	for _, queue := range []collections.Map[collections.Pair[time.Time, uint64], uint64]{app.GovKeeper.ActiveProposalsQueue, app.GovKeeper.InactiveProposalsQueue} {
		require.NoError(t, queue.Walk(ctx, nil, func(_ collections.Pair[time.Time, uint64], id uint64) (bool, error) {
			require.NotContains(t, []uint64{11, 12, 13}, id)
			queued++
			return false, nil
		}))
	}
	require.Equal(t, 2, queued, "proposals 14 and 15 stay open")
}

// A proposal that cannot be ended in full must not stop the chain either.
func TestUsdcModulesUpgradeGoesOnWithABadProposal(t *testing.T) {
	app, ctx := custodyChain(t)
	now, depositor := ctx.BlockTime(), testAccount(1)
	for _, id := range []uint64{11, 12} {
		proposal, err := govv1.NewProposal([]sdk.Msg{&hubtypes.MsgUpdateHubParams{}}, id, now, now.Add(time.Hour), "", "title", "summary", depositor, false)
		require.NoError(t, err)
		require.NoError(t, app.GovKeeper.SetProposal(ctx, proposal))
		require.NoError(t, app.GovKeeper.InactiveProposalsQueue.Set(ctx, collections.Join(now.Add(time.Hour), id), id))
	}
	unpaid := sdk.NewCoins(sdk.NewInt64Coin(hubtypes.DefaultBusinessDenom, 9))
	require.NoError(t, app.GovKeeper.SetDeposit(ctx, govv1.NewDeposit(11, depositor, unpaid)))
	// Nothing is stored under this one.
	require.NoError(t, app.GovKeeper.InactiveProposalsQueue.Set(ctx, collections.Join(now, uint64(10)), 10))

	require.NoError(t, app.usdcModulesUpgrade().afterMigrations(ctx))
	var faults []string
	for _, event := range ctx.EventManager().Events() {
		if event.Type == eventUpgradeProposalFault {
			id, _ := event.GetAttribute(govtypes.AttributeKeyProposalID)
			step, _ := event.GetAttribute("step")
			faults = append(faults, id.Value+" "+step.Value)
		}
	}
	require.Equal(t, []string{"10 read", "11 refund"}, faults)
	for _, id := range []uint64{11, 12} {
		proposal, err := app.GovKeeper.Proposals.Get(ctx, id)
		require.NoError(t, err)
		require.Equal(t, govv1.StatusFailed, proposal.Status, id)
	}
	kept, err := app.GovKeeper.Deposits.Has(ctx, collections.Join(uint64(11), depositor))
	require.NoError(t, err)
	require.True(t, kept, "a deposit that could not go back stays on record")
}

func TestUsdcModulesUpgradeShortensTheTestnetTimelock(t *testing.T) {
	app := bootAppMinimal(t)
	for chainID, want := range map[string]uint64{
		"trueopen-1": timelocktypes.MainnetMinDelaySeconds, "trueopen-testnet-1": timelocktypes.RecommendedTestnetDelaySeconds,
	} {
		ctx, _ := app.NewUncachedContext(false, cmtproto.Header{ChainID: chainID, Height: 2}).CacheContext()
		require.NoError(t, app.usdcModulesUpgrade().afterMigrations(ctx))
		params, err := app.TimelockKeeper.Params.Get(ctx)
		require.NoError(t, err)
		require.Equal(t, want, params.DelaySeconds, chainID)
	}
}

// Only the public testnet gets custody accounts from the upgrade. A mainnet has them
// from its genesis.
func TestUsdcModulesUpgradeOpensCustodyOnTheTestnetOnly(t *testing.T) {
	app := bootAppMinimal(t)
	for chainID, opened := range map[string]bool{"trueopen-testnet-1": true, "trueopen-testnet-2": false, "trueopen-1": false, SimAppChainID: false} {
		ctx, _ := app.NewUncachedContext(false, cmtproto.Header{ChainID: chainID, Height: 2, Time: time.Unix(1_800_000_000, 0)}).CacheContext()
		require.NoError(t, app.usdcModulesUpgrade().afterMigrations(ctx))
		genesis, err := app.CustodyKeeper.ExportGenesis(ctx)
		require.NoError(t, err)
		if !opened {
			require.Empty(t, genesis.Custodies, chainID)
			continue
		}
		require.Len(t, genesis.Custodies, 3)
		seen := map[string]bool{}
		for i, custody := range genesis.Custodies {
			require.Equal(t, uint64(i+1), custody.Id)
			require.Equal(t, uint32(3), custody.Threshold)
			require.Len(t, custody.MemberAddresses, 5)
			require.Equal(t, mainnetCustodyActions[custody.Id], custody.AllowedActions)
			for _, member := range custody.MemberAddresses {
				require.False(t, seen[member], "no key signs for two accounts")
				seen[member] = true
				require.True(t, app.AuthKeeper.HasAccount(ctx, sdk.MustAccAddressFromBech32(member)))
			}
		}
		// They work: a member proposes and two others agree.
		members := genesis.Custodies[0].MemberAddresses
		msgs := custodykeeper.NewMsgServerImpl(app.CustodyKeeper)
		proposal, err := msgs.CustodySetMembers(ctx, &custodytypes.MsgCustodySetMembers{
			MemberAddress: members[0], CustodyId: 1, MemberAddresses: members, Threshold: 4,
		})
		require.NoError(t, err)
		stored, err := app.CustodyKeeper.Proposals.Get(ctx, proposal.ProposalId)
		require.NoError(t, err)
		for _, member := range members[1:3] {
			_, err = msgs.CustodyApprove(ctx, &custodytypes.MsgCustodyApprove{MemberAddress: member, CustodyId: 1, ProposalId: stored.Id, ActionHash: stored.ActionHash})
			require.NoError(t, err)
		}
		stored, err = app.CustodyKeeper.Proposals.Get(ctx, stored.Id)
		require.NoError(t, err)
		require.Equal(t, custodytypes.CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_WAITING, stored.Status)
	}
}

func TestUsdcModulesUpgradeListsTasksWithoutTheirRefund(t *testing.T) {
	app := bootAppMinimal(t)
	ctx := app.NewUncachedContext(false, cmtproto.Header{ChainID: SimAppChainID, Height: 2})
	task := tasktypes.TaskKey(bytes.Repeat([]byte{3}, 32))
	require.NoError(t, app.TaskKeeper.TaskCore.Set(ctx, task, tasktypes.TaskCoreState{TaskId: task}))
	require.NoError(t, app.TaskKeeper.V1.AuditMeta.Set(ctx, task, tasktypes.TaskAuditMetaState{ForceClosedHeight: 1}))
	require.NoError(t, app.usdcModulesUpgrade().afterMigrations(ctx))
	listed, err := app.TaskKeeper.Sweep.UnrefundedTasks.Has(ctx, tasktypes.NewDeadlineIndexKey(1, task))
	require.NoError(t, err)
	require.True(t, listed)
}

// A chain with the native token must not go on without the modules that keep it.
func TestUsdcModulesUpgradeRefusesTheNativeToken(t *testing.T) {
	app := bootAppMinimal(t)
	ctx := app.NewUncachedContext(false, cmtproto.Header{ChainID: SimAppChainID, Height: 2})
	coins := sdk.NewCoins(sdk.NewInt64Coin(shared.NativeDenom, 1))
	fundMintAccount(t, app, ctx, coins)
	require.ErrorContains(t, app.usdcModulesUpgrade().afterMigrations(ctx), "there are 1uto1")
}
