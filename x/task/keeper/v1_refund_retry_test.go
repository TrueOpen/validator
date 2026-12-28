package keeper

import (
	"testing"

	"github.com/stretchr/testify/require"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// A task whose records cannot be read is listed and held until they can be, and
// only a task that was closed is refunded then.
func TestQueueUnrefundedTasksHoldsUnreadableRecords(t *testing.T) {
	const height, retry = 10, 10 + deadlineSweepFailureRetryBlocksV1
	f := initInternalFixture(t)
	k := f.keeper
	open, final, noCore, closed := isolationID(1), isolationID(2), isolationID(3), isolationID(4)
	put := func(id []byte, finality shared.TaskFinalityStatusV1) {
		require.NoError(t, k.TaskCore.Set(f.ctx, id, types.TaskCoreState{TaskId: id, FinalityStatus: finality}))
	}
	put(open, shared.TaskFinalityStatusV1_TASK_FINALITY_STATUS_V1_UNSPECIFIED)
	put(final, shared.TaskFinalityStatusV1_TASK_FINALITY_STATUS_V1_FINAL)
	putUnreadable(t, f, k.V1.AuditMeta, open)
	putUnreadable(t, f, k.V1.AuditMeta, final)
	require.NoError(t, k.V1.AuditMeta.Set(f.ctx, noCore, types.TaskAuditMetaState{TaskId: noCore, ForceClosedHeight: 7}))
	putUnreadable(t, f, k.TaskCore, noCore)
	require.NoError(t, k.V1.AuditMeta.Set(f.ctx, closed, types.TaskAuditMetaState{TaskId: closed}))

	ctx := f.endBlockAt(t, height)
	require.NoError(t, k.QueueUnrefundedTasks(ctx))
	require.Len(t, eventsOf(ctx, EventTypeSweepRowHeld), 3)
	listed := func() (rows []types.DeadlineIndexKey) {
		require.NoError(t, k.Sweep.UnrefundedTasks.Walk(f.ctx, nil, func(key types.DeadlineIndexKey) (bool, error) {
			rows = append(rows, key)
			return false, nil
		}))
		return rows
	}
	require.Equal(t, []types.DeadlineIndexKey{
		types.NewDeadlineIndexKey(7, noCore), types.NewDeadlineIndexKey(height, open), types.NewDeadlineIndexKey(height, final),
	}, listed())

	run := func(at uint64) { require.NoError(t, k.v1RetryRefunds(f.endBlockAt(t, int64(at)), at, 10)) }
	run(retry)
	require.Len(t, listed(), 3, "nothing is decided while the records cannot be read")

	// Repaired: the open task was never closed, so it is not settled.
	require.NoError(t, k.V1.AuditMeta.Set(f.ctx, open, types.TaskAuditMetaState{TaskId: open}))
	require.NoError(t, k.V1.AuditMeta.Set(f.ctx, final, types.TaskAuditMetaState{TaskId: final, ForceClosedHeight: 5}))
	put(noCore, shared.TaskFinalityStatusV1_TASK_FINALITY_STATUS_V1_FINAL)
	run(retry + 2*deadlineSweepFailureRetryBlocksV1)
	require.Empty(t, listed())
	core, err := k.TaskCore.Get(f.ctx, open)
	require.NoError(t, err)
	require.Equal(t, shared.TaskFinalityStatusV1_TASK_FINALITY_STATUS_V1_UNSPECIFIED, core.FinalityStatus)
	held, err := k.Sweep.RowHolds.Iterate(f.ctx, nil)
	require.NoError(t, err)
	defer held.Close()
	require.False(t, held.Valid())
}
