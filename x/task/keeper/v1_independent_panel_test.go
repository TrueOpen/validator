package keeper

import (
	"testing"

	"cosmossdk.io/collections"
	"github.com/stretchr/testify/require"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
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

// A Verifier that registered, locked its role and declared its class has a seat from the
// moment its bond is in force: its bond is REGISTERED then, and no verification makes it
// ACTIVE. A bond that is jailed, leaving or gone has none.
func TestARegisteredBondHasASeat(t *testing.T) {
	for status, seat := range map[hubtypes.ServiceBondStatus]bool{
		hubtypes.ServiceBondStatusRegistered: true, hubtypes.ServiceBondStatusActive: true,
		hubtypes.ServiceBondStatusJailed: false, hubtypes.ServiceBondStatusUnbonding: false,
		hubtypes.ServiceBondStatusExited: false, hubtypes.ServiceBondStatusTombstoned: false,
		hubtypes.ServiceBondStatus_SERVICE_BOND_STATUS_UNSPECIFIED: false,
	} {
		f := newV1C3Fixture(t)
		f.independentOnly(t)
		verifier := c3Addr(0xb1)
		f.addVerifier(t, verifier)
		row := f.c3.rows[verifier]
		row.Status = status
		f.c3.rows[verifier] = row
		check, err := f.keeper.v1PoolEligibilityAt(f.ctx, 10)
		require.NoError(t, err)
		_, ok := f.keeper.v1VerifierEligible(f.ctx, check.hub, verifier, f.modelID, check.minBond, check.epoch, f.v1Params)
		require.Equal(t, seat, ok, status.String())
	}
}

// A Verifier is in the pool of its class whichever it did first, declare the class or lock
// the role, and a node that turns Worker leaves the pool.
func TestTheRoleLockMovesADeclaredNodeIntoThePoolOfItsClass(t *testing.T) {
	const worker, verifier = hubtypes.ServiceRoleLockV1_SERVICE_ROLE_LOCK_V1_WORKER, hubtypes.ServiceRoleLockV1_SERVICE_ROLE_LOCK_V1_VERIFIER
	f := newV1C3Fixture(t)
	f.independentOnly(t)
	node := c3Addr(0xb1)
	check := func(in bool) {
		t.Helper()
		pool, err := f.keeper.v1ClassPool(f.ctx, c3Env)
		require.NoError(t, err)
		if in {
			require.Equal(t, []string{node}, pool)
		} else {
			require.Empty(t, pool)
		}
	}
	switchRole := func(role hubtypes.ServiceRoleLockV1) {
		t.Helper()
		row := f.c3.rows[node]
		row.RoleLock = role
		f.c3.rows[node] = row
		require.NoError(t, f.keeper.V1ServiceRoleSwitched(f.ctx, node, role))
	}
	f.addRow(node, hubtypes.ServiceRoleLockV1_SERVICE_ROLE_LOCK_V1_UNSPECIFIED, 1_000)
	require.NoError(t, f.keeper.V1ServiceRoleSwitched(f.ctx, node, verifier), "without a class there is nothing to join")
	check(false)
	f.declareEnv(t, node, c3Env)
	check(false)
	switchRole(verifier)
	check(true)
	require.NoError(t, f.keeper.V1ServiceRoleSwitched(f.ctx, node, verifier))
	check(true)
	switchRole(worker)
	check(false)
}

// The lock of the Verifier role fails while the pool of the declared class is full: the node
// hears of it.
func TestTheRoleLockSaysThatThePoolIsFull(t *testing.T) {
	f := newV1C3Fixture(t)
	node := c3Addr(0xb1)
	f.addRow(node, hubtypes.ServiceRoleLockV1_SERVICE_ROLE_LOCK_V1_UNSPECIFIED, 1_000)
	f.declareEnv(t, node, c3Env)
	for i := 0; i < types.V1MaxVerifiersPerEnvClass; i++ {
		raw := make([]byte, 20)
		raw[0], raw[1] = 0xee, byte(i)
		require.NoError(t, f.keeper.V1C3.EnvPool.Set(f.ctx, collections.Join(types.Hash32Key(types.V1EnvClassHash(c3Env)), types.AddrKey(raw))))
	}
	require.ErrorContains(t, f.keeper.V1ServiceRoleSwitched(f.ctx, node, hubtypes.ServiceRoleLockV1_SERVICE_ROLE_LOCK_V1_VERIFIER), "holds at most")
}

// A member of the pool of a class holds the minimum bond of its own: a Verifier with less
// does not join, by either message, and one that came to have less can be taken out. Having
// the minimum again, it declares its class again.
func TestAMemberOfThePoolHoldsTheMinimumBond(t *testing.T) {
	const least = uint64(500)
	f := newV1C3Fixture(t)
	f.independentOnly(t)
	f.c3.params.Service.ServiceBondMinInitial = shared.NewAmount(least)
	members := func() int {
		t.Helper()
		pool, err := f.keeper.v1ClassPool(f.ctx, c3Env)
		require.NoError(t, err)
		return len(pool)
	}
	declare := func(node string) error {
		_, err := f.server.DeclareOperatorEnvClass(f.at(4), &types.MsgDeclareOperatorEnvClass{OperatorAddress: node, EnvClassId: c3Env, ModelId: f.modelID})
		return err
	}
	lock := func(node string) error {
		row := f.c3.rows[node]
		row.RoleLock = hubtypes.ServiceRoleLockV1_SERVICE_ROLE_LOCK_V1_VERIFIER
		f.c3.rows[node] = row
		return f.keeper.V1ServiceRoleSwitched(f.ctx, node, row.RoleLock)
	}
	prune := func(node string) error {
		_, err := f.server.PruneEnvPoolMember(f.at(10), &types.MsgPruneEnvPoolMember{OperatorAddress: node, SubmitterAddress: c3Addr(0x5f)})
		return err
	}
	const open = hubtypes.ServiceRoleLockV1_SERVICE_ROLE_LOCK_V1_UNSPECIFIED

	below, other, exact := c3Addr(0xb1), c3Addr(0xb2), c3Addr(0xb3)
	f.addRow(below, open, least-1)
	require.NoError(t, lock(below), "without a class there is nothing to join")
	require.ErrorContains(t, declare(below), "at least 500, it has 499")
	f.addRow(other, open, 0)
	require.NoError(t, declare(other))
	require.ErrorContains(t, lock(other), "at least 500, it has 0")
	require.Zero(t, members())

	f.addRow(exact, open, least)
	require.NoError(t, lock(exact))
	require.NoError(t, declare(exact))
	require.Equal(t, 1, members())
	require.ErrorContains(t, prune(exact), "can still serve")

	// The bond falls below the minimum.
	f.st.c2.bonds[exact]--
	require.NoError(t, prune(exact))
	require.Zero(t, members())
	require.ErrorContains(t, declare(exact), "at least 500, it has 499")
	f.st.c2.bonds[exact]++
	require.Zero(t, members())
	require.NoError(t, declare(exact))
	require.Equal(t, 1, members())

	// The minimum rises above the bond.
	f.c3.params.Service.ServiceBondMinInitial = shared.NewAmount(least + 1)
	require.NoError(t, declare(exact), "a member stays one until it is taken out")
	require.Equal(t, 1, members())
	require.NoError(t, prune(exact))
	require.Zero(t, members())
	require.ErrorContains(t, prune(exact), "in no environment class pool")
}

// A full pool has a place again once a member below the minimum is taken out.
func TestAFullPoolHasAPlaceOnceAMemberBelowTheMinimumIsOut(t *testing.T) {
	f := newV1C3Fixture(t)
	f.independentOnly(t)
	f.c3.params.Service.ServiceBondMinInitial = shared.NewAmount(500)
	address := func(i int) string {
		raw := make([]byte, 20)
		raw[0], raw[1] = 0xee, byte(i)
		node, err := f.keeper.addressCodec.BytesToString(raw)
		require.NoError(t, err)
		return node
	}
	for i := 0; i < types.V1MaxVerifiersPerEnvClass; i++ {
		f.addRow(address(i), hubtypes.ServiceRoleLockV1_SERVICE_ROLE_LOCK_V1_VERIFIER, 500)
		f.declareEnv(t, address(i), c3Env)
	}
	next := address(200)
	f.addRow(next, hubtypes.ServiceRoleLockV1_SERVICE_ROLE_LOCK_V1_VERIFIER, 500)
	join := func() error {
		_, err := f.server.DeclareOperatorEnvClass(f.at(4), &types.MsgDeclareOperatorEnvClass{OperatorAddress: next, EnvClassId: c3Env, ModelId: f.modelID})
		return err
	}
	require.ErrorContains(t, join(), "holds at most")
	f.st.c2.bonds[address(7)] = 499
	_, err := f.server.PruneEnvPoolMember(f.at(10), &types.MsgPruneEnvPoolMember{OperatorAddress: address(7), SubmitterAddress: c3Addr(0x5f)})
	require.NoError(t, err)
	require.NoError(t, join())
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

// A pair that is short for every Worker is not refused for a Worker that is linked to
// one of its Verifiers: that is the pair's pause, with its grace, and the query says
// the same as the admission. The refusal of a linked Worker while the pair has enough
// Verifiers is tested through MsgRecordDispatch (v1_linked_worker_dispatch_test.go):
// the handler drops what a refused entry wrote, which a call of the admission does not.
func TestAPairShortForEveryWorkerIsNotRefusedForALinkedWorker(t *testing.T) {
	f := newV1C3Fixture(t)
	f.independentOnly(t)
	for tag := byte(0xb1); tag <= 0xb5; tag++ {
		f.addVerifier(t, c3Addr(tag))
	}
	params := f.v1Params
	query := &queryServer{k: f.keeper}
	ask := func(height uint64) *types.QueryV1VerifierCoverResponse {
		response, err := query.V1VerifierCover(f.at(int64(height)), &types.QueryV1VerifierCoverRequest{ModelId: f.modelID, WorkerAddress: f.worker})
		require.NoError(t, err)
		return response
	}
	// The Worker and one Verifier have a common funder: four of the five entities are
	// apart from the Worker, which is enough.
	for _, operator := range []string{f.worker, c3Addr(0xb4)} {
		row := f.c3.rows[operator]
		row.BondFunderAddresses = []string{c3Addr(0xf1)}
		f.c3.rows[operator] = row
	}
	height := uint64(10)
	answer := ask(height)
	require.Equal(t, uint32(5), answer.Entities)
	require.Equal(t, uint32(4), answer.EntitiesApartFromWorker)
	require.Equal(t, uint32(4), answer.RequiredEntities)
	require.False(t, answer.WorkerRefused)
	require.Equal(t, height, answer.SnapshotHeight, "no snapshot is stored yet: the one the admission would take")
	require.NoError(t, f.keeper.v1AdmitDispatch(f.at(int64(height)), f.taskKey, f.worker, f.modelID, height, height, params))
	answer = ask(height + 1)
	require.False(t, answer.WorkerRefused)
	require.Equal(t, height, answer.SnapshotHeight, "the stored snapshot, while it is fresh")
	// Two Verifiers leave: three entities are left for every Worker, two of them apart
	// from this one. The Worker is not refused for its link.
	f.pause(c3Addr(0xb1), true)
	f.pause(c3Addr(0xb2), true)
	height += types.V1PoolSnapshotIntervalBlocks
	answer = ask(height)
	require.Equal(t, uint32(3), answer.Entities)
	require.Equal(t, uint32(2), answer.EntitiesApartFromWorker)
	require.False(t, answer.WorkerRefused)
	require.NoError(t, f.keeper.v1AdmitDispatch(f.at(int64(height)), f.taskKey, f.worker, f.modelID, height, height, params),
		"an order on its way is taken until the pair is counted")
	backlog := f.backlog(t)
	require.False(t, backlog.PausedNewDispatch)
	answer = ask(height)
	require.Equal(t, uint32(3), answer.Entities)
	require.False(t, answer.WorkerRefused)
	require.Equal(t, height, answer.SnapshotHeight)
}

// With the floor above the slots of the Verifiers, more tasks than there are slots wait
// for free seats and the pair goes on taking orders; it pauses at the floor.
func TestMoreTasksThanSlotsWaitBelowTheFloorWithoutAPause(t *testing.T) {
	f := newV1C3Fixture(t)
	f.independentOnly(t)
	for tag := byte(0xb1); tag <= 0xb4; tag++ {
		f.addVerifier(t, c3Addr(tag))
	}
	params := f.v1Params
	params.Verification.MinRefBacklogPauseFloor = 100
	require.NoError(t, params.Validate())
	require.NoError(t, f.keeper.Params.Set(f.ctx, params))
	require.NoError(t, f.keeper.v1AdmitDispatch(f.ctx, f.taskKey, f.worker, f.modelID, 5, 5, params))
	line, capacity, err := f.keeper.v1PauseLine(f.ctx, f.modelID, c3Env, params)
	require.NoError(t, err)
	require.Equal(t, uint64(32), capacity, "four Verifiers of eight slots each")
	require.Equal(t, uint64(100), line)
	for i := uint64(1); i < line; i++ {
		require.NoError(t, f.keeper.v1BacklogReferenceEnter(f.ctx, f.modelID, c3Env, params, 100))
	}
	backlog := f.backlog(t)
	require.Equal(t, line-1, backlog.RefArbInflight)
	require.Greater(t, backlog.RefArbInflight, capacity)
	require.False(t, backlog.PausedNewDispatch)
	require.NoError(t, f.keeper.v1AdmitDispatch(f.at(101), f.taskKey, f.worker, f.modelID, 101, 101, params),
		"an order is taken while tasks wait in a number beyond the slots")
	require.NoError(t, f.keeper.v1BacklogReferenceEnter(f.ctx, f.modelID, c3Env, params, 102))
	backlog = f.backlog(t)
	require.True(t, backlog.PausedNewDispatch)
	require.Equal(t, uint64(102), backlog.PausedAtHeight)
}
