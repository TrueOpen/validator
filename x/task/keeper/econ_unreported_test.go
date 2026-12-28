package keeper

import (
	"context"
	"fmt"
	"testing"
	"time"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

func unreportedRows(t *testing.T, f *v1Fixture) []types.UnreportedOrderState {
	t.Helper()
	rows, err := collectMapValues(f.ctx, f.keeper.Econ.UnreportedOrders)
	require.NoError(t, err)
	iter, err := f.keeper.Econ.UnreportedDue.Iterate(f.ctx, nil)
	require.NoError(t, err)
	due, err := iter.Keys()
	require.NoError(t, err)
	require.Len(t, due, len(rows), "one place in the queue for each row")
	for _, row := range rows {
		found, err := f.keeper.Econ.UnreportedDue.Has(f.ctx, collections.Join(row.NextAttemptHeight, types.NewTaskKey(row.TaskId)))
		require.NoError(t, err)
		require.True(t, found)
	}
	return rows
}

// An order that the day ledger refuses is paid all the same and written later, once, for
// the day it succeeds on.
func TestAnOrderTheLedgerRefusedIsReportedLater(t *testing.T) {
	f, stub := newFeeRule5Fixture(t, v1Price, 0)
	good, goodStub := newFeeRule5Fixture(t, v1Price, 0)
	want, _ := good.settleUnselected(t)
	stub.fail["OnOrderFinal"] = "error"
	settlement, events := f.settleUnselected(t)
	require.Equal(t, []string{"order_final"}, hookFailures(events))
	require.Zero(t, settlement.EmissionDay)
	require.Equal(t, shared.NewAmount(0), settlement.EmissionAmount)
	require.Equal(t, want.WorkerNet, settlement.WorkerNet)
	balances := f.balances()

	rows := unreportedRows(t, f)
	require.Len(t, rows, 1)
	require.Equal(t, settlement.ComputeAmount, rows[0].ComputeAmount)
	blocked, err := f.keeper.taskCleanupBlocked(f.ctx, f.taskKey)
	require.NoError(t, err)
	require.True(t, blocked, "the attempt needs the rows of the task")

	f.ctx = onEconDay(f.ctx, econTestDay+3)
	height := rows[0].NextAttemptHeight
	require.NoError(t, f.keeper.processUnreported(f.ctx, height-1))
	require.Equal(t, rows, unreportedRows(t, f), "not before it is due")
	for i, how := range []string{"error", "panic"} {
		stub.fail["OnOrderFinal"] = how
		require.NoError(t, f.keeper.processUnreported(f.ctx, height))
		height += unreportedRetryBlocks
		rows = unreportedRows(t, f)
		require.Len(t, rows, 1)
		require.Equal(t, height, rows[0].NextAttemptHeight)
		require.Equal(t, uint32(i+2), rows[0].FailedAttempts)
		again, err := f.keeper.ReadTaskSettlement(f.ctx, f.taskKey)
		require.NoError(t, err)
		require.Equal(t, settlement, again)
	}
	stub.fail["OnOrderFinal"] = "store"
	lost, _ := sdk.UnwrapSDKContext(f.ctx).CacheContext()
	require.PanicsWithValue(t, errStoreFault, func() { _ = f.keeper.processUnreported(lost, height) })

	delete(stub.fail, "OnOrderFinal")
	for range 2 {
		require.NoError(t, f.keeper.processUnreported(f.ctx, height+unreportedRetryBlocks))
	}
	require.Empty(t, unreportedRows(t, f))
	require.Len(t, stub.flows, 1, "once")
	expected := goodStub.flows[0]
	expected.Day = econTestDay + 3
	require.Equal(t, expected, stub.flows[0])
	after, err := f.keeper.ReadTaskSettlement(f.ctx, f.taskKey)
	require.NoError(t, err)
	require.Equal(t, econTestDay+3, after.EmissionDay)
	require.Equal(t, want.EmissionAmount, after.EmissionAmount)
	require.Equal(t, balances, f.balances(), "no money moves")
	require.NoError(t, types.ValidateTaskSettlementFeeRule(after))
}

// The end block runs the queue.
func TestTheEndBlockReportsWaitingOrders(t *testing.T) {
	f, stub := newFeeRule5Fixture(t, v1Price, 0)
	stub.fail["OnOrderFinal"] = "error"
	f.settleUnselected(t)
	delete(stub.fail, "OnOrderFinal")
	rows := unreportedRows(t, f)
	require.Len(t, rows, 1)
	f.ctx = sdk.UnwrapSDKContext(f.ctx).WithBlockHeight(int64(rows[0].NextAttemptHeight))
	require.NoError(t, f.keeper.v1EndBlock(f.ctx))
	require.Empty(t, unreportedRows(t, f))
	require.Len(t, stub.flows, 1)
}

// While an order waits its dispatch can be overturned, and a node that cheated on it can
// lose what it would still get.
func TestAWaitingOrderCanLoseItsEmission(t *testing.T) {
	checkers := []string{v1TestAddress(0xe7), v1TestAddress(0xe8)}
	for name, tc := range map[string]struct {
		change    func(*testing.T, *v1Fixture)
		compute   uint64
		checker   int
		forfeited int
	}{
		"nothing happens": {func(*testing.T, *v1Fixture) {}, v1Gross, 2, 0},
		"overturned":      {func(t *testing.T, f *v1Fixture) { require.NoError(t, f.keeper.setBasisOverturned(f.ctx, f.taskKey)) }, 0, 0, 0},
		"the Worker cheated": {func(_ *testing.T, f *v1Fixture) {
			f.keeper.forfeitDayReward(f.ctx, f.taskID, f.worker, false)
		}, 0, 2, 1},
		"a Checker cheated": {func(_ *testing.T, f *v1Fixture) {
			f.keeper.forfeitDayReward(f.ctx, f.taskID, checkers[0], true)
		}, v1Gross, 1, 0},
	} {
		t.Run(name, func(t *testing.T) {
			f, stub := newFeeRule5Fixture(t, v1Price, 0)
			stub.fail["OnOrderFinal"] = "error"
			f.settleUnselected(t)
			f.ctx = onEconDay(f.ctx, econTestDay+2)
			rows := unreportedRows(t, f)
			require.Len(t, rows, 1)
			for _, checker := range checkers {
				rows[0].CheckerFees = append(rows[0].CheckerFees, types.UnreportedCheckerFeeV1{CheckerAddress: checker, Amount: shared.NewAmount(40)})
			}
			require.NoError(t, f.keeper.setUnreported(f.ctx, rows[0]))
			delete(stub.fail, "OnOrderFinal")
			f.ctx = sdk.UnwrapSDKContext(f.ctx).WithEventManager(sdk.NewEventManager())
			tc.change(t, f)
			require.NoError(t, f.keeper.processUnreported(f.ctx, rows[0].NextAttemptHeight))
			require.Empty(t, hookFailures(sdk.UnwrapSDKContext(f.ctx).EventManager().Events()))
			require.Len(t, stub.forfeited, tc.forfeited)
			for _, taken := range stub.forfeited {
				require.Equal(t, fmt.Sprint(econTestDay, " ", f.worker, " ", false), taken, "the day the Worker took the order on")
			}
			compute, paid := uint64(0), 0
			for _, flow := range stub.flows {
				compute, paid = compute+flow.ComputeAmount, paid+len(flow.CheckerFees)
			}
			require.Equal(t, tc.compute, compute)
			require.Equal(t, tc.checker, paid)
		})
	}
}

// A waiting order keeps the check fees it was final with, also over an export.
func TestAWaitingOrderKeepsItsCheckFees(t *testing.T) {
	f, stub := newFeeRule5Fixture(t, v1Price, 0)
	f.settleUnselected(t)
	stub.flows = nil
	core, err := f.keeper.TaskCore.Get(f.ctx, f.taskKey)
	require.NoError(t, err)
	budget, err := f.keeper.TaskBudget.Get(f.ctx, f.taskKey)
	require.NoError(t, err)
	stub.fail["OnOrderFinal"] = "error"
	_, _, day := f.keeper.reportOrderFinal(f.ctx, core, budget, f.worker, 10, v1Gross, []V1VerifierFee{{Verifier: v1TestAddress(0xe7), Gross: 40}, {Verifier: v1TestAddress(0xe8)}})
	require.Zero(t, day)
	rows := unreportedRows(t, f)
	require.Len(t, rows, 1)
	require.Equal(t, []types.UnreportedCheckerFeeV1{{CheckerAddress: v1TestAddress(0xe7), Amount: shared.NewAmount(40)}}, rows[0].CheckerFees)

	var exported, again types.GenesisState
	require.NoError(t, f.keeper.exportFeeRule5Genesis(f.ctx, &exported))
	fresh := newV1FixtureUndispatched(t, false)
	fresh.ctx = sdk.UnwrapSDKContext(fresh.ctx).WithBlockHeight(int64(rows[0].NextAttemptHeight - unreportedRetryBlocks))
	require.NoError(t, fresh.keeper.initFeeRule5Genesis(fresh.ctx, exported))
	require.NoError(t, fresh.keeper.exportFeeRule5Genesis(fresh.ctx, &again))
	require.Equal(t, exported, again)
	require.Len(t, unreportedRows(t, fresh), 1)
	early := newV1FixtureUndispatched(t, false)
	early.ctx = sdk.UnwrapSDKContext(early.ctx).WithBlockHeight(0)
	require.NoError(t, early.keeper.initFeeRule5Genesis(early.ctx, exported))
	require.Equal(t, unreportedRetryBlocks, unreportedRows(t, early)[0].NextAttemptHeight, "a chain that starts again at height 0 does not wait for the old height")

	delete(stub.fail, "OnOrderFinal")
	require.NoError(t, f.keeper.processUnreported(f.ctx, rows[0].NextAttemptHeight))
	require.Empty(t, unreportedRows(t, f))
	require.Len(t, stub.flows, 1)
	require.Len(t, stub.flows[0].CheckerFees, 1)
	require.Equal(t, uint64(40), stub.flows[0].CheckerFees[0].Amount)
}

// Nothing waits for ever, and a task whose Worker nobody can explain does not wait.
func TestTheAttemptsEnd(t *testing.T) {
	f, stub := newFeeRule5Fixture(t, v1Price, 0)
	stub.fail["OnOrderFinal"] = "error"
	f.settleUnselected(t)
	row := unreportedRows(t, f)[0]
	require.Equal(t, blockSeconds(f.ctx), row.FirstFailedTime)
	at := func(after time.Duration) context.Context {
		return sdk.UnwrapSDKContext(f.ctx).WithBlockTime(time.Unix(int64(row.FirstFailedTime), 0).Add(after))
	}
	const keep = 28 * 24 * time.Hour
	for range 5_000 { // however many blocks there were
		require.NoError(t, f.keeper.processUnreported(at(keep-time.Second), row.NextAttemptHeight))
		row = unreportedRows(t, f)[0]
	}
	require.NoError(t, f.keeper.processUnreported(at(keep), row.NextAttemptHeight))
	require.Empty(t, unreportedRows(t, f))

	core, err := f.keeper.TaskCore.Get(f.ctx, f.taskKey)
	require.NoError(t, err)
	budget, err := f.keeper.TaskBudget.Get(f.ctx, f.taskKey)
	require.NoError(t, err)
	require.NoError(t, f.keeper.Econ.DispatchBasis.Remove(f.ctx, f.taskKey))
	_, _, day := f.keeper.reportOrderFinal(f.ctx, core, budget, f.worker, 10, v1Gross, nil)
	require.Zero(t, day)
	require.Empty(t, unreportedRows(t, f))
}

// The group of an anchor stays while an order that kept its Worker waits, so that the
// waiting orders share one limit. It goes once they are written, also when their dispatch
// was overturned meanwhile.
func TestAnAnchorStaysWhileARenewalWaits(t *testing.T) {
	const limit = types.RecommendedRenewalMaxAmount
	f := newRenewalFixture(t)
	anchor := types.NewTaskKey(f.anchor)
	f.setAnchor(1)
	waits := func(k Keeper, ctx context.Context) bool {
		waiting, err := k.hasUnreported(ctx, anchor)
		require.NoError(t, err)
		return waiting
	}
	require.False(t, waits(f.keeper, f.ctx))
	var bases []types.TaskDispatchBasisState
	for range 2 {
		basis, over := f.renew(limit)
		require.False(t, over)
		require.NoError(t, f.keeper.Econ.DispatchBasis.Set(f.ctx, types.NewTaskKey(basis.TaskId), basis))
		f.keeper.queueUnreported(f.ctx, basis.TaskId, 10, limit, nil)
		bases = append(bases, basis)
	}
	var rows []types.UnreportedOrderState
	for _, basis := range bases {
		row, err := f.keeper.Econ.UnreportedOrders.Get(f.ctx, types.NewTaskKey(basis.TaskId))
		require.NoError(t, err)
		require.Equal(t, f.anchor, row.AnchorTaskId)
		rows = append(rows, row)
	}
	require.True(t, waits(f.keeper, f.ctx))
	blocked, err := f.keeper.taskCleanupBlocked(f.ctx, anchor)
	require.NoError(t, err)
	require.True(t, blocked)

	fresh := newV1FixtureUndispatched(t, false)
	require.NoError(t, fresh.keeper.importUnreported(fresh.ctx, rows))
	require.True(t, waits(fresh.keeper, fresh.ctx), "after an import")

	require.Equal(t, uint64(limit), f.settle(bases[0], limit))
	require.NoError(t, f.keeper.removeUnreported(f.ctx, rows[0]))
	require.True(t, waits(f.keeper, f.ctx), "the second one waits")
	require.Zero(t, f.settle(bases[1], limit), "one limit for both")
	require.NoError(t, f.keeper.setBasisOverturned(f.ctx, types.NewTaskKey(bases[1].TaskId)))
	require.NoError(t, f.keeper.removeUnreported(f.ctx, rows[1]))
	require.False(t, waits(f.keeper, f.ctx))
}
