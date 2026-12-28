package app

import (
	"bytes"
	"testing"

	"cosmossdk.io/collections"
	upgradetypes "cosmossdk.io/x/upgrade/types"
	abci "github.com/cometbft/cometbft/abci/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	dbm "github.com/cosmos/cosmos-db"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	sharedtypes "github.com/TrueOpen/node/x/shared/types"
	tasktypes "github.com/TrueOpen/node/x/task/types"
)

func setUnreadable[K, V any](t *testing.T, ctx sdk.Context, app *App, store string, records collections.Map[K, V], key K) {
	t.Helper()
	raw, err := collections.EncodeKeyWithPrefix(records.GetPrefix(), records.KeyCodec(), key)
	require.NoError(t, err)
	ctx.KVStore(app.GetKey(store)).Set(raw, []byte{0xff, 0xff, 0xff})
}

// A record that the steps of an upgrade cannot use is held, and the block of the
// upgrade and the blocks behind it are produced.
func TestUpgradeHoldsRecordsItCannotUse(t *testing.T) {
	stage := tasktypes.TaskCandidateStage_TASK_CANDIDATE_STAGE_OPEN_VERIFY
	id := func(tag byte) []byte { return bytes.Repeat([]byte{tag}, tasktypes.Hash32Len) }
	for _, testCase := range []struct {
		name string
		// put writes the record; index names what holds it afterwards.
		put   func(t *testing.T, ctx sdk.Context, app *App, operator string)
		index string
		// restarts tells whether a node starts on the state without the
		// operator's consent. It does unless other records need the held one.
		restarts bool
	}{
		{"hand-raise", func(t *testing.T, ctx sdk.Context, app *App, _ string) {
			require.NoError(t, app.TaskKeeper.TaskStageHandraiseUnion.Set(ctx, tasktypes.NewTaskStageKey(id(3), stage), tasktypes.TaskStageHandraiseUnionState{
				TaskId: id(3), Stage: stage, Status: tasktypes.TaskCandidateStageStatusV1_TASK_CANDIDATE_STAGE_STATUS_V1_OPEN,
			}))
			setUnreadable(t, ctx, app, tasktypes.StoreKey, app.TaskKeeper.TaskCandidateFact, collections.Join3(id(3), int32(stage), uint32(0)))
		}, "task_candidate_fact", true},
		{"stage of a hand-raise", func(t *testing.T, ctx sdk.Context, app *App, _ string) {
			setUnreadable(t, ctx, app, tasktypes.StoreKey, app.TaskKeeper.TaskStageHandraiseUnion, tasktypes.NewTaskStageKey(id(4), stage))
			setUnreadable(t, ctx, app, tasktypes.StoreKey, app.TaskKeeper.TaskCandidateFact, collections.Join3(id(4), int32(stage), uint32(0)))
		}, "task_stage_handraise_union", true},
		{"identity", func(t *testing.T, ctx sdk.Context, app *App, operator string) {
			setUnreadable(t, ctx, app, hubtypes.StoreKey, app.HubKeeper.CortexNode, operator)
		}, hubtypes.CortexNodeRecords, true},
		{"bond of an identity whose count changes", func(t *testing.T, ctx sdk.Context, app *App, operator string) {
			setPendingStageDutyCount(t, ctx, app, operator, 2)
			setUnreadable(t, ctx, app, hubtypes.StoreKey, app.HubKeeper.ServiceBond, hubtypes.NewServiceBondKey(operator))
		}, hubtypes.CortexNodeRecords, true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			db := dbm.NewMemDB()
			t.Cleanup(func() { _ = db.Close() })
			home := t.TempDir()
			source := newStageDutyApp(t, db, home)
			raw, valHash, operator := stageDutyGenesis(t, source, stageDutyOperator{})
			initChainAndCommit(t, source, raw, valHash)

			prior := source.LastBlockHeight() + 1
			height := prior + 1
			_, err := source.FinalizeBlock(&abci.RequestFinalizeBlock{
				Height: prior, Hash: testFinalizeBlockHash(prior), NextValidatorsHash: valHash,
			})
			require.NoError(t, err)
			ctx := source.NewUncachedContext(false, cmtproto.Header{Height: prior, ChainID: SimAppChainID})
			testCase.put(t, ctx, source, operator)
			require.NoError(t, source.UpgradeKeeper.ScheduleUpgrade(ctx, upgradetypes.Plan{Name: ValidatorExitEvidenceUpgradeName, Height: height}))
			_, err = source.Commit()
			require.NoError(t, err)

			t.Setenv(AcceptInconsistentStateEnv, "1")
			app := newStageDutyApp(t, db, home)
			require.Equal(t, height, advanceBlock(t, app, valHash), "the block of the upgrade is produced")
			require.Equal(t, height+1, advanceBlock(t, app, valHash))

			var held []string
			require.NoError(t, app.TaskKeeper.Sweep.RowHolds.Walk(upgradeCtx(app), nil, func(key collections.Pair[string, []byte], _ collections.Pair[uint64, uint64]) (bool, error) {
				held = append(held, key.K1())
				return false, nil
			}))
			require.Contains(t, held, testCase.index)

			t.Setenv(AcceptInconsistentStateEnv, "")
			start := func() { newStageDutyApp(t, db, home) }
			if testCase.restarts {
				require.NotPanics(t, start)
			} else {
				require.Panics(t, start)
			}
		})
	}
}

// A record that the upgrade held is met again when its task is cleaned up. That
// task is put off, the tasks behind it are served, and the chain goes on.
func TestCleanupOfATaskWithAHeldRecord(t *testing.T) {
	stage := tasktypes.TaskCandidateStage_TASK_CANDIDATE_STAGE_OPEN_VERIFY
	bad, good := bytes.Repeat([]byte{3}, tasktypes.Hash32Len), bytes.Repeat([]byte{4}, tasktypes.Hash32Len)
	stageKey := tasktypes.NewTaskStageKey(bad, stage)
	factKey := collections.Join3(bad, int32(stage), uint32(0))
	for _, testCase := range []struct {
		name string
		put  func(t *testing.T, ctx sdk.Context, app *App, operator string)
	}{
		{"hand-raise", func(t *testing.T, ctx sdk.Context, app *App, _ string) {
			setUnreadable(t, ctx, app, tasktypes.StoreKey, app.TaskKeeper.TaskCandidateFact, factKey)
		}},
		{"stage of a hand-raise", func(t *testing.T, ctx sdk.Context, app *App, _ string) {
			setUnreadable(t, ctx, app, tasktypes.StoreKey, app.TaskKeeper.TaskStageHandraiseUnion, stageKey)
		}},
		{"identity", func(t *testing.T, ctx sdk.Context, app *App, operator string) {
			setUnreadable(t, ctx, app, hubtypes.StoreKey, app.HubKeeper.CortexNode, operator)
		}},
		{"bond", func(t *testing.T, ctx sdk.Context, app *App, operator string) {
			setPendingStageDutyCount(t, ctx, app, operator, 2)
			setUnreadable(t, ctx, app, hubtypes.StoreKey, app.HubKeeper.ServiceBond, hubtypes.NewServiceBondKey(operator))
		}},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			db := dbm.NewMemDB()
			t.Cleanup(func() { _ = db.Close() })
			home := t.TempDir()
			source := newStageDutyApp(t, db, home)
			raw, valHash, operator := stageDutyGenesis(t, source, stageDutyOperator{})
			initChainAndCommit(t, source, raw, valHash)

			prior := source.LastBlockHeight() + 1
			height := prior + 1
			due := uint64(height + 1)
			_, err := source.FinalizeBlock(&abci.RequestFinalizeBlock{
				Height: prior, Hash: testFinalizeBlockHash(prior), NextValidatorsHash: valHash,
			})
			require.NoError(t, err)
			ctx := source.NewUncachedContext(false, cmtproto.Header{Height: prior, ChainID: SimAppChainID})
			tasks := source.TaskKeeper
			for _, task := range [][]byte{bad, good} {
				require.NoError(t, tasks.TaskCore.Set(ctx, task, tasktypes.TaskCoreState{TaskId: task}))
				require.NoError(t, tasks.EvidenceCleanupIndex.Set(ctx, tasktypes.NewDeadlineIndexKey(due, task)))
			}
			require.NoError(t, tasks.TaskCore.Set(ctx, bad, tasktypes.TaskCoreState{
				TaskId: bad, FinalityStatus: sharedtypes.TaskFinalityStatusV1_TASK_FINALITY_STATUS_V1_FINAL,
				XTaskFinalityHeight: &tasktypes.TaskCoreState_TaskFinalityHeight{TaskFinalityHeight: 1},
			}))
			zero := sharedtypes.Amount{AtomicUnits: "0"}
			require.NoError(t, tasks.WriteTaskSettlement(ctx, bad, tasktypes.TaskSettlementState{
				TaskId: bad, TaskFinalityHeight: 1,
				WorkerGross: zero, WorkerMaintenance: zero, WorkerNet: zero, VerifierSlotGross: zero, MaintenanceFee: zero,
				RefundAmount: zero, OriginalReservedAmount: zero, GasReimbursedTotal: zero, WorkerVerifyShareGross: zero,
				WorkerVerifyShareMaintenance: zero, UnpaidSeatTotal: zero, RoutingFee: zero, ModelRevenue: zero,
			}))
			require.NoError(t, tasks.TaskRoundSummary.Set(ctx, bad, tasktypes.TaskRoundSummaryState{
				TaskId:                       bad,
				XRoundsClosedHeight:          &tasktypes.TaskRoundSummaryState_RoundsClosedHeight{RoundsClosedHeight: 1},
				XSettlementFactsCutoffHeight: &tasktypes.TaskRoundSummaryState_SettlementFactsCutoffHeight{SettlementFactsCutoffHeight: 1},
			}))
			require.NoError(t, tasks.TaskCleanupCursor.Set(ctx, bad, tasktypes.TaskCleanupCursorState{
				TaskId: bad, Phase: tasktypes.TaskCleanupPhase_TASK_CLEANUP_PHASE_CANDIDATE_FACTS,
			}))
			require.NoError(t, tasks.TaskStageHandraiseUnion.Set(ctx, stageKey, tasktypes.TaskStageHandraiseUnionState{
				TaskId: bad, Stage: stage, Status: tasktypes.TaskCandidateStageStatusV1_TASK_CANDIDATE_STAGE_STATUS_V1_OPEN,
			}))
			require.NoError(t, tasks.WriteTaskCandidateFact(ctx, factKey, tasktypes.TaskCandidateFactState{
				TaskId: bad, Stage: stage, OperatorAddress: operator,
			}))
			testCase.put(t, ctx, source, operator)
			require.NoError(t, source.UpgradeKeeper.ScheduleUpgrade(ctx, upgradetypes.Plan{Name: ValidatorExitEvidenceUpgradeName, Height: height}))
			_, err = source.Commit()
			require.NoError(t, err)

			t.Setenv(AcceptInconsistentStateEnv, "1")
			app := newStageDutyApp(t, db, home)
			require.Equal(t, height, advanceBlock(t, app, valHash))
			require.Equal(t, int64(due), advanceBlock(t, app, valHash), "the block in which the cleanup is due is produced")

			at := map[byte]uint64{}
			require.NoError(t, app.TaskKeeper.EvidenceCleanupIndex.Walk(upgradeCtx(app), nil, func(key tasktypes.DeadlineIndexKey) (bool, error) {
				at[key.K2()[0]] = key.K1()
				return false, nil
			}))
			require.Equal(t, due+7200, at[3], "the task with the held record is put off")
			require.Greater(t, at[4], due, "the task behind it is served")
			require.NotEqual(t, at[3], at[4])
			for range 3 {
				advanceBlock(t, app, valHash)
			}
		})
	}
}
