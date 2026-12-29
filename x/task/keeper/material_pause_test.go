package keeper

import (
	"context"
	"testing"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	internaltypes "github.com/TrueOpen/node/x/task/internal/types"
	"github.com/TrueOpen/node/x/task/types"
)

// Tests of timeout_fault_rule 1.

func newMaterialPauseFixture(t *testing.T) *v1Fixture {
	t.Helper()
	f, _ := workerRuleC2(t)
	params, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	params = params.WithTimeoutFaultsRecorded()
	v := &params.Verification
	v.MaterialPauseBlocks, v.MaterialPauseWindowBlocks, v.MaterialPauseMaxBlocks = 100, 600, 600
	require.NoError(t, params.Validate())
	require.NoError(t, f.keeper.Params.Set(f.ctx, params))
	f.v1Params = params
	return f
}

func (f *v1Fixture) requireNoPenalty(t *testing.T) {
	t.Helper()
	require.Empty(t, f.pendingEffects(t))
	require.Empty(t, f.st.c2.penalties)
	require.Equal(t, c2Bond, f.st.c2.bonds[f.worker])
	require.False(t, f.st.c2.tombstoned[f.worker])
	jailed, err := f.keeper.V1C2.Jail.Has(f.ctx, f.workerKey(t))
	require.NoError(t, err)
	require.False(t, jailed)
}

func TestLateMaterialOnlyStopsForAWhile(t *testing.T) {
	f := newMaterialPauseFixture(t)
	due := f.lock(t).DueHeight
	f.blocks(t, 14, due)
	require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, f.submitAs(t, f.builders[0], due+1, f.committed(t, due+1, 0xb1)))
	require.False(t, f.pausedFor(hubtypes.WorkerPauseReasonLateSubmission))
	require.True(t, f.pausedFor(hubtypes.WorkerPauseReasonTimeout))
	row, err := f.keeper.Penalty.MaterialPauses.Get(f.ctx, f.workerKey(t))
	require.NoError(t, err)
	require.Equal(t, types.MaterialPauseState{WorkerAddress: f.worker, PausedUntilHeight: due + 101, LastPauseBlocks: 100, RepeatUntilHeight: due + 701}, row)
	f.requireNoPenalty(t)
}

func TestMaterialPauseDoublesInsideItsWindow(t *testing.T) {
	f := newMaterialPauseFixture(t)
	meta := f.meta(t)
	late := func(height uint64) uint64 {
		require.NoError(t, f.keeper.noteLateMaterial(f.at(int64(height)), f.v1Params, meta, true, height))
		row, err := f.keeper.Penalty.MaterialPauses.Get(f.ctx, f.workerKey(t))
		require.NoError(t, err)
		return row.PausedUntilHeight
	}
	turn := func(height uint64) {
		require.NoError(t, f.keeper.endMaterialPauses(f.at(int64(height)), height, 10))
	}
	require.Equal(t, uint64(1_100), late(1_000))
	require.Equal(t, uint64(1_100), late(1_000), "the same block")
	require.Equal(t, uint64(1_100), late(1_099), "while it is stopped")
	turn(1_100)
	require.False(t, f.pausedFor(hubtypes.WorkerPauseReasonTimeout))
	require.Equal(t, uint64(1_900), late(1_700), "the last height of the window: 200")
	turn(1_900)
	require.Equal(t, uint64(2_300), late(1_900), "400")
	turn(2_300)
	require.Equal(t, uint64(2_901), late(2_301), "at most 600")
	turn(2_901)
	require.Equal(t, uint64(3_502), late(2_902), "600 again")
	turn(3_502)
	turn(4_102)
	has, err := f.keeper.Penalty.MaterialPauses.Has(f.ctx, f.workerKey(t))
	require.NoError(t, err)
	require.True(t, has, "the window holds the row")
	turn(4_103)
	has, err = f.keeper.Penalty.MaterialPauses.Has(f.ctx, f.workerKey(t))
	require.NoError(t, err)
	require.False(t, has, "nothing is left of it")
	require.Equal(t, uint64(4_203), late(4_103), "a first one again")
	f.requireNoPenalty(t)
}

func TestMaterialPauseSurvivesGenesis(t *testing.T) {
	f := newMaterialPauseFixture(t)
	require.NoError(t, f.keeper.noteLateMaterial(f.at(1_000), f.v1Params, f.meta(t), true, 1_000))
	var exported types.GenesisState
	require.NoError(t, f.keeper.exportPenaltyGenesis(f.ctx, &exported))
	require.NoError(t, exported.PenaltyRules.Validate())
	require.Len(t, exported.PenaltyRules.MaterialPauses, 1)

	g := newMaterialPauseFixture(t)
	require.NoError(t, g.keeper.initPenaltyGenesis(g.ctx, exported.PenaltyRules))
	require.Error(t, g.keeper.initPenaltyGenesis(g.ctx, &types.PenaltyRulesGenesisState{MaterialPauses: exported.PenaltyRules.MaterialPauses}), "a second row of one Worker")
	paused, err := g.keeper.materialPaused(g.ctx, g.workerKey(t), 1_099)
	require.NoError(t, err)
	require.True(t, paused)
	require.NoError(t, g.keeper.endMaterialPauses(g.at(1_100), 1_100, 10))
	row, err := g.keeper.Penalty.MaterialPauses.Get(g.ctx, g.workerKey(t))
	require.NoError(t, err)
	require.Zero(t, row.PausedUntilHeight)
	require.NoError(t, g.keeper.endMaterialPauses(g.at(1_701), 1_701, 10))
	has, err := g.keeper.Penalty.MaterialPauses.Has(g.ctx, g.workerKey(t))
	require.NoError(t, err)
	require.False(t, has)
}

func TestMissedSeatIsOnlyRecorded(t *testing.T) {
	f := newV1C3Fixture(t)
	params := f.v1Params
	params.Verification.TimeoutFaultRule = types.TimeoutFaultRuleRecord
	verifier := c3Addr(0xb1)
	f.addVerifier(t, verifier)
	for period := uint64(0); period < 6; period++ {
		height := 100 + period*v1PeriodBlocks
		ctx := f.at(int64(height))
		charged, err := f.keeper.v1FaultMiss(ctx, verifier, f.taskID, params, height, true)
		require.NoError(t, err)
		require.Zero(t, charged)
		event, ok := lastTypedEvent(t, ctx, &types.EventV1VerifierFault{}).(*types.EventV1VerifierFault)
		require.True(t, ok)
		require.Equal(t, verifier, event.Verifier)
		require.Zero(t, event.SuspendedUntilHeight)
	}
	standing := f.standing(t, verifier)
	require.Empty(t, standing.MissedPeriods_30D)
	require.Zero(t, standing.ConsecutiveMisses)
	require.Empty(t, f.penalties(t))
}

// rejectHub counts the rejects of the performance record.
type rejectHub struct {
	*dispatchTestHub
	rejects int
}

func (h *rejectHub) RecordInferTimeoutReject(context.Context, string, []byte, uint64) error {
	h.rejects++
	return nil
}

func TestInferTimeoutIsOnlyRecorded(t *testing.T) {
	for _, rule := range []uint32{types.TimeoutFaultRulePenalize, types.TimeoutFaultRuleRecord} {
		f := newDispatchFixtureAtHeight(t, 121, func(p *types.TaskParamsV1) {
			withSettlementPeriod(p)
			p.Verification.TimeoutFaultRule = rule
			p.Verification.WorkerInferTimeoutSlashBps = 500
		})
		f.hub.quota = &quotaLedgerStub{limit: 1 << 62, reserved: map[uint64]uint64{}}
		entry, result := f.recordResult(t, 0)
		require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, result.Status)
		hub := &rejectHub{dispatchTestHub: f.hub}
		f.keeper.hubKeeper = hub
		f.timeOutInference(t, entry)
		require.Len(t, f.hub.roleFaults, 1)
		fault := f.hub.roleFaults[0]
		require.Equal(t, hubtypes.FaultTypeWorkerInferTimeout, fault.FaultType)
		if rule == types.TimeoutFaultRuleRecord {
			require.True(t, fault.CountOnly)
			require.Zero(t, fault.SlashBps)
			require.Zero(t, hub.rejects)
		} else {
			require.False(t, fault.CountOnly)
			require.Equal(t, uint32(500), fault.SlashBps)
			require.Equal(t, 1, hub.rejects)
		}
	}
}

func TestMaterialNeverRegisteredOnlyStopsForAWhile(t *testing.T) {
	f := newMaterialPauseFixture(t)
	f.quietBlocks(t, 14, 14+c2UploadWindow+c2LateWindow+1)
	require.Equal(t, whyNotRegistered, f.meta(t).UnavailableReason)
	require.True(t, f.pausedFor(hubtypes.WorkerPauseReasonTimeout))
	f.requireNoPenalty(t)
	row, err := f.keeper.Penalty.MaterialPauses.Get(f.ctx, f.workerKey(t))
	require.NoError(t, err)
	until := row.PausedUntilHeight
	require.NoError(t, f.keeper.endMaterialPauses(f.at(int64(until-1)), until-1, 10))
	require.True(t, f.pausedFor(hubtypes.WorkerPauseReasonTimeout))
	require.NoError(t, f.keeper.endMaterialPauses(f.at(int64(until)), until, 10))
	require.Zero(t, f.st.c2.pauses[f.worker])
	f.requireNoPenalty(t)
	balance, frozen := f.sessionBalance(t)
	require.Equal(t, v1Reserved, balance)
	require.Zero(t, frozen)
}

func TestTimeoutFaultRuleStaysOnUnderGovernance(t *testing.T) {
	f := newDispatchFixture(t)
	params, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	params.Verification.TimeoutFaultRule = types.TimeoutFaultRuleRecord
	require.NoError(t, f.keeper.Params.Set(f.ctx, params))
	params.Verification.TimeoutFaultRule = types.TimeoutFaultRulePenalize
	_, err = NewMsgServerImpl(f.keeper).UpdateTaskParams(f.ctx, &types.MsgUpdateTaskParams{Authority: sdk.AccAddress(f.keeper.authority).String(), Params: params})
	require.ErrorContains(t, err, "timeout_fault_rule cannot be set back")
}

// Only the Worker's own missing registration stops it: what Verifiers or a Task
// Builder report about its material does not.
func TestOnlyMissingRegistrationStopsTheWorker(t *testing.T) {
	for reason := range types.V1MaterialUnavailableReasonV1_name {
		f := newMaterialPauseFixture(t)
		meta := f.meta(t)
		meta.Conclusion, meta.UnavailableReason = matUnavailable, types.V1MaterialUnavailableReasonV1(reason)
		require.NoError(t, f.keeper.v1OnConclusion(f.at(1_000), meta))
		require.Equal(t, meta.UnavailableReason == whyNotRegistered, f.pausedFor(hubtypes.WorkerPauseReasonTimeout), meta.UnavailableReason)
	}
}

// Two stops of being late can overlap; new orders wait for the end of the later one.
func TestTimeoutStopsEndEachOnItsOwn(t *testing.T) {
	f := newMaterialPauseFixture(t)
	timeout := hubtypes.WorkerPauseReasonTimeout
	worker := f.workerKey(t)
	require.NoError(t, f.keeper.noteLateMaterial(f.at(1_000), f.v1Params, f.meta(t), true, 1_000))
	require.NoError(t, f.keeper.Penalty.InferTimeouts.Set(f.ctx, worker, types.InferTimeoutPauseState{WorkerAddress: f.worker, PausedUntilHeight: 1_050}))
	require.NoError(t, f.keeper.Penalty.InferPauseDue.Set(f.ctx, collections.Join(uint64(1_050), worker)))
	require.NoError(t, f.keeper.endInferTimeoutPauses(f.at(1_050), 1_050, 10))
	require.True(t, f.pausedFor(timeout), "the material stop runs until 1100")
	require.NoError(t, f.keeper.endMaterialPauses(f.at(1_100), 1_100, 10))
	require.False(t, f.pausedFor(timeout))
	require.False(t, f.pausedFor(hubtypes.WorkerPauseReasonPendingCheat))
}

// The check of a registration has its own outcome and does not stop the Worker.
func TestLateMaterialOfAnAdmissionCheckDoesNotStop(t *testing.T) {
	f := newMaterialPauseFixture(t)
	require.NoError(t, f.keeper.DispatchRecord.Set(f.ctx, f.taskKey, internaltypes.DispatchRecordStoreState{AdmissionCheck: true}))
	require.NoError(t, f.keeper.noteLateMaterial(f.at(1_000), f.v1Params, f.meta(t), true, 1_000))
	has, err := f.keeper.Penalty.MaterialPauses.Has(f.ctx, f.workerKey(t))
	require.NoError(t, err)
	require.False(t, has)
	require.False(t, f.pausedFor(hubtypes.WorkerPauseReasonTimeout))
}

func TestUnrevealedCommitIsOnlyRecorded(t *testing.T) {
	f := newV1C3Fixture(t)
	params := f.v1Params
	params.Verification.TimeoutFaultRule = types.TimeoutFaultRuleRecord
	verifier := c3Addr(0xb1)
	f.addVerifier(t, verifier)
	for i, escalate := range []bool{false, true, false, true, true, false} {
		height := 100 + uint64(i/2)*v1PeriodBlocks
		ctx := f.at(int64(height))
		require.NoError(t, f.keeper.v1FaultUnrevealed(ctx, verifier, f.taskID, escalate, params, height))
		event, ok := lastTypedEvent(t, ctx, &types.EventV1VerifierFault{}).(*types.EventV1VerifierFault)
		require.True(t, ok)
		kind := types.V1VerifierFaultKindV1_V1_VERIFIER_FAULT_KIND_V1_UNREVEALED_AS_MISS
		if escalate {
			kind = types.V1VerifierFaultKindV1_V1_VERIFIER_FAULT_KIND_V1_UNREVEALED_AS_WRONG
		}
		require.Equal(t, kind, event.Kind)
		require.Zero(t, event.SlashBps)
		require.Zero(t, event.SuspendedUntilHeight)
	}
	standing := f.standing(t, verifier)
	require.Empty(t, standing.UnrevealedCommitPeriods_90D)
	require.Empty(t, standing.MissedPeriods_30D)
	require.Zero(t, standing.ConsecutiveMisses)
	require.Empty(t, f.penalties(t))
}
