package keeper

import (
	"context"
	"testing"

	"cosmossdk.io/collections"
	"github.com/stretchr/testify/require"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	internaltypes "github.com/TrueOpen/node/x/task/internal/types"
	"github.com/TrueOpen/node/x/task/types"
)

const (
	pauseInfer    = types.FaultPauseKindV1_FAULT_PAUSE_KIND_V1_INFER_TIMEOUT
	pauseMissed   = types.FaultPauseKindV1_FAULT_PAUSE_KIND_V1_MISSED_VERIFICATION
	pauseSilent   = types.FaultPauseKindV1_FAULT_PAUSE_KIND_V1_UNREVEALED
	pauseDisputed = types.FaultPauseKindV1_FAULT_PAUSE_KIND_V1_UNREVEALED_DISPUTED
	pauseRefusal  = types.FaultPauseKindV1_FAULT_PAUSE_KIND_V1_PROBE_REFUSAL
)

// newFaultPauseFixture has a rule for every kind: two faults are free, the window is 600
// blocks and a pause 100, at most 300.
func newFaultPauseFixture(t *testing.T) *v1Fixture {
	t.Helper()
	f := newMaterialPauseFixture(t)
	f.setPauseRules(t, 2, pauseInfer, pauseMissed, pauseSilent, pauseDisputed, pauseRefusal)
	return f
}

func (f *v1Fixture) setPauseRules(t *testing.T, free uint32, kinds ...types.FaultPauseKindV1) {
	t.Helper()
	f.v1Params.Verification.FaultPauseRules = nil
	for _, kind := range kinds {
		f.v1Params.Verification.FaultPauseRules = append(f.v1Params.Verification.FaultPauseRules,
			&types.FaultPauseRuleV1{Kind: kind, FreeCount: free, WindowBlocks: 600, BaseBlocks: 100, MaxBlocks: 300})
	}
	require.NoError(t, f.v1Params.Validate())
	require.NoError(t, f.keeper.Params.Set(f.ctx, f.v1Params))
}

func (f *v1Fixture) faultPause(t *testing.T, kind types.FaultPauseKindV1) (types.FaultPauseState, bool) {
	t.Helper()
	row, err := f.keeper.Penalty.FaultPauses.Get(f.ctx, collections.Join(f.workerKey(t), uint32(kind)))
	if errIsNotFound(err) {
		return row, false
	}
	require.NoError(t, err)
	return row, true
}

func (f *v1Fixture) note(t *testing.T, kind types.FaultPauseKindV1, height uint64) context.Context {
	t.Helper()
	ctx := f.at(int64(height))
	require.NoError(t, f.keeper.noteFault(ctx, kind, f.worker, types.FaultPauseEntryV1{Height: height, TaskId: f.taskID}, nil))
	return ctx
}

func (f *v1Fixture) endPauses(t *testing.T, height uint64) {
	t.Helper()
	require.NoError(t, f.keeper.endFaultPauses(f.at(int64(height)), height, 10))
}

// requireNoFaultPauses checks that a row leaves nothing in an index either.
func (f *v1Fixture) requireNoFaultPauses(t *testing.T) {
	t.Helper()
	for name, set := range map[string]collections.KeySet[faultPauseAt]{"due": f.keeper.Penalty.FaultPauseDue, "faults": f.keeper.Penalty.FaultPauseFaults} {
		require.NoError(t, set.Walk(f.ctx, nil, func(key faultPauseAt) (bool, error) {
			t.Errorf("%s has %v", name, key)
			return false, nil
		}))
	}
}

func TestRepeatedFaultsPauseForLonger(t *testing.T) {
	f := newFaultPauseFixture(t)
	until := func() uint64 {
		row, _ := f.faultPause(t, pauseRefusal)
		return row.PausedUntilHeight
	}
	f.note(t, pauseRefusal, 1_000)
	f.note(t, pauseRefusal, 1_001)
	f.note(t, pauseRefusal, 1_601)
	require.Zero(t, until(), "the first two have left the window")
	require.False(t, f.pausedFor(hubtypes.WorkerPauseReasonTimeout))
	f.note(t, pauseRefusal, 1_602)
	ctx := f.note(t, pauseRefusal, 1_603)
	require.Equal(t, uint64(1_703), until())
	require.True(t, f.pausedFor(hubtypes.WorkerPauseReasonTimeout))
	event := lastTypedEvent(t, ctx, &types.EventFaultPaused{}).(*types.EventFaultPaused)
	require.Len(t, event.Faults, 3)

	// What happens during the pause is not counted.
	for i := uint64(0); i < 5; i++ {
		f.note(t, pauseRefusal, 1_650+i)
	}
	f.endPauses(t, 1_702)
	require.True(t, f.pausedFor(hubtypes.WorkerPauseReasonTimeout))
	// A fault in the block of its end is, before that block has ended the pause.
	f.note(t, pauseRefusal, 1_703)
	require.False(t, f.pausedFor(hubtypes.WorkerPauseReasonTimeout))
	row, _ := f.faultPause(t, pauseRefusal)
	require.Len(t, row.Entries, 1)

	three := func(height uint64) uint64 {
		for i := uint64(0); i < 3; i++ {
			f.note(t, pauseRefusal, height+i)
		}
		return until() - height - 2
	}
	require.Equal(t, uint64(1), func() uint64 { f.note(t, pauseRefusal, 1_800); f.note(t, pauseRefusal, 1_801); return until() / 2_001 }(), "200 blocks")
	f.endPauses(t, 2_001)
	require.Equal(t, uint64(300), three(2_100), "at most")
	f.endPauses(t, 2_402)
	require.Equal(t, uint64(300), three(2_990))
	f.endPauses(t, 3_292)
	require.Equal(t, uint64(100), three(3_893), "a window without a pause")
	f.endPauses(t, 3_995)
	f.endPauses(t, 4_595)
	_, has := f.faultPause(t, pauseRefusal)
	require.True(t, has)
	f.endPauses(t, 4_596)
	_, has = f.faultPause(t, pauseRefusal)
	require.False(t, has)
	f.requireNoFaultPauses(t)
	f.requireNoPenalty(t)
}

func TestPausesOfTwoKindsEndApart(t *testing.T) {
	f := newFaultPauseFixture(t)
	f.setPauseRules(t, 0, pauseRefusal)
	f.note(t, pauseRefusal, 1_000)
	require.NoError(t, f.keeper.noteLateMaterial(f.at(1_050), f.v1Params, f.meta(t), true, 1_050))
	f.endPauses(t, 1_100)
	require.True(t, f.pausedFor(hubtypes.WorkerPauseReasonTimeout), "the material is late")
	f.note(t, pauseRefusal, 1_120)
	require.NoError(t, f.keeper.endMaterialPauses(f.at(1_150), 1_150, 10))
	require.True(t, f.pausedFor(hubtypes.WorkerPauseReasonTimeout), "the second refusal")
	f.endPauses(t, 1_320)
	require.False(t, f.pausedFor(hubtypes.WorkerPauseReasonTimeout))
}

func TestUnfinishedOrdersOfOneGatewayPauseNobody(t *testing.T) {
	f := newFaultPauseFixture(t)
	core, err := f.keeper.TaskCore.Get(f.ctx, f.taskKey)
	require.NoError(t, err)
	miss := func(height uint64, gateway string) {
		address, err := f.keeper.sessionAddressToStore("gateway", gateway)
		require.NoError(t, err)
		require.NoError(t, f.keeper.DispatchRecord.Set(f.ctx, f.taskKey, internaltypes.DispatchRecordStoreState{TaskId: append([]byte(nil), f.taskID...), BuilderAddress: address, EarliestSubmitHeight: 4}))
		require.NoError(t, f.keeper.noteInferTimeout(f.at(int64(height)), f.v1Params, core, f.worker, height))
	}
	a, b := f.builders[0], v1TestAddress(0xb7)
	for i := uint64(0); i < 40; i++ {
		miss(1_000+i, a)
	}
	row, _ := f.faultPause(t, pauseInfer)
	require.Len(t, row.Entries, 3, "no more than can matter")
	require.False(t, f.pausedFor(hubtypes.WorkerPauseReasonTimeout))
	miss(1_050, b)
	require.True(t, f.pausedFor(hubtypes.WorkerPauseReasonTimeout))
	f.requireNoPenalty(t)

	// Without the rule the user is refunded and that is all.
	g := newFaultPauseFixture(t)
	g.setPauseRules(t, 0, pauseMissed)
	core, err = g.keeper.TaskCore.Get(g.ctx, g.taskKey)
	require.NoError(t, err)
	require.NoError(t, g.keeper.noteInferTimeout(g.at(1_000), g.v1Params, core, g.worker, 1_000))
	_, has := g.faultPause(t, pauseInfer)
	require.False(t, has)
}

// An outage that is declared afterwards takes out what it explains.
func TestOutageUndoesAPause(t *testing.T) {
	f := newFaultPauseFixture(t)
	for _, height := range []uint64{1_000, 1_010, 1_020} {
		f.note(t, pauseRefusal, height)
	}
	f.endPauses(t, 1_120)
	for _, height := range []uint64{1_200, 1_210, 1_220} {
		f.note(t, pauseRefusal, height)
	}
	row, _ := f.faultPause(t, pauseRefusal)
	require.Equal(t, uint64(1_420), row.PausedUntilHeight)
	require.NoError(t, f.keeper.v1OnRetroactiveOutage(f.at(1_230), 1_221, 1_230, 9))
	require.True(t, f.pausedFor(hubtypes.WorkerPauseReasonTimeout), "no fault is in it")

	ctx := f.at(1_231)
	require.NoError(t, f.keeper.v1OnRetroactiveOutage(ctx, 1_205, 1_211, 6))
	require.False(t, f.pausedFor(hubtypes.WorkerPauseReasonTimeout))
	event := lastTypedEvent(t, ctx, &types.EventFaultPauseEnded{}).(*types.EventFaultPauseEnded)
	require.Equal(t, types.FaultPauseEndV1_FAULT_PAUSE_END_V1_OUTAGE, event.End)
	row, _ = f.faultPause(t, pauseRefusal)
	require.Equal(t, []uint64{1_200, 1_220}, faultHeights(row), "the other two still count")
	require.Equal(t, uint64(100), row.LastPauseBlocks)
	require.Equal(t, uint64(1_720), row.RepeatUntilHeight)
	f.note(t, pauseRefusal, 1_240)
	row, _ = f.faultPause(t, pauseRefusal)
	require.Equal(t, uint64(1_440), row.PausedUntilHeight, "the second pause, as if the first try had not been")

	// More faults than are needed: the pause stays.
	g := newFaultPauseFixture(t)
	g.setPauseRules(t, 1, pauseRefusal)
	g.note(t, pauseRefusal, 1_000)
	g.setPauseRules(t, 2, pauseRefusal)
	g.note(t, pauseRefusal, 1_001)
	g.setPauseRules(t, 1, pauseRefusal)
	g.note(t, pauseRefusal, 1_002)
	require.NoError(t, g.keeper.excuseFaults(g.at(1_003), 1_000, 1_001))
	row, _ = g.faultPause(t, pauseRefusal)
	require.Equal(t, uint64(1_102), row.PausedUntilHeight)
	require.Len(t, row.PausedBy, 2)
	// Without a fault that is left the row goes.
	require.NoError(t, g.keeper.excuseFaults(g.at(1_003), 1_000, 1_003))
	_, has := g.faultPause(t, pauseRefusal)
	require.False(t, has)
	g.requireNoFaultPauses(t)
}

// The material came late because of an outage that is only declared afterwards.
func TestOutageUndoesTheStopForLateMaterial(t *testing.T) {
	f := newFaultPauseFixture(t)
	due := f.lock(t).DueHeight
	f.blocks(t, 14, due)
	require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, f.submitAs(t, f.builders[0], due+1, f.committed(t, due+1, 0xb1)))
	require.True(t, f.pausedFor(hubtypes.WorkerPauseReasonTimeout))
	require.NoError(t, f.keeper.v1OnRetroactiveOutage(f.at(int64(due+2)), due-3, due, 3))
	require.True(t, f.pausedFor(hubtypes.WorkerPauseReasonTimeout), "it was over when the window ran out")
	ctx := f.at(int64(due + 2))
	require.NoError(t, f.keeper.v1OnRetroactiveOutage(ctx, due-3, due+2, 5))
	require.False(t, f.pausedFor(hubtypes.WorkerPauseReasonTimeout))
	event := lastTypedEvent(t, ctx, &types.EventFaultPauseEnded{}).(*types.EventFaultPauseEnded)
	require.Equal(t, types.FaultPauseEndV1_FAULT_PAUSE_END_V1_OUTAGE, event.End)
	has, err := f.keeper.Penalty.MaterialPauses.Has(f.ctx, f.workerKey(t))
	require.NoError(t, err)
	require.False(t, has)
}

func TestFaultPausesSurviveGenesis(t *testing.T) {
	f := newFaultPauseFixture(t)
	for _, height := range []uint64{1_000, 1_010, 1_020} {
		f.note(t, pauseRefusal, height)
	}
	f.note(t, pauseMissed, 1_020)
	var exported types.GenesisState
	require.NoError(t, f.keeper.exportPenaltyGenesis(f.ctx, &exported))
	require.Len(t, exported.FaultPauses.Pauses, 2)
	require.NoError(t, exported.FaultPauses.Validate())

	g := newFaultPauseFixture(t)
	require.NoError(t, g.keeper.initFaultPauses(g.ctx, exported.FaultPauses))
	var again types.GenesisState
	require.NoError(t, g.keeper.exportPenaltyGenesis(g.ctx, &again))
	require.Equal(t, exported.FaultPauses, again.FaultPauses)
	g.endPauses(t, 1_120)
	row, _ := g.faultPause(t, pauseRefusal)
	require.Zero(t, row.PausedUntilHeight)
	require.NoError(t, g.keeper.excuseFaults(g.at(1_121), 1_000, 1_021))
	g.requireNoFaultPauses(t)

	for name, change := range map[string]func(*types.FaultPauseGenesisState){
		"twice":              func(s *types.FaultPauseGenesisState) { s.Pauses[1] = s.Pauses[0] },
		"no kind":            func(s *types.FaultPauseGenesisState) { s.Pauses[0].Kind = 0 },
		"nobody":             func(s *types.FaultPauseGenesisState) { s.Pauses[0].OperatorAddress = "" },
		"empty":              func(s *types.FaultPauseGenesisState) { s.Pauses[0].Entries = nil },
		"no order":           func(s *types.FaultPauseGenesisState) { s.Pauses[1].PausedBy[0].TaskId = nil },
		"descending":         func(s *types.FaultPauseGenesisState) { s.Pauses[1].PausedBy[0].Height = 1_011 },
		"a gateway":          func(s *types.FaultPauseGenesisState) { s.Pauses[0].Entries[0].GatewayAddress = f.worker },
		"another end":        func(s *types.FaultPauseGenesisState) { s.Pauses[1].PausedUntilHeight++ },
		"counted in a pause": func(s *types.FaultPauseGenesisState) { s.Pauses[1].Entries = s.Pauses[0].Entries },
		"no cause":           func(s *types.FaultPauseGenesisState) { s.Pauses[1].PausedBy = nil },
	} {
		var state types.GenesisState
		require.NoError(t, f.keeper.exportPenaltyGenesis(f.ctx, &state))
		change(state.FaultPauses)
		require.Error(t, state.FaultPauses.Validate(), name)
	}
}

func TestSilentVerifierIsNotDrawn(t *testing.T) {
	f := newV1C3Fixture(t)
	f.v1Params = f.v1Params.WithTimeoutFaultsRecorded()
	f.setPauseRules(t, 0, pauseMissed, pauseSilent, pauseDisputed)
	verifier, other := c3Addr(0xb1), c3Addr(0xb2)
	f.addVerifier(t, verifier)
	f.dispatch(t, 5)
	require.NoError(t, f.keeper.V1C3.Panel.Set(f.ctx, f.taskKey, types.V1PanelAssignmentState{TaskId: f.taskID, ModelId: f.modelID, Worker: f.worker, RequiredEnvClassId: c3Env}))
	eligible := func(height int64) bool {
		ctx := f.at(height)
		check, err := f.keeper.v1PoolEligibilityAt(ctx, uint64(height))
		require.NoError(t, err)
		_, ok := f.keeper.v1VerifierEligible(ctx, check.hub, verifier, f.modelID, check.minBond, check.epoch, f.v1Params)
		return ok
	}
	require.True(t, eligible(100))
	miss := func(height uint64) context.Context {
		ctx := f.at(int64(height))
		charged, err := f.keeper.v1FaultMiss(ctx, verifier, f.taskID, f.v1Params, height, true)
		require.NoError(t, err)
		require.Zero(t, charged)
		return ctx
	}

	// It is the only one.
	event := lastTypedEvent(t, miss(100), &types.EventFaultPauseWaived{}).(*types.EventFaultPauseWaived)
	require.Zero(t, event.InService)
	require.NotZero(t, event.Required)
	require.True(t, eligible(101))
	f.requireNoFaultPauses(t)

	// It could have hidden a wrong vote.
	require.NoError(t, f.keeper.v1FaultUnrevealed(f.at(110), verifier, f.taskID, true, f.v1Params, 110))
	require.False(t, eligible(111))
	require.False(t, eligible(209))
	require.True(t, eligible(210))
	require.NoError(t, f.keeper.endFaultPauses(f.at(210), 210, 10))

	// Others are left.
	f.addVerifier(t, other)
	for tag := byte(0xb3); uint32(tag-0xb1) <= event.Required; tag++ {
		f.addVerifier(t, c3Addr(tag))
	}
	miss(220)
	require.False(t, eligible(221))
	require.True(t, eligible(320))
	require.NoError(t, f.keeper.v1FaultUnrevealed(f.at(330), verifier, f.taskID, false, f.v1Params, 330))
	require.False(t, eligible(331))
	require.False(t, f.pausedFor(hubtypes.WorkerPauseReasonTimeout), "a Verifier has no orders to stop")
	require.Empty(t, f.penalties(t))

	response, err := NewQueryServerImpl(f.keeper).OperatorPauses(f.at(331), &types.QueryOperatorPausesRequest{OperatorAddress: verifier})
	require.NoError(t, err)
	require.Len(t, response.FaultPauses, 3)
	require.Nil(t, response.MaterialPause)
	_, err = NewQueryServerImpl(f.keeper).OperatorPauses(f.ctx, &types.QueryOperatorPausesRequest{OperatorAddress: "x"})
	require.Error(t, err)
}

// The third refused probe stops the orders of the Worker, and the reviews last longer than
// the stop.
func TestRefusedProbesPauseAWorker(t *testing.T) {
	r := newC5Refusal(t)
	f := r.f
	f.v1Params = f.v1Params.WithTimeoutFaultsRecorded()
	f.setPauseRules(t, 2, pauseRefusal)
	bond := f.st.c2.bonds[f.worker]
	for i := uint64(0); i < 3; i++ {
		require.False(t, f.pausedFor(hubtypes.WorkerPauseReasonTimeout))
		issued := 10_000 + i*100
		response, err := r.report(issued+1, r.refusal(t, 100+i, issued, c5Options{}))
		require.NoError(t, err)
		require.False(t, response.LateBooked)
	}
	require.True(t, f.pausedFor(hubtypes.WorkerPauseReasonTimeout))
	require.False(t, f.pausedFor(hubtypes.WorkerPauseReasonPendingCheat))
	require.Equal(t, bond, f.st.c2.bonds[f.worker])
	for _, rule := range types.RecommendedFaultPauseRules() {
		if rule.Kind == pauseRefusal {
			require.LessOrEqual(t, rule.MaxBlocks, f.v1Params.Verification.ProbeRefusalWindowBlocks)
		}
	}
}
