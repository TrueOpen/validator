package app

import (
	"bytes"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	shared "github.com/TrueOpen/node/x/shared/types"
	tasktypes "github.com/TrueOpen/node/x/task/types"
)

// The plan lists the tasks closed in quarantine without a refund, and only them.
func TestUpgrade_RecordIsolationListsUnrefundedTasks(t *testing.T) {
	app, valHash := bootUpgradeApp(t)
	planned := app.plannedUpgrades()
	index := slices.IndexFunc(planned, func(u upgrade) bool { return u.name == RecordIsolationUpgradeName })
	require.GreaterOrEqual(t, index, 0)
	plan := planned[index]
	require.Nil(t, plan.storeUpgrades)
	require.True(t, app.UpgradeKeeper.HasHandler(RecordIsolationUpgradeName))

	task := func(id byte) tasktypes.TaskKey {
		return tasktypes.NewTaskKey(bytes.Repeat([]byte{id}, tasktypes.Hash32Len))
	}
	ctx := upgradeCtx(app)
	unrefunded, settled, open := task(1), task(2), task(3)
	for _, row := range []struct {
		key      tasktypes.TaskKey
		closed   uint64
		finality shared.TaskFinalityStatusV1
	}{
		{unrefunded, 7, shared.TaskFinalityStatusV1_TASK_FINALITY_STATUS_V1_UNSPECIFIED},
		{settled, 7, shared.TaskFinalityStatusV1_TASK_FINALITY_STATUS_V1_FINAL},
		{open, 0, shared.TaskFinalityStatusV1_TASK_FINALITY_STATUS_V1_UNSPECIFIED},
	} {
		require.NoError(t, app.TaskKeeper.TaskCore.Set(ctx, row.key, tasktypes.TaskCoreState{TaskId: row.key, FinalityStatus: row.finality}))
		require.NoError(t, app.TaskKeeper.V1.AuditMeta.Set(ctx, row.key, tasktypes.TaskAuditMetaState{TaskId: row.key, ForceClosedHeight: row.closed}))
	}
	require.NoError(t, plan.afterMigrations(ctx))
	var listed []tasktypes.DeadlineIndexKey
	require.NoError(t, app.TaskKeeper.Sweep.UnrefundedTasks.Walk(ctx, nil, func(key tasktypes.DeadlineIndexKey) (bool, error) {
		listed = append(listed, key)
		return false, nil
	}))
	require.Equal(t, []tasktypes.DeadlineIndexKey{tasktypes.NewDeadlineIndexKey(7, unrefunded)}, listed)

	versionsBefore, err := app.UpgradeKeeper.GetModuleVersions(upgradeCtx(app))
	require.NoError(t, err)
	upgradeHeight := app.LastBlockHeight() + 1
	scheduleUpgrade(t, app, RecordIsolationUpgradeName, upgradeHeight)
	require.Equal(t, upgradeHeight, advanceBlock(t, app, valHash))
	done, err := app.UpgradeKeeper.GetDoneHeight(upgradeCtx(app), RecordIsolationUpgradeName)
	require.NoError(t, err)
	require.Equal(t, upgradeHeight, done)
	versionsAfter, err := app.UpgradeKeeper.GetModuleVersions(upgradeCtx(app))
	require.NoError(t, err)
	require.Equal(t, versionsBefore, versionsAfter)
	advanceBlock(t, app, valHash)
}
