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
		{"audit record", func(t *testing.T, ctx sdk.Context, app *App, _ string) {
			setUnreadable(t, ctx, app, tasktypes.StoreKey, app.TaskKeeper.V1.AuditMeta, id(1))
		}, "unrefunded_tasks", true},
		{"task of a closed audit", func(t *testing.T, ctx sdk.Context, app *App, _ string) {
			require.NoError(t, app.TaskKeeper.PinTaskParams(ctx, id(2)))
			require.NoError(t, app.TaskKeeper.V1.AuditMeta.Set(ctx, id(2), tasktypes.TaskAuditMetaState{TaskId: id(2), ForceClosedHeight: 1}))
			setUnreadable(t, ctx, app, tasktypes.StoreKey, app.TaskKeeper.TaskCore, id(2))
		}, "unrefunded_tasks", false},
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
			require.NoError(t, source.UpgradeKeeper.ScheduleUpgrade(ctx, upgradetypes.Plan{Name: RecordIsolationUpgradeName, Height: height}))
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
