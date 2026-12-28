package keeper

import (
	"context"
	"errors"
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	"github.com/TrueOpen/node/x/task/types"
)

// versionedSetHub has a Builder set version, or an error for every read of it.
type versionedSetHub struct {
	epochLengthHub
	version uint64
	err     error
}

func (h versionedSetHub) GetBuilderSetByID(ctx sdk.Context, id string) (hubtypes.BuilderSetState, error) {
	if h.err != nil {
		return hubtypes.BuilderSetState{}, h.err
	}
	set, err := h.HubKeeper.GetBuilderSetByID(ctx, id)
	set.BuilderSetVersion = h.version
	return set, err
}

// settledCleanupFixture settles the fixture's task and returns the height at
// which its cleanup is due.
func settledCleanupFixture(t *testing.T) (*anchorOnlyFixture, types.HubKeeper, uint64) {
	t.Helper()
	f := newAnchorOnlyFixture(t, 1_000_000_000, true)
	base := f.keeper.hubKeeper
	f.keeper.hubKeeper = versionedSetHub{epochLengthHub: epochLengthHub{HubKeeper: base}, version: 3}
	f.zeroAuditRate(t)
	f.submitReceipt(t)
	f.sampleRound(t)
	_, err := f.settleNow(t, f.window.SelectionRandomnessHeight+2)
	require.NoError(t, err)
	core := mustCore(t, f)
	return f, base, core.GetTaskFinalityHeight() + core.EvidenceRetentionBlocksSnapshot
}

func runCleanupUntilIdle(t *testing.T, f *anchorOnlyFixture, height uint64) {
	t.Helper()
	ctx := f.at(int64(height))
	for range 200 {
		processed, err := f.keeper.processEvidenceCleanupEndBlock(ctx, height, 16)
		require.NoError(t, err)
		if processed == 0 {
			return
		}
	}
	t.Fatal("cleanup does not come to rest")
}

// The version is kept with the task at settlement, so the terminal summary
// does not read the hub. The row goes with the task.
func TestTerminalSummaryUsesTheBuilderSetVersionKeptWithTheTask(t *testing.T) {
	f, base, due := settledCleanupFixture(t)
	version, err := f.keeper.TaskBuilderSetVersion.Get(f.ctx, f.taskKey)
	require.NoError(t, err)
	require.Equal(t, uint64(3), version)

	f.keeper.hubKeeper = versionedSetHub{epochLengthHub: epochLengthHub{HubKeeper: base}, err: errors.New("not read")}
	runCleanupUntilIdle(t, f, due)
	summary, err := f.keeper.ReadTaskTerminalSummary(f.ctx, f.taskKey)
	require.NoError(t, err)
	require.Equal(t, uint64(3), summary.BuilderSetVersion)
	has, err := f.keeper.TaskBuilderSetVersion.Has(f.ctx, f.taskKey)
	require.NoError(t, err)
	require.False(t, has)
}

// A task without a kept version takes it from the hub.
func TestTerminalSummaryOfATaskWithoutAKeptVersion(t *testing.T) {
	f, _, due := settledCleanupFixture(t)
	require.NoError(t, f.keeper.TaskBuilderSetVersion.Remove(f.ctx, f.taskKey))
	runCleanupUntilIdle(t, f, due)
	summary, err := f.keeper.ReadTaskTerminalSummary(f.ctx, f.taskKey)
	require.NoError(t, err)
	require.Equal(t, uint64(3), summary.BuilderSetVersion)
}

// Each task is cleaned up on its own, and a deferred one at its next deadline.
func TestTaskCleanupIsDeferredPerTask(t *testing.T) {
	f, _, due := settledCleanupFixture(t)
	other := cleanupDiffTaskID(21, 1)
	require.NoError(t, f.keeper.WriteTaskTerminalSummary(f.ctx, other, types.TaskTerminalSummaryState{
		TaskId: other, SettlementHeight: due, SummaryHash: bytes32(0x5d),
	}))
	require.NoError(t, addDeadlineIndex(f.ctx, f.keeper.EvidenceCleanupIndex, other, due+1))
	roundSummary, err := f.keeper.TaskRoundSummary.Get(f.ctx, f.taskKey)
	require.NoError(t, err)
	require.NoError(t, f.keeper.TaskRoundSummary.Remove(f.ctx, f.taskKey))
	has := func(ctx context.Context, task types.TaskKey, height uint64) bool {
		found, err := f.keeper.EvidenceCleanupIndex.Has(ctx, types.NewDeadlineIndexKey(height, task))
		require.NoError(t, err)
		return found
	}

	at := due + 1
	runCleanupUntilIdle(t, f, at)
	require.False(t, has(f.ctx, f.taskKey, due))
	require.True(t, has(f.ctx, f.taskKey, at+deadlineSweepFailureRetryBlocksV1))
	require.False(t, has(f.ctx, other, due+1))
	started, err := f.keeper.TaskCleanupCursor.Has(f.ctx, f.taskKey)
	require.NoError(t, err)
	require.False(t, started)

	require.NoError(t, f.keeper.TaskRoundSummary.Set(f.ctx, f.taskKey, roundSummary))
	runCleanupUntilIdle(t, f, at+deadlineSweepFailureRetryBlocksV1)
	_, err = f.keeper.ReadTaskTerminalSummary(f.ctx, f.taskKey)
	require.NoError(t, err)
}

// The terminal summary of a task in a batch, with and without a kept version.
func TestTerminalSummaryOfATaskInABatch(t *testing.T) {
	for _, kept := range []bool{true, false} {
		f := newBatchFixture(t, 4_000, 6)
		f.passAndSettle(t)
		if !kept {
			require.NoError(t, f.keeper.TaskBuilderSetVersion.Remove(f.ctx, f.taskKey))
		}
		core := mustCore(t, f.anchorOnlyFixture)
		due := core.GetTaskFinalityHeight() + core.EvidenceRetentionBlocksSnapshot
		blocked, err := f.keeper.taskCleanupBlocked(f.at(int64(due)), f.taskKey)
		require.NoError(t, err)
		require.True(t, blocked)
		require.Equal(t, uint64(1), f.closes(t, latePeriod))
		require.Equal(t, uint64(1), f.pays(t, latePeriod))

		f.keeper.hubKeeper = prunedRefsHub{HubKeeper: epochLengthHub{HubKeeper: f.keeper.hubKeeper}}
		runCleanupUntilIdle(t, f.anchorOnlyFixture, max(due, latePeriod)+1_000_000)
		_, err = f.keeper.ReadTaskTerminalSummary(f.ctx, f.taskKey)
		require.NoError(t, err)
	}
}
