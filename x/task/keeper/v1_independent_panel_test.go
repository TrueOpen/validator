package keeper

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/task/types"
)

// A chain without reference Verifiers: force_reference_majority is off and a
// (model, environment class) takes orders while min_independent_verifiers_pure
// entities are eligible Verifiers of it.

// fourParams are the draw parameters of such a chain at the lowest threshold.
func fourParams() types.TaskParamsV1 {
	params := c3Params()
	params.Verification.MinIndependentVerifiersPure = 4
	return params
}

// independentOnly switches the fixture to panels of independent Verifiers with
// the threshold at four, before the dispatch freezes the task's parameters.
func (f *v1C3Fixture) independentOnly(t *testing.T) {
	t.Helper()
	params, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	params.Verification.ForceReferenceMajority = false
	params.Verification.MinIndependentVerifiersPure = 4
	require.NoError(t, params.Validate())
	require.NoError(t, f.keeper.Params.Set(f.ctx, params))
	f.v1Params = params
}

// fill takes every slot of a Verifier.
func (f *v1C3Fixture) fill(t *testing.T, operator string) {
	t.Helper()
	row := f.c3.rows[operator]
	row.MaxConcurrentVerifications = 1
	f.c3.rows[operator] = row
	raw, err := f.keeper.addressCodec.StringToBytes(operator)
	require.NoError(t, err)
	require.NoError(t, f.keeper.v1AddInflight(f.ctx, raw, 1))
}

// pause sets the Verifier's own pause, which makes it ineligible.
func (f *v1C3Fixture) pause(operator string, paused bool) {
	row := f.c3.rows[operator]
	row.VerifierPaused = paused
	f.c3.rows[operator] = row
}

// coverageTurn is a height at or after from at which the coverage of the
// fixture model is looked at.
func (f *v1C3Fixture) coverageTurn(from uint64) uint64 {
	turn := uint64(f.modelID[0]) / (256 / types.V1CoverageIntervalBlocks)
	height := from - from%types.V1CoverageIntervalBlocks + turn
	if height < from {
		height += types.V1CoverageIntervalBlocks
	}
	return height
}

func (f *v1C3Fixture) backlog(t *testing.T) types.ModelEnvVerifyBacklogState {
	t.Helper()
	backlog, err := f.keeper.v1Backlog(f.ctx, f.modelID, c3Env)
	require.NoError(t, err)
	return backlog
}

// Four eligible entities of which three are free make a panel: the free ones
// take the seats and the full one stands by as the substitute.
func TestFourVerifiersOfWhichThreeAreFreeMakeAPanel(t *testing.T) {
	params := fourParams()
	for i := 0; i < 50; i++ {
		plan := c3Plan(c3Pool(3, 1, 0), params, c3Seed(i))
		require.False(t, plan.noPanel)
		require.False(t, plan.refMajority)
		require.Equal(t, []bool{false, false, false}, plan.primaryRef)
		require.ElementsMatch(t, []string{"op-000", "op-001", "op-002"}, plan.primaries)
		require.Equal(t, []string{"op-003"}, plan.backups, "the full Verifier is the substitute")
		require.Empty(t, plan.backupRef)
	}
	// With more entities than seats and substitutes, the substitutes are the
	// next ones of the ranking, free or not, and no entity sits twice.
	plan := c3Plan(c3Pool(5, 3, 0), params, c3Seed(1))
	require.Len(t, plan.primaries, 3)
	require.Len(t, plan.backups, int(params.Verification.BackupVerifierCount))
	seen := map[string]bool{}
	for _, operator := range append(append([]string(nil), plan.primaries...), plan.backups...) {
		require.False(t, seen[operator])
		seen[operator] = true
	}
}

func TestTooFewVerifiersMakeNoPanel(t *testing.T) {
	params := fourParams()
	require.True(t, c3Plan(c3Pool(3, 0, 0), params, c3Seed(1)).noPanel, "three eligible entities are below the threshold of four")
	require.True(t, c3Plan(c3Pool(2, 2, 0), params, c3Seed(1)).noPanel, "two free entities cannot fill three seats")
	require.False(t, c3Plan(c3Pool(4, 0, 0), params, c3Seed(1)).noPanel)
	// The share of free entities is counted against the eligible ones.
	require.True(t, c3Plan(c3Pool(4, 6, 0), params, c3Seed(1)).noPanel, "4 free of 10 is below the share of 50%")
	require.False(t, c3Plan(c3Pool(5, 5, 0), params, c3Seed(1)).noPanel)
	// A Verifier that is no longer eligible counts for nothing, as a seat, a
	// substitute or towards the threshold.
	gone := func(c v1Candidate) bool { return c.operator != "op-003" }
	free := func(c v1Candidate) bool { return c.idle && gone(c) }
	require.True(t, v1PlanPanel(c3Pool(4, 0, 0), params, c3Seed(1), free, gone).noPanel)
	plan := v1PlanPanel(c3Pool(5, 0, 0), params, c3Seed(1), free, gone)
	require.False(t, plan.noPanel)
	require.NotContains(t, append(append([]string(nil), plan.primaries...), plan.backups...), "op-003")
	// The threshold is the parameter: seven needs seven.
	seven := c3Params()
	require.Equal(t, uint32(7), seven.Verification.MinIndependentVerifiersPure)
	require.True(t, c3Plan(c3Pool(6, 0, 0), seven, c3Seed(1)).noPanel)
	require.True(t, c3Plan(c3Pool(3, 4, 0), seven, c3Seed(1)).noPanel, "three free of seven is below the share of 50%")
	require.False(t, c3Plan(c3Pool(4, 3, 0), seven, c3Seed(1)).noPanel, "seven eligible entities, four of them free")
}

// Identities that share an address are one entity: four of them that are two
// entities do not reach a threshold of four.
func TestVerifiersThatShareAnAddressCountOnce(t *testing.T) {
	candidates := []v1Candidate{
		{operator: "a", addresses: []string{"a", "funder"}, capacity: 8, idle: true},
		{operator: "b", addresses: []string{"b", "funder"}, capacity: 8, idle: true},
		{operator: "c", addresses: []string{"c"}, capacity: 8, idle: true},
		{operator: "d", addresses: []string{"d"}, capacity: 8, idle: true},
	}
	pool := v1Pool{entities: v1GroupEntities(candidates, []string{"worker"})}
	require.Len(t, pool.entities, 3)
	require.True(t, c3Plan(pool, fourParams(), c3Seed(1)).noPanel)
	// An identity linked to the Worker is no candidate for its orders.
	candidates[1].addresses = []string{"b"}
	linked := v1Pool{entities: v1GroupEntities(candidates, []string{"worker", "d"})}
	require.Len(t, linked.entities, 3)
	require.True(t, c3Plan(linked, fourParams(), c3Seed(1)).noPanel)
	apart := v1Pool{entities: v1GroupEntities(candidates, []string{"worker"})}
	require.False(t, c3Plan(apart, fourParams(), c3Seed(1)).noPanel)
}

// The whole path on a chain without reference Verifiers: the order is admitted,
// sampled and seated with three of four Verifiers while the fourth is full.
func TestAnOrderIsSeatedWithoutReferenceVerifiers(t *testing.T) {
	f := newV1C3Fixture(t)
	f.independentOnly(t)
	for tag := byte(0xb1); tag <= 0xb4; tag++ {
		f.addVerifier(t, c3Addr(tag))
	}
	full := c3Addr(0xb4)
	f.fill(t, full)
	require.NoError(t, f.keeper.v1AdmitDispatch(f.ctx, f.taskKey, f.worker, f.modelID, 5, 5, f.v1Params))
	require.True(t, f.backlog(t).EverCovered)
	f.sampleAndLock(t)
	panel := f.panel(t)
	require.False(t, panel.IsReferenceMajority)
	require.ElementsMatch(t, []string{c3Addr(0xb1), c3Addr(0xb2), c3Addr(0xb3)}, panel.PrimaryVerifiers)
	require.Equal(t, []string{full}, panel.BackupIndependentVerifiers)
	require.Empty(t, panel.BackupReferenceVerifier)
	for _, verifier := range panel.PrimaryVerifiers {
		require.Equal(t, uint64(1), f.inflight(t, verifier))
	}
	require.Equal(t, uint64(1), f.inflight(t, full), "a substitute that is not woken takes no slot")
}

// With three Verifiers the order is not taken at all; with a fourth it is.
func TestAPairBelowTheThresholdTakesNoOrder(t *testing.T) {
	f := newV1C3Fixture(t)
	f.independentOnly(t)
	for tag := byte(0xb1); tag <= 0xb3; tag++ {
		f.addVerifier(t, c3Addr(tag))
	}
	requireRejectCode(t, f.keeper.v1AdmitDispatch(f.ctx, f.taskKey, f.worker, f.modelID, 10, 10, f.v1Params),
		types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_MODEL_ENV_UNCOVERED)
	require.False(t, f.backlog(t).EverCovered)
	f.addVerifier(t, c3Addr(0xb4))
	require.NoError(t, f.keeper.v1AdmitDispatch(f.ctx, f.taskKey, f.worker, f.modelID, 10, 10, f.v1Params))
	// A full Verifier is eligible: the pair stays covered.
	f.fill(t, c3Addr(0xb4))
	require.NoError(t, f.keeper.v1RefreshIndependentCoverage(f.ctx, f.modelID, c3Env, f.v1Params, 20))
	require.Zero(t, f.backlog(t).UncoveredSinceHeight)
	// Two identities with a common funder are one entity.
	g := newV1C3Fixture(t)
	g.independentOnly(t)
	for tag := byte(0xb1); tag <= 0xb4; tag++ {
		g.addVerifier(t, c3Addr(tag))
	}
	for _, operator := range []string{c3Addr(0xb1), c3Addr(0xb2)} {
		row := g.c3.rows[operator]
		row.BondFunderAddresses = []string{c3Addr(0xf1)}
		g.c3.rows[operator] = row
	}
	requireRejectCode(t, g.keeper.v1AdmitDispatch(g.ctx, g.taskKey, g.worker, g.modelID, 10, 10, g.v1Params),
		types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_MODEL_ENV_UNCOVERED)
}

// A pair that falls below the threshold stops taking new orders at its next
// turn, with the grace for the orders already issued, and takes them again once
// it is back.
func TestLosingAVerifierPausesThePairAndItsReturnResumesIt(t *testing.T) {
	f := newV1C3Fixture(t)
	f.independentOnly(t)
	for tag := byte(0xb1); tag <= 0xb4; tag++ {
		f.addVerifier(t, c3Addr(tag))
	}
	params := f.v1Params
	require.NoError(t, f.keeper.v1AdmitDispatch(f.ctx, f.taskKey, f.worker, f.modelID, 10, 10, params))
	f.pause(c3Addr(0xb4), true)
	lost := f.coverageTurn(100)
	// Not its turn: nothing changes.
	require.NoError(t, f.keeper.v1RunCoverage(f.at(int64(lost-1)), lost-1))
	require.Zero(t, f.backlog(t).UncoveredSinceHeight)
	require.NoError(t, f.keeper.v1RunCoverage(f.at(int64(lost)), lost))
	backlog := f.backlog(t)
	require.Equal(t, lost, backlog.UncoveredSinceHeight)
	require.True(t, backlog.EverCovered)
	grace := lost + params.Verification.PausePropagationGraceBlocks
	require.NoError(t, f.keeper.v1AdmitDispatch(f.ctx, f.taskKey, f.worker, f.modelID, grace, grace+params.Dispatch.RecordDeadlineBlocks, params),
		"an order issued within the grace is still taken")
	requireRejectCode(t, f.keeper.v1AdmitDispatch(f.ctx, f.taskKey, f.worker, f.modelID, grace+1, grace+1, params),
		types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_MODEL_ENV_UNCOVERED)
	// The next turn, still three: the height it was lost at is kept.
	again := lost + types.V1CoverageIntervalBlocks
	require.NoError(t, f.keeper.v1RunCoverage(f.at(int64(again)), again))
	require.Equal(t, lost, f.backlog(t).UncoveredSinceHeight)
	f.pause(c3Addr(0xb4), false)
	back := again + types.V1CoverageIntervalBlocks
	require.NoError(t, f.keeper.v1RunCoverage(f.at(int64(back)), back))
	require.Zero(t, f.backlog(t).UncoveredSinceHeight)
	require.NoError(t, f.keeper.v1AdmitDispatch(f.ctx, f.taskKey, f.worker, f.modelID, back, back, params))
}

// A pause for the backlog is lifted at the pair's turn once the tasks that were
// held up are gone, also when none of them was seated.
func TestABacklogPauseIsLiftedWithoutAPanelClosing(t *testing.T) {
	f := newV1C3Fixture(t)
	f.independentOnly(t)
	for tag := byte(0xb1); tag <= 0xb4; tag++ {
		f.addVerifier(t, c3Addr(tag))
	}
	params := f.v1Params
	params.Verification.MinRefBacklogPauseFloor = 2
	require.NoError(t, f.keeper.Params.Set(f.ctx, params))
	// The order takes the pool snapshot the line is read from: four Verifiers
	// of eight slots each.
	require.NoError(t, f.keeper.v1AdmitDispatch(f.ctx, f.taskKey, f.worker, f.modelID, 5, 5, params))
	line, capacity, err := f.keeper.v1PauseLine(f.ctx, f.modelID, c3Env, params)
	require.NoError(t, err)
	require.Equal(t, uint64(32), capacity)
	require.Equal(t, uint64(32), line)
	for i := uint64(0); i < line; i++ {
		require.NoError(t, f.keeper.v1BacklogReferenceEnter(f.ctx, f.modelID, c3Env, params, 100))
	}
	require.True(t, f.backlog(t).PausedNewDispatch)
	// The tasks end at their deadlines: the count falls, no panel closes.
	backlog := f.backlog(t)
	backlog.RefArbInflight = line/2 + 1
	require.NoError(t, f.keeper.v1SetBacklog(f.ctx, backlog))
	turn := f.coverageTurn(200)
	require.NoError(t, f.keeper.v1RunCoverage(f.at(int64(turn)), turn))
	require.True(t, f.backlog(t).PausedNewDispatch, "above half the line")
	backlog.RefArbInflight = line / 2
	require.NoError(t, f.keeper.v1SetBacklog(f.ctx, backlog))
	turn += types.V1CoverageIntervalBlocks
	require.NoError(t, f.keeper.v1RunCoverage(f.at(int64(turn)), turn))
	require.False(t, f.backlog(t).PausedNewDispatch)
}

// A chain that keeps the reference majority is not touched by any of this: the
// coverage step writes nothing, and the independent Verifiers do not cover a
// pair.
func TestTheReferenceMajorityChainIsUnchanged(t *testing.T) {
	f := newV1C3Fixture(t)
	require.True(t, f.v1Params.Verification.ForceReferenceMajority)
	for tag := byte(0xb1); tag <= 0xb8; tag++ {
		f.addVerifier(t, c3Addr(tag))
	}
	requireRejectCode(t, f.keeper.v1AdmitDispatch(f.ctx, f.taskKey, f.worker, f.modelID, 10, 10, f.v1Params),
		types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_MODEL_ENV_UNCOVERED)
	f.addReference(t, c3Addr(0xe1))
	before := f.backlog(t)
	for height := uint64(100); height < 100+2*types.V1CoverageIntervalBlocks; height++ {
		require.NoError(t, f.keeper.v1RunCoverage(f.at(int64(height)), height))
	}
	require.Equal(t, before, f.backlog(t))
}

// Every height has a turn, and the turns of V1CoverageIntervalBlocks blocks
// cover every model id once.
func TestTheCoverageTurnsCoverEveryModel(t *testing.T) {
	require.Zero(t, 256%types.V1CoverageIntervalBlocks)
	seen := map[byte]int{}
	for height := uint64(1_000); height < 1_000+types.V1CoverageIntervalBlocks; height++ {
		first, last := v1CoverageTurn(height)
		require.LessOrEqual(t, first, last)
		for b := int(first); b <= int(last); b++ {
			seen[byte(b)]++
		}
	}
	require.Len(t, seen, 256)
	for b, count := range seen {
		require.Equalf(t, 1, count, "first byte %d", b)
	}
}

// A Worker that shares an address with a Verifier of a pair at the threshold
// takes no order of it, while the pair goes on for the other Workers; the query
// answers as the admission does. A pair that is short for every Worker is not
// refused for the Worker: it keeps its grace.
func TestAWorkerLinkedToAVerifierIsRefusedAndThePairIsNot(t *testing.T) {
	f := newV1C3Fixture(t)
	f.independentOnly(t)
	for tag := byte(0xb1); tag <= 0xb4; tag++ {
		f.addVerifier(t, c3Addr(tag))
	}
	params := f.v1Params
	query := &queryServer{k: f.keeper}
	ask := func() *types.QueryV1VerifierCoverResponse {
		response, err := query.V1VerifierCover(f.ctx, &types.QueryV1VerifierCoverRequest{ModelId: f.modelID, WorkerAddress: f.worker})
		require.NoError(t, err)
		return response
	}
	require.NoError(t, f.keeper.v1AdmitDispatch(f.ctx, f.taskKey, f.worker, f.modelID, 10, 10, params))
	answer := ask()
	require.Equal(t, uint32(4), answer.Entities)
	require.Equal(t, uint32(4), answer.EntitiesApartFromWorker)
	require.Equal(t, uint32(4), answer.RequiredEntities)
	require.False(t, answer.WorkerRefused)
	require.NotZero(t, answer.SnapshotHeight)
	// The Worker and one Verifier get a common funder.
	for _, operator := range []string{f.worker, c3Addr(0xb4)} {
		row := f.c3.rows[operator]
		row.BondFunderAddresses = []string{c3Addr(0xf1)}
		f.c3.rows[operator] = row
	}
	next := 10 + types.V1PoolSnapshotIntervalBlocks
	err := f.keeper.v1AdmitDispatch(f.at(int64(next)), f.taskKey, f.worker, f.modelID, next, next, params)
	requireRejectCode(t, err, types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_WORKER_VERIFIERS_LINKED)
	backlog := f.backlog(t)
	require.False(t, backlog.PausedNewDispatch)
	require.Zero(t, backlog.UncoveredSinceHeight, "the pair is not paused")
	answer = ask()
	require.Equal(t, uint32(4), answer.Entities)
	require.Equal(t, uint32(3), answer.EntitiesApartFromWorker)
	require.True(t, answer.WorkerRefused, "the query answers as the admission does")
	// A fifth Verifier: four are apart from the Worker again.
	f.addVerifier(t, c3Addr(0xb5))
	next += types.V1PoolSnapshotIntervalBlocks
	require.NoError(t, f.keeper.v1AdmitDispatch(f.at(int64(next)), f.taskKey, f.worker, f.modelID, next, next, params))
	require.False(t, ask().WorkerRefused)
	// Two Verifiers leave: three entities are left for every Worker. That is the
	// pair's pause, with its grace, and not a refusal of this Worker.
	f.pause(c3Addr(0xb1), true)
	f.pause(c3Addr(0xb2), true)
	next += types.V1PoolSnapshotIntervalBlocks
	require.NoError(t, f.keeper.v1AdmitDispatch(f.at(int64(next)), f.taskKey, f.worker, f.modelID, next, next, params),
		"an order on its way is taken until the pair is counted")
	answer = ask()
	require.Equal(t, uint32(3), answer.Entities)
	require.False(t, answer.WorkerRefused)
}
