package keeper

import (
	"math"
	"testing"

	"cosmossdk.io/collections"
	"github.com/stretchr/testify/require"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

func (f *v1Fixture) prefix(t *testing.T, seq uint64) (count, revenue uint64) {
	t.Helper()
	count, revenue, err := f.keeper.v1FenwickPrefix(f.ctx, f.workerKey(t), 0, seq)
	require.NoError(t, err)
	return count, revenue
}

func (f *v1Fixture) rateOf(t *testing.T, seq uint64) uint32 {
	t.Helper()
	decision, err := f.keeper.v1DecideDraw(f.ctx, types.TaskAuditMetaState{
		TaskId: bytes32(1), Worker: f.worker, DispatchSeq: seq, BillingStatus: types.BillingCheckStatusV1_BILLING_CHECK_STATUS_V1_VERIFIED,
	}, types.DrawHeightSeedState{}, bytes32(1), f.v1Params)
	require.NoError(t, err)
	return decision.rateBps
}

// The revenue of an order that nobody could verify does not lower the audit rate of
// the Worker's later orders. The receipt still counts.
func TestUnverifiedRevenueDoesNotLowerTheAuditRate(t *testing.T) {
	for conclusion, counts := range map[types.AuditConclusionV1]bool{
		types.AuditConclusionV1_AUDIT_CONCLUSION_V1_PASS:               true,
		types.AuditConclusionV1_AUDIT_CONCLUSION_V1_UNVERIFIED_TIMEOUT: false,
	} {
		t.Run(conclusion.String(), func(t *testing.T) {
			f := newV1FixtureUndispatched(t, false)
			// One order short of the floor.
			f.seedPriorReceipt(t, 0, types.RecommendedDefaultFloorTierAmount-v1Gross)
			f.dispatch(t, 5)
			f.fastReceipt(t, 10, types.BillingCheckStatusV1_BILLING_CHECK_STATUS_V1_VERIFIED, true, anchorOnlyGenerated)
			f.drawWith(t, 10, types.RecommendedTier3AuditRateBps, false)
			require.True(t, f.meta(t).Sampled)
			require.Equal(t, shared.NewAmount(v1Gross), f.meta(t).FenwickRevenue)
			require.Equal(t, f.v1Params.Verification.Tier3AuditRateBps, f.rateOf(t, 3))

			require.NoError(t, f.conclude(t, 70, V1AuditOutcome{Conclusion: conclusion}))
			receipts, revenue := f.prefix(t, 2)
			require.Equal(t, uint64(2), receipts)
			if counts {
				require.Equal(t, types.RecommendedDefaultFloorTierAmount, revenue)
				require.Equal(t, shared.NewAmount(v1Gross), f.meta(t).FenwickRevenue)
				require.Equal(t, f.v1Params.Verification.Tier3AuditRateBps, f.rateOf(t, 3))
				return
			}
			require.Equal(t, types.RecommendedDefaultFloorTierAmount-v1Gross, revenue)
			require.Equal(t, shared.NewAmount(0), f.meta(t).FenwickRevenue)
			require.Equal(t, f.v1Params.Verification.Tier2AuditRateBps, f.rateOf(t, 3))

			// A second call finds nothing to take.
			meta := f.meta(t)
			require.NoError(t, f.keeper.v1TakeBackRevenue(f.ctx, &meta))
			_, again := f.prefix(t, 2)
			require.Equal(t, revenue, again)
		})
	}
}

// A billing-pending order enters its revenue when it is paid. Unverified, it never does.
func TestUnverifiedPendingRevenueIsNeverEntered(t *testing.T) {
	f := newV1FixtureUndispatched(t, false)
	drawn := f.sampleFor(t, v1TriggerBillingAttested)
	_, before := f.prefix(t, 2)
	require.NoError(t, f.conclude(t, drawn+50, V1AuditOutcome{Conclusion: types.AuditConclusionV1_AUDIT_CONCLUSION_V1_UNVERIFIED_TIMEOUT}))
	require.NotZero(t, f.meta(t).SettledUnits)
	_, after := f.prefix(t, 2)
	require.Equal(t, before, after)
	require.Equal(t, shared.NewAmount(0), f.meta(t).FenwickRevenue)
}

// The counters of a period are removed a few nodes per block. Taking revenue back
// while half of them are gone fails nothing, makes no node again and leaves the other
// orders' revenue alone.
func TestTakingRevenueBackWhileThePeriodIsPruned(t *testing.T) {
	f := newV1Fixture(t, false)
	worker := f.workerKey(t)
	for seq := uint64(1); seq <= 40; seq++ {
		require.NoError(t, f.keeper.v1FenwickAdd(f.ctx, worker, 0, seq, 1, 10*seq))
	}
	nodes := func() map[uint32]types.WorkerPeriodFenwickNodeState {
		out := map[uint32]types.WorkerPeriodFenwickNodeState{}
		require.NoError(t, f.keeper.V1.Fenwick.Walk(f.ctx, nil, func(key collections.Triple[types.AddrKey, uint64, uint32], node types.WorkerPeriodFenwickNodeState) (bool, error) {
			out[key.K3()] = node
			return false, nil
		}))
		return out
	}
	emptied, _, err := f.keeper.v1DeleteFenwickNodes(f.ctx, worker, 0, 20)
	require.NoError(t, err)
	require.False(t, emptied)
	live, err := f.keeper.v1PeriodCountersLive(f.ctx, worker, 0)
	require.NoError(t, err)
	require.True(t, live, "the counters go with the last node")
	before := nodes()

	// Sequence 19 is in the nodes 19 and 20, both removed, and in 24, 32, 64, ...
	meta := types.TaskAuditMetaState{Worker: f.worker, DispatchSeq: 19, FenwickRevenue: shared.NewAmount(190), FenwickCounted: true}
	require.NoError(t, f.keeper.v1TakeBackRevenue(f.ctx, &meta))
	require.Equal(t, shared.NewAmount(0), meta.FenwickRevenue)
	require.NoError(t, f.keeper.v1TakeBackRevenue(f.ctx, &meta), "once per order")
	covers := map[uint32]bool{}
	for index := uint32(19); index < types.V1FenwickCapacity; index += index & (^index + 1) {
		covers[index] = true
	}
	after := nodes()
	require.Len(t, after, len(before))
	changed := 0
	for index, node := range before {
		if covers[index] {
			node.GrossRevenue -= 190
			changed++
		}
		require.Equal(t, node, after[index], "node %d", index)
	}
	require.NotZero(t, changed)

	// Once the period is gone the order only forgets its revenue.
	_, _, err = f.keeper.v1DeleteFenwickNodes(f.ctx, worker, 0, 1_000)
	require.NoError(t, err)
	require.NoError(t, f.keeper.V1.WorkerSeq.Remove(f.ctx, v1ActorPeriodKey(worker, 0)))
	meta.FenwickRevenue = shared.NewAmount(190)
	require.NoError(t, f.keeper.v1TakeBackRevenue(f.ctx, &meta))
	require.Equal(t, shared.NewAmount(0), meta.FenwickRevenue)
	require.Empty(t, nodes())
}

// A node that reached the end of its range no longer tells what it holds and keeps
// its value; one that holds less than the order goes to zero.
func TestTakingRevenueBackAtTheEndsOfTheRange(t *testing.T) {
	f := newV1FixtureUndispatched(t, false)
	worker := f.workerKey(t)
	require.NoError(t, f.keeper.v1FenwickAdd(f.ctx, worker, 0, 1, 1, math.MaxUint64))
	require.NoError(t, f.keeper.v1FenwickTakeBack(f.ctx, worker, 0, 1, 5))
	_, revenue := f.prefix(t, 1)
	require.Equal(t, uint64(math.MaxUint64), revenue)
	require.NoError(t, f.keeper.v1FenwickAdd(f.ctx, worker, 0, 3, 1, 4))
	require.NoError(t, f.keeper.v1FenwickTakeBack(f.ctx, worker, 0, 3, 5))
	node, err := f.keeper.V1.Fenwick.Get(f.ctx, collections.Join3(worker, uint64(0), uint32(3)))
	require.NoError(t, err)
	require.Zero(t, node.GrossRevenue)
	require.Error(t, f.keeper.v1FenwickTakeBack(f.ctx, worker, 0, 0, 5))
}

// The revenue of an order that its recheck leaves unverified is taken back too.
func TestRecheckedOrderThatStaysUnverifiedLosesItsRevenue(t *testing.T) {
	for conclusion, kept := range map[types.AuditConclusionV1]bool{vfPassed: true, vfUnverified: false} {
		f := newVFFixture(t)
		_, before := f.prefix(t, 2)
		f.end(t, conclusion)
		receipts, after := f.prefix(t, 2)
		require.Equal(t, uint64(2), receipts)
		if kept {
			require.Equal(t, before, after)
			continue
		}
		require.Equal(t, before-v1Gross, after)
		require.Equal(t, shared.NewAmount(0), f.meta(t).FenwickRevenue)
	}
}
