package keeper

import (
	"testing"

	"cosmossdk.io/collections"
	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/emission/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

func TestRevokedFlowOfAnOpenDayLeavesNoTrace(t *testing.T) {
	f := newLedger(t)
	f.block(testGenesisDay)
	kept, revoked := f.order(1, 10, 20, 1_000*to1), f.order(1, 10, 20, 70*to1)
	f.send(kept)
	want := exported(t, f)
	f.send(revoked)
	require.NoError(t, f.k.Whitelist.Remove(f.last, modelKey(testModel(1), 1)))
	require.NoError(t, f.k.RevokeOrderFlow(f.last, revoked, who(10)))
	require.NoError(t, f.k.Whitelist.Set(f.last, modelKey(testModel(1), 1), ledgerGenesis().Whitelist[0]))
	require.Equal(t, want, exported(t, f))

	// More than was recorded writes nothing.
	require.ErrorIs(t, f.k.RevokeOrderFlow(f.last, f.order(1, 10, 20, 1_001*to1), who(10)), types.ErrInvalidRequest)
	withChecker := kept
	withChecker.CheckerFees = []types.CheckerFee{{Checker: who(30), Amount: 1}}
	require.ErrorIs(t, f.k.RevokeOrderFlow(f.last, withChecker, who(10)), types.ErrInvalidRequest)
	unknown := kept
	unknown.Day--
	require.ErrorIs(t, f.k.RevokeOrderFlow(f.last, unknown, who(10)), types.ErrDayNotFound)
	require.Equal(t, want, exported(t, f))
	f.bank.disabled = true
	require.ErrorIs(t, f.k.RevokeOrderFlow(f.last, kept, who(10)), types.ErrDisabled)
}

// TestRevokedFlowBeforeTheMintCostsBothThatOrder revokes an order of a closed
// day: both lose what it earned them and nothing of another day.
func TestRevokedFlowBeforeTheMintCostsBothThatOrder(t *testing.T) {
	f := newLedger(t)
	f.block(testGenesisDay)
	f.send(f.order(1, 10, 20, 100*to1))
	f.block(testGenesisDay + 1)
	revoked := f.order(1, 10, 20, 100*to1)
	f.send(revoked)
	f.send(f.order(1, 10, 20, 300*to1))
	f.send(f.order(1, 11, 21, 400*to1))
	f.block(testGenesisDay + 2)
	require.NoError(t, f.k.RevokeOrderFlow(f.last, revoked, who(10)))
	pending, err := NewQueryServerImpl(f.k).Rewards(f.last, &types.QueryRewardsRequest{Address: who(20).String()})
	require.NoError(t, err)
	require.Equal(t, uint64((29+87)*to1), units(t, pending.TotalPending))
	f.run(testGenesisDay+3, testGenesisDay+7)
	require.Equal(t, uint64(29*to1), units(t, f.claim(who(20), 9).Amount), "the reward of the day before is whole")
	f.block(testGenesisDay + 8)
	f.checkBooks()
	require.Equal(t, uint64(87*to1), units(t, f.claim(who(20), 9).Amount))
	require.Equal(t, uint64((2+6)*to1), units(t, f.claim(who(10), 9).Amount))
	require.Equal(t, uint64(116*to1), units(t, f.claim(who(21), 9).Amount), "the others get what they had")
	gs, err := f.k.ExportGenesis(f.last)
	require.NoError(t, err)
	require.Empty(t, gs.RewardDebts)
	f.checkBooks()
}

// TestRevokedFlowAfterTheMintIsOwedByTheOneAtFault revokes an order that was
// paid for.
func TestRevokedFlowAfterTheMintIsOwedByTheOneAtFault(t *testing.T) {
	f := newLedger(t)
	f.block(testGenesisDay)
	revoked := f.order(1, 10, 20, 300*to1)
	f.send(revoked)
	f.block(testGenesisDay + 1)
	f.send(f.order(1, 10, 20, 100*to1))
	f.run(testGenesisDay+2, testGenesisDay+7)
	require.Equal(t, uint64(6*to1), units(t, f.claim(who(10), 1).Amount))
	require.ErrorIs(t, f.k.RevokeOrderFlow(f.last, revoked, who(11)), types.ErrInvalidRequest)
	require.NoError(t, f.k.RevokeOrderFlow(f.last, revoked, who(10)))
	debt, err := f.k.rewardDebt(f.last, who(10).String())
	require.NoError(t, err)
	require.Equal(t, uint64(6*to1), debt)
	gs, err := f.k.ExportGenesis(f.last)
	require.NoError(t, err)
	require.Len(t, gs.RewardDebts, 1)
	owing, err := NewQueryServerImpl(f.k).Rewards(f.last, &types.QueryRewardsRequest{Address: who(10).String()})
	require.NoError(t, err)
	require.Equal(t, uint64(6*to1), units(t, owing.OutstandingDebt))

	f.block(testGenesisDay + 8)
	f.checkBooks()
	require.Equal(t, uint64((87+29)*to1), units(t, f.claim(who(20), 9).Amount), "the node was not at fault")
	require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_NOOP, f.claim(who(10), 9).Status)
	debt, err = f.k.rewardDebt(f.last, who(10).String())
	require.NoError(t, err)
	require.Equal(t, uint64(4*to1), debt, "what the next reward did not cover stays owed")
	f.checkBooks()
}

func TestDispatchFlowKeepsTheGatewayAmount(t *testing.T) {
	f := newLedger(t)
	f.block(testGenesisDay)
	first, second := f.order(1, 10, 20, 100*to1), f.order(1, 10, 20, 50*to1)
	key := collections.Join4(testGenesisDay, who(10).String(), modelKey(testModel(1), 1), who(20).String())
	amounts := func() (uint64, uint64) {
		row, err := f.k.DayDispatchFlows.Get(f.last, key)
		require.NoError(t, err)
		return units(t, row.Amount), units(t, row.GatewayAmount)
	}
	unset := func() {
		row, err := f.k.DayDispatchFlows.Get(f.last, key)
		require.NoError(t, err)
		row.GatewayAmount = shared.Amount{}
		require.NoError(t, f.k.DayDispatchFlows.Set(f.last, key, row))
	}
	f.send(first)
	unset() // as a row from before the field existed
	f.send(second)
	all, gateway := amounts()
	require.Equal(t, uint64(150*to1), all)
	require.Equal(t, all, gateway)
	unset()
	require.NoError(t, f.k.RevokeOrderFlow(f.last, second, who(10)))
	all, gateway = amounts()
	require.Equal(t, uint64(100*to1), all)
	require.Equal(t, all, gateway)
}
