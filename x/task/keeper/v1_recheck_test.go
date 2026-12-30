package keeper

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"cosmossdk.io/collections"
	storetypes "cosmossdk.io/store/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	internaltypes "github.com/TrueOpen/node/x/task/internal/types"
	"github.com/TrueOpen/node/x/task/types"
)

// Tests of the rechecks of unpaid orders and the forced audits (v1_recheck.go,
// v1_recheck_order.go, v1_recheck_funds.go, v1_must_audit.go).

// rcFixture is the panel fixture under material_lock_rule 1 with further orders
// of the same Worker: settled as not drawn, not paid yet.
type rcFixture struct {
	*v1C3Fixture
	origin []byte
	orders [][]byte
	// last is the last height that ran.
	last uint64
}

func rcOrderID(i int) []byte { id := bytes32(byte(i + 1)); id[0] = 0xcc; return id }

// newRCFixture has n unpaid orders and the fixture's own order drawn at 13.
func newRCFixture(t *testing.T, n int, change func(*types.VerificationParamsV1)) *rcFixture {
	t.Helper()
	return newRCFixtureDrawn(t, n, change, func(_ *rcFixture, draw func()) { draw() })
}

// newRCFixtureDrawn runs the draw of the fixture's own order inside around.
func newRCFixtureDrawn(t *testing.T, n int, change func(*types.VerificationParamsV1), around func(f *rcFixture, draw func())) *rcFixture {
	t.Helper()
	f := &rcFixture{v1C3Fixture: newWorkerRuleFixture(t), last: 13}
	// A short late window keeps the tests to a few thousand blocks.
	f.v1Params.Verification.AnchorLateWindowBlocks = 600
	if change != nil {
		change(&f.v1Params.Verification)
	}
	require.NoError(t, f.v1Params.Validate())
	require.NoError(t, f.keeper.Params.Set(f.ctx, f.v1Params))
	f.addVerifier(t, c3Addr(0xb1))
	for _, tag := range []byte{0xe1, 0xe2, 0xe3} {
		f.addReference(t, c3Addr(tag))
	}
	f.origin = f.taskID
	f.dispatch(t, 5)
	for i := 0; i < n; i++ {
		f.cloneOrder(t, rcOrderID(i))
	}
	f.verifiedReceipt(t, 10)
	receipt, err := f.keeper.InferReceipt.Get(f.ctx, f.taskKey)
	require.NoError(t, err)
	for _, id := range f.orders {
		f.settleUndrawn(t, id, receipt)
	}
	around(f, func() { f.drawWith(t, 10, types.BasisPointsMaximum, true) })
	f.compareLogprob()
	for height := uint64(14); height < 20_000; height++ {
		f.setBeacon(height, []string{"valcons-a", "valcons-b"}[height%2], bytes32(byte(height%251+1)))
	}
	return f
}

// cloneOrder dispatches a copy of the fixture's order at 5.
func (f *rcFixture) cloneOrder(t *testing.T, id []byte) {
	t.Helper()
	k, key := f.keeper, types.NewTaskKey(id)
	core, err := k.TaskCore.Get(f.ctx, f.origin2key())
	require.NoError(t, err)
	core.TaskId = id
	require.NoError(t, k.TaskCore.Set(f.ctx, key, core))
	budget, err := k.TaskBudget.Get(f.ctx, f.origin2key())
	require.NoError(t, err)
	budget.TaskId = id
	require.NoError(t, k.TaskBudget.Set(f.ctx, key, budget))
	assignment, err := k.TaskAssignment.Get(f.ctx, f.origin2key())
	require.NoError(t, err)
	assignment.TaskId = id
	require.NoError(t, k.TaskAssignment.Set(f.ctx, key, assignment))
	builders, err := k.GetTaskBuilderSelection(f.ctx, f.origin2key())
	require.NoError(t, err)
	builders.TaskId = id
	builders.SelectedTaskBuildersHash, err = types.SelectedTaskBuildersHash(sdkChainID(f.ctx), id, builders.BuilderSetId, builders.BuilderSetHash, builders.SelectedTaskBuilders)
	require.NoError(t, err)
	require.NoError(t, k.StoreTaskBuilderSelection(f.ctx, key, builders))
	if has, err := k.TaskParamsVersion.Has(f.ctx, f.origin2key()); err == nil && has {
		require.NoError(t, k.PinTaskParams(f.ctx, key))
	}
	f.on(id, func() { f.dispatch(t, 5) })
	f.orders = append(f.orders, id)
}

func (f *rcFixture) origin2key() types.TaskKey { return types.NewTaskKey(f.origin) }

// settleUndrawn settles an order as not drawn at 12, with its receipt at 10.
func (f *rcFixture) settleUndrawn(t *testing.T, id []byte, receipt internaltypes.InferReceiptStoreState) {
	t.Helper()
	key := types.NewTaskKey(id)
	receipt.TaskId = id
	require.NoError(t, f.keeper.InferReceipt.Set(f.ctx, key, receipt))
	meta, err := f.keeper.V1.AuditMeta.Get(f.ctx, key)
	require.NoError(t, err)
	meta.ReceiptHeight, meta.AnchorHeight, meta.DrawHeight, meta.DrawSeed = 10, 10, 12, bytes32(0x77)
	meta.Conclusion, meta.ConclusionHeight = types.AuditConclusionV1_AUDIT_CONCLUSION_V1_UNSELECTED_PASS, 12
	meta.SettledUnits = anchorOnlyGenerated
	require.NoError(t, f.keeper.V1.AuditMeta.Set(f.ctx, key, meta))
	require.NoError(t, f.keeper.closeWorkerBatchTask(f.at(12), key, v1WorkerNet, true, types.WorkerBatchStatusV1_WORKER_BATCH_STATUS_V1_UNSPECIFIED, false, 12))
	require.NoError(t, f.keeper.v1OnConclusion(f.at(12), meta))
	f.bank.fund(shared.TaskChallengeEffectModuleName, int64(v1WorkerNet))
	f.total = f.bank.total()
}

// on runs with the fixture pointed at another order.
func (f *rcFixture) on(id []byte, run func()) {
	taskID, taskKey := f.taskID, f.taskKey
	f.taskID, f.taskKey = id, types.NewTaskKey(id)
	defer func() { f.taskID, f.taskKey = taskID, taskKey }()
	run()
}

// run runs the blocks up to height: the batches first, as the module does.
func (f *rcFixture) run(t *testing.T, to uint64) {
	t.Helper()
	for f.last < to {
		f.last++
		_, err := f.keeper.processWorkerBatchCloses(f.at(int64(f.last)), f.last, 16)
		require.NoError(t, err)
		_, err = f.keeper.processWorkerBatchQueue(f.at(int64(f.last)), f.last, 16)
		require.NoError(t, err)
		f.quietBlocks(t, f.last, f.last)
		if f.last%50 == 0 {
			f.requireSound(t)
		}
	}
	f.requireSound(t)
}

func (f *rcFixture) until(t *testing.T, what string, done func() bool) {
	t.Helper()
	for stop := f.last + 12_000; !done(); {
		require.Less(t, f.last, stop, what)
		f.run(t, f.last+1)
	}
}

func (f *rcFixture) trigger(t *testing.T) (types.RecheckTriggerState, bool) {
	t.Helper()
	row, err := f.keeper.V1RC.Trigger.Get(f.ctx, f.origin2key())
	if errIsNotFound(err) {
		return row, false
	}
	require.NoError(t, err)
	return row, true
}

func (f *rcFixture) triggered(t *testing.T) types.RecheckTriggerState {
	t.Helper()
	f.until(t, "no recheck started", func() bool { _, found := f.trigger(t); return found })
	row, _ := f.trigger(t)
	return row
}

func (f *rcFixture) held(t *testing.T) types.RecheckTriggerState {
	t.Helper()
	f.until(t, "no orders picked", func() bool { row, found := f.trigger(t); return found && row.Status == rcHeld })
	row, _ := f.trigger(t)
	return row
}

func (f *rcFixture) order(t *testing.T, id []byte) (types.RecheckOrderState, bool) {
	t.Helper()
	row, err := f.keeper.V1RC.Order.Get(f.ctx, types.NewTaskKey(id))
	if errIsNotFound(err) {
		return row, false
	}
	require.NoError(t, err)
	return row, true
}

// with lists the orders whose recheck row has the status.
func (f *rcFixture) with(t *testing.T, status types.RecheckOrderStatusV1) [][]byte {
	t.Helper()
	var out [][]byte
	for _, id := range f.orders {
		if row, found := f.order(t, id); found && row.Status == status {
			out = append(out, id)
		}
	}
	return out
}

func (f *rcFixture) must(t *testing.T) types.WorkerMustAuditState {
	t.Helper()
	_, row, err := f.keeper.v1MustAudit(f.ctx, f.worker)
	require.NoError(t, err)
	return row
}

func (f *rcFixture) batch(t *testing.T) types.WorkerBatchState { t.Helper(); return f.batchOf(t, 0) }

func rcAmount(t *testing.T, amount *shared.Amount) uint64 {
	t.Helper()
	value, err := v1OptionalAmount(amount)
	require.NoError(t, err)
	return value
}

// requireSound checks the money and the state: what the batch owes (or paid),
// holds, refunded and forfeited adds up to what its orders earned, and the state
// passes the genesis checks.
func (f *rcFixture) requireSound(t *testing.T) {
	t.Helper()
	require.Equal(t, f.total, f.bank.total(), "the total supply must not change")
	batch, err := f.keeper.WorkerBatch.Get(f.ctx, collections.Join(f.workerKey(t), uint64(0)))
	require.NoError(t, err)
	earned := uint64(0)
	require.NoError(t, f.keeper.WorkerBatchTask.Walk(f.ctx, nil, func(_ types.TaskKey, member types.WorkerBatchTaskState) (bool, error) {
		if member.Final && member.Period == 0 {
			net, err := shared.ParseAmount(member.WorkerNet)
			require.NoError(t, err)
			earned += net
		}
		return false, nil
	}))
	owed, err := shared.ParseAmount(batch.WorkerDue)
	require.NoError(t, err)
	if batch.PaidAmount != nil {
		owed = rcAmount(t, batch.PaidAmount)
	}
	forfeited, err := shared.ParseAmount(batch.ForfeitedAmount)
	require.NoError(t, err)
	require.Equal(t, earned, owed+rcAmount(t, batch.RecheckHeldAmount)+rcAmount(t, batch.RecheckRefundedAmount)+forfeited, "at height %d", f.last)
	genesis := types.GenesisState{}
	require.NoError(t, f.keeper.exportV1RecheckGenesis(f.ctx, &genesis))
	if genesis.Recheck != nil {
		require.NoError(t, types.ValidateRecheckGenesis(*genesis.Recheck), "at height %d", f.last)
	}
}

// passes locks the material of an audited order and has its panel find r.
func (f *rcFixture) passes(t *testing.T, id []byte, r c3Result) {
	t.Helper()
	f.on(id, func() { require.Equal(t, applied, f.attest(t, f.last, 0xa1, false)) })
	f.judged(t, id, r)
}

// judged has the panel of an order with locked material find r.
func (f *rcFixture) judged(t *testing.T, id []byte, r c3Result) {
	t.Helper()
	f.on(id, func() {
		f.until(t, "no panel", func() bool { return f.hasPanel(t) && len(f.panel(t).PrimaryVerifiers) != 0 })
		seats := f.panel(t).PrimaryVerifiers
		f.run(t, f.last+1)
		for _, seat := range seats {
			require.NoError(t, f.commit(t, seat, r, f.last))
		}
		f.run(t, f.last+1)
		for _, seat := range seats {
			if f.meta(t).Conclusion != types.AuditConclusionV1_AUDIT_CONCLUSION_V1_UNSPECIFIED {
				break
			}
			require.NoError(t, f.reveal(t, seat, r, f.last+1))
		}
	})
}

func (f *rcFixture) auditing(t *testing.T, n int) {
	t.Helper()
	f.until(t, "the audits did not start", func() bool { return len(f.with(t, rcOrderAuditing)) == n })
}

func (f *rcFixture) settled(t *testing.T) {
	t.Helper()
	f.until(t, "the batch was not paid", func() bool { return f.batch(t).Status == batchSettled })
}

// requireUntouched checks that a recheck left nothing behind and that the Worker
// was paid for every order.
func (f *rcFixture) requireUntouched(t *testing.T) {
	t.Helper()
	require.Equal(t, pass, f.meta(t).Conclusion)
	f.until(t, "the recheck did not end", func() bool { _, found := f.trigger(t); return !found })
	for _, id := range f.orders {
		_, found := f.order(t, id)
		require.False(t, found)
	}
	must := f.must(t)
	require.Zero(t, must.Level)
	require.Zero(t, must.Remaining)
	require.Zero(t, must.ActiveRechecks)
	f.settled(t)
	require.Equal(t, uint64(len(f.orders)+1)*v1WorkerNet, f.st.earnings[f.worker])
	require.Zero(t, f.batch(t).RecheckHeldCount)
	require.Zero(t, rcAmount(t, f.batch(t).RecheckRefundedAmount))
	require.Empty(t, f.pendingEffects(t))
}

// ---- the order the seed puts the candidates in ----------------------------------------

func TestRecheckOrderVisitsEveryCandidateOnce(t *testing.T) {
	for _, n := range []uint64{1, 2, 3, 5, 16, 17, 1_000, 4_097} {
		order := newRecheckOrder(bytes32(0x5a), n)
		seen := make(map[uint64]bool, n)
		for i := uint64(0); i < n; i++ {
			at := order.at(i)
			require.Less(t, at, n)
			require.False(t, seen[at], "n %d visits %d twice", n, at)
			seen[at] = true
		}
	}
	// Orders at a regular distance are not all picked, or all missed, together.
	hit := 0
	for seed := byte(0); seed < 100; seed++ {
		order := newRecheckOrder(bytes32(seed), 1_000)
		for i := uint64(0); i < 20; i++ {
			if order.at(i)%10 == 0 {
				hit++
				break
			}
		}
	}
	require.Greater(t, hit, 70)
	require.Less(t, hit, 100)
}

// ---- nothing registered ----------------------------------------------------------------

func TestRecheckAfterNothingWasRegistered(t *testing.T) {
	f := newRCFixture(t, 30, nil)
	row := f.triggered(t)
	require.Equal(t, rcReasonNotRegistered, row.Reason)
	require.Equal(t, uint64(31), v1RecheckCandidates(row))
	require.Equal(t, uint32(1), f.must(t).ActiveRechecks)
	require.Equal(t, uint32(1), f.batch(t).RecheckSelectingCount)
	require.False(t, workerBatchPayable(f.batch(t)))
	require.True(t, f.obligations(t))

	row = f.held(t)
	require.Equal(t, uint32(20), row.NewlyHeldOrders)
	require.Len(t, f.with(t, rcOrderHeld), 20)
	require.Zero(t, f.batch(t).RecheckSelectingCount)
	require.Equal(t, uint32(20), f.batch(t).RecheckHeldCount)

	f.until(t, "the audits did not start", func() bool { return len(f.with(t, rcOrderAuditing)) == 20 })
	require.Equal(t, whyNotRegistered, f.meta(t).UnavailableReason)
	row, _ = f.trigger(t)
	require.Equal(t, rcCountNotRegistered, row.CountReason)
	require.Equal(t, uint32(20), f.must(t).Level)
	require.Equal(t, uint32(20), f.must(t).Remaining)
	require.Zero(t, f.must(t).ActiveRechecks)

	// One order is registered and passes, one is found out, the rest never come.
	audited := f.with(t, rcOrderAuditing)
	good := audited[0]
	earned := f.st.earnings[f.worker]
	f.passes(t, good, c3Pass())
	order, _ := f.order(t, good)
	require.Equal(t, rcOrderReleased, order.Status, order.String())
	balance, _ := f.sessionBalance(t)
	f.until(t, "the recheck did not end", func() bool { _, found := f.trigger(t); return !found })
	require.Len(t, f.with(t, rcOrderRefunded), 19)
	after, _ := f.sessionBalance(t)
	require.GreaterOrEqual(t, after, balance)
	require.Equal(t, uint64(19)*v1WorkerNet, rcAmount(t, f.batch(t).RecheckRefundedAmount))
	require.Equal(t, uint32(20), f.must(t).Level, "it counts once")

	f.until(t, "the batch was not paid", func() bool { return f.batch(t).Status == batchSettled })
	require.Equal(t, earned+11*v1WorkerNet, f.st.earnings[f.worker])
	require.Empty(t, f.pendingEffects(t))
	require.Empty(t, f.c3.slashes)
	require.Zero(t, f.batch(t).RecheckHeldCount)
	for i, set := range []collections.KeySet[types.DeadlineIndexKey]{f.keeper.V1RC.SelectQueue, f.keeper.V1RC.CloseQueue, f.keeper.V1RC.OrderDue, f.keeper.V1RC.PlaceQueue} {
		any, err := v1AnyRow(f.ctx, set, nil)
		require.NoError(t, err)
		require.False(t, any, "queue %d", i)
	}
	places, err := f.keeper.v1RecheckPlaces(f.ctx)
	require.NoError(t, err)
	require.Zero(t, places)
}

// Registering late ends the forced audits, not the holds; they are released once
// the order passes.
func TestRecheckLateRegistrationKeepsTheHolds(t *testing.T) {
	f := newRCFixture(t, 5, nil)
	f.held(t)
	require.Equal(t, uint32(1), f.must(t).ActiveRechecks)
	f.passes(t, f.origin, c3Pass())
	require.Equal(t, pass, f.meta(t).Conclusion)
	require.Zero(t, f.must(t).ActiveRechecks)
	f.run(t, f.last+3)
	_, found := f.trigger(t)
	require.False(t, found)
	for _, id := range f.orders {
		_, found := f.order(t, id)
		require.False(t, found, "an order released without an audit keeps no row")
	}
	require.Zero(t, f.batch(t).RecheckHeldCount)
	require.Zero(t, f.must(t).Level)
}

func TestRecheckLateRegistrationWhileHeld(t *testing.T) {
	f := newRCFixture(t, 5, nil)
	f.held(t)
	require.Equal(t, applied, f.attest(t, f.last, 0xa1, false))
	require.Zero(t, f.must(t).ActiveRechecks)
	require.Len(t, f.with(t, rcOrderHeld), 5)
}

// ---- registered, not handed out -----------------------------------------------------------

// rcReports has the origin's seats, or some of them, report its material.
func (f *rcFixture) panelOfOrigin(t *testing.T) []string {
	t.Helper()
	f.run(t, 15)
	require.Equal(t, applied, f.attest(t, 15, 0xa1, false))
	f.run(t, 16)
	return f.panel(t).PrimaryVerifiers
}

// The seed is H_FIELDS_V1 over the registered fields, in their order.
func TestRecheckSeedFieldOrder(t *testing.T) {
	f := newRCFixture(t, 2, nil)
	seats := f.panelOfOrigin(t)
	f.mustReport(t, f.last, pbUnavailable, seats[0], seats[1])
	row := f.held(t)
	require.NotZero(t, row.H1)
	spec, found := shared.DomainSpecFor(types.V1RecheckSeedDomain)
	require.True(t, found)
	require.Equal(t, []string{"chain_id", "task_id", "trigger_height", "h1", "proposer1", "rand1", "h2", "proposer2", "rand2"}, spec.Fields)
	params, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	require.Greater(t, f.keeper.v1EffectiveDistinctProposers(f.ctx, params), uint32(1))
	hub, ok := f.keeper.v1Hub()
	require.True(t, ok)
	h2 := row.SeedHeight
	proposer2, rand2, valid := f.keeper.v1VerifiedBeacon(f.at(int64(f.last)), hub, h2)
	require.True(t, valid)
	require.NotEqual(t, row.Proposer1, proposer2)
	require.Equal(t, v1SeedHash(types.V1RecheckSeedDomain, []byte(sdkChainID(f.ctx)), f.origin, shared.Uint64BE(row.TriggerHeight),
		shared.Uint64BE(row.H1), []byte(row.Proposer1), row.Rand1, shared.Uint64BE(h2), []byte(proposer2), rand2), row.Seed)
}

// Reports made while an outage is declared say nothing about the Worker.
func TestRecheckReportsDuringAnOutageStartNothing(t *testing.T) {
	f := newRCFixture(t, 3, nil)
	seats := f.panelOfOrigin(t)
	_, err := f.setOutage(f.last, types.MsgSetInfraOutage{Active: true, MaxDurationBlocks: 100, SubmitterAddress: f.builders[0]})
	require.NoError(t, err)
	f.mustReport(t, f.last, pbUnavailable, seats[0], seats[1])
	f.run(t, f.last+3)
	_, found := f.trigger(t)
	require.False(t, found)
	// They do not count after it either: the third seat's report is the first.
	_, err = f.setOutage(f.last, types.MsgSetInfraOutage{SubmitterAddress: f.builders[0]})
	require.NoError(t, err)
	f.run(t, f.last+1)
	f.mustReport(t, f.last, pbUnavailable, seats[2])
	_, found = f.trigger(t)
	require.False(t, found)
}

func TestRecheckNeedsTwoSeats(t *testing.T) {
	f := newRCFixture(t, 5, nil)
	seats := f.panelOfOrigin(t)
	f.mustReport(t, f.last, pbUnavailable, seats[0])
	_, found := f.trigger(t)
	require.False(t, found, "one report starts nothing")
	f.mustReport(t, f.last, pbUnavailable, seats[1])
	row, found := f.trigger(t)
	require.True(t, found)
	require.Equal(t, rcReasonUnreachable, row.Reason)
}

func TestRecheckContentReportIsNoSecondSeat(t *testing.T) {
	f := newRCFixture(t, 5, nil)
	seats := f.panelOfOrigin(t)
	f.mustReport(t, f.last, pbUnavailable, seats[0])
	f.mustReport(t, f.last, pbEvidence, seats[1])
	_, found := f.trigger(t)
	require.False(t, found, "a report on the content does not say that it cannot be had")
}

// One seat gets the material, the others and the reference Verifiers report that
// they do not: there is no verdict, and it counts.
func TestRecheckServingOneSeatCounts(t *testing.T) {
	f := newRCFixture(t, 5, nil)
	seats := f.panelOfOrigin(t)
	require.NoError(t, f.commit(t, seats[2], c3Pass(), f.last))
	f.mustReport(t, f.last, pbUnavailable, seats[0], seats[1])
	reported := false
	f.until(t, "the audit did not end", func() bool {
		if !reported && f.hasPanel(t) {
			for _, reference := range []string{c3Addr(0xe1), c3Addr(0xe2), c3Addr(0xe3)} {
				if reference == seats[0] || reference == seats[1] {
					continue
				}
				if _, _, err := f.pbReport(f.last, reference, pbUnavailable); err == nil {
					reported = true
				}
			}
		}
		return f.meta(t).Conclusion != types.AuditConclusionV1_AUDIT_CONCLUSION_V1_UNSPECIFIED
	})
	require.True(t, reported, "a third Verifier is asked")
	require.Equal(t, matUnavailable, f.meta(t).Conclusion)
	row, found := f.trigger(t)
	require.True(t, found)
	require.True(t, row.AuditOrders)
	require.Equal(t, rcCountReported, row.CountReason)
	require.Equal(t, uint32(20), f.must(t).Level)
}

// Two seats say so and no third Verifier does. The Worker's other orders pass, so
// nothing counts.
func TestRecheckTwoSeatsAloneDoNotCount(t *testing.T) {
	f := newRCFixture(t, 3, nil)
	seats := f.panelOfOrigin(t)
	f.mustReport(t, f.last, pbUnavailable, seats[0], seats[1])
	f.until(t, "the audits did not start", func() bool { return len(f.with(t, rcOrderAuditing)) == 3 })
	require.Equal(t, matUnavailable, f.meta(t).Conclusion)
	row, _ := f.trigger(t)
	require.Equal(t, rcCountNone, row.CountReason)
	for _, id := range f.orders {
		f.passes(t, id, c3Pass())
	}
	f.run(t, f.last+1)
	_, found := f.trigger(t)
	require.False(t, found)
	require.Len(t, f.with(t, rcOrderReleased), 3)
	require.Zero(t, f.must(t).Level)
	require.Zero(t, f.must(t).Remaining)
	require.Zero(t, rcAmount(t, f.batch(t).RecheckRefundedAmount))
}

// Reference reports help to start a recheck only with the switch on, and only next
// to a seat.
func TestRecheckReferenceReportsSwitch(t *testing.T) {
	for _, on := range []uint32{0, 1} {
		v := types.VerificationParamsV1{RecheckCountReferenceReports: on}
		require.Equal(t, on == 1, v1RecheckReports{seats: 1, references: 1}.unreachable(v))
		require.False(t, v1RecheckReports{references: 5}.unreachable(v))
		require.False(t, v1RecheckReports{seats: 1}.unreachable(v))
		require.True(t, v1RecheckReports{seats: 2}.unreachable(v))
	}
}

// ---- what the audits find ----------------------------------------------------------------

func TestRecheckFindsACheat(t *testing.T) {
	f := newRCFixture(t, 3, nil)
	f.until(t, "the audits did not start", func() bool { return len(f.with(t, rcOrderAuditing)) == 3 })
	bad := f.orders[0]
	f.passes(t, bad, c3Result{mean: 200_000, billing: types.BillingCheckVerdictV1_BILLING_CHECK_VERDICT_V1_PASSED, units: anchorOnlyGenerated})
	order, _ := f.order(t, bad)
	require.Equal(t, rcOrderRefunded, order.Status)
	// A confirmed cheat of the period, as the ladder of the hits would confirm it.
	f.cheat(t, bad)

	// Another order passes while the penalty is pending: it goes back to the batch,
	// which waits itself.
	good := f.orders[1]
	f.passes(t, good, c3Pass())
	order, _ = f.order(t, good)
	require.Equal(t, rcOrderReleased, order.Status)
	require.Equal(t, uint32(1), f.batch(t).RecheckHeldCount)
	fund := f.st.c2.securityFund
	f.until(t, "the penalty was not executed", func() bool { return workerBatchForfeited(f.batch(t).Status) })
	require.Zero(t, f.batch(t).RecheckHeldCount)
	require.Greater(t, f.st.c2.securityFund, fund)
	f.until(t, "the orders did not end", func() bool { _, found := f.trigger(t); return !found })
	require.Zero(t, f.st.earnings[f.worker])
	order, _ = f.order(t, f.orders[2])
	require.Equal(t, rcOrderForfeited, order.Status, "its audit ended after the batch was forfeited")
	require.Equal(t, v1WorkerNet, rcAmount(t, f.batch(t).RecheckRefundedAmount), "the user of the order found out is refunded, nobody else")
}

// cheat confirms a cheat of the Worker in the batch's period.
func (f *rcFixture) cheat(t *testing.T, trigger []byte) types.PendingCheatEffectState {
	t.Helper()
	require.NoError(t, f.keeper.v1ConfirmCheat(f.at(int64(f.last)), f.v1Params, f.worker, f.modelID, 0, types.NewTaskKey(trigger), f.last))
	effects := f.pendingEffects(t)
	require.Len(t, effects, 1)
	require.False(t, effects[0].KeepBatch)
	return effects[0]
}

// ---- in time, and false reports -------------------------------------------------------------

func TestRecheckRegisteredInTimeChangesNothing(t *testing.T) {
	for name, reach := range map[string]func(*testing.T, *rcFixture){
		"a block after the upload window": func(t *testing.T, f *rcFixture) { f.triggered(t) },
		"waiting for the seed": func(t *testing.T, f *rcFixture) {
			require.Equal(t, rcSeedWait, f.triggered(t).Status)
			f.run(t, f.last+1)
		},
		"the last block of the late window": func(t *testing.T, f *rcFixture) {
			f.held(t)
			require.Len(t, f.with(t, rcOrderHeld), 5)
			f.run(t, f.lock(t).DueHeight-1)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newRCFixture(t, 5, nil)
			reach(t, f)
			// In the next block, before its end.
			require.Equal(t, applied, f.attest(t, f.last+1, 0xa1, false))
			f.judged(t, f.origin, c3Pass())
			f.requireUntouched(t)
		})
	}
}

// A registration that comes after the orders were picked ends the forced audits, but
// the orders stay held until the audit has its result.
func TestRecheckLateRegistrationReleasesNothing(t *testing.T) {
	f := newRCFixture(t, 5, nil)
	f.held(t)
	require.Equal(t, uint32(1), f.must(t).ActiveRechecks)
	require.Equal(t, applied, f.attest(t, f.last+1, 0xa1, false))
	f.run(t, f.last+10)
	require.Zero(t, f.must(t).ActiveRechecks)
	require.Len(t, f.with(t, rcOrderHeld), 5)
	require.Equal(t, uint32(5), f.batch(t).RecheckHeldCount)
	f.judged(t, f.origin, c3Pass())
	f.requireUntouched(t)
}

// Two seats report falsely and still find the same as the third.
func TestRecheckFalseReportsBeforeAPass(t *testing.T) {
	f := newRCFixture(t, 5, nil)
	seats := f.panelOfOrigin(t)
	f.mustReport(t, f.last, pbUnavailable, seats[0], seats[1])
	f.run(t, f.last+1)
	require.Equal(t, uint32(1), f.must(t).ActiveRechecks)
	f.held(t)
	require.Len(t, f.with(t, rcOrderHeld), 5)
	f.judged(t, f.origin, c3Pass())
	f.requireUntouched(t)
}

// A single report starts no recheck: only the order itself ends without its
// material.
func TestRecheckOneReportAloneEndsWithTheOrder(t *testing.T) {
	f := newRCFixture(t, 5, nil)
	seats := f.panelOfOrigin(t)
	require.NoError(t, f.commit(t, seats[2], c3Pass(), f.last))
	f.mustReport(t, f.last, pbUnavailable, seats[0])
	f.until(t, "the audit did not end", func() bool { return f.meta(t).Conclusion != types.AuditConclusionV1_AUDIT_CONCLUSION_V1_UNSPECIFIED })
	require.Equal(t, matUnavailable, f.meta(t).Conclusion)
	_, found := f.trigger(t)
	require.False(t, found)
	require.Zero(t, f.must(t).Level)
}

// substitute runs until a seat has gone to somebody else and returns who.
func (f *rcFixture) substitute(t *testing.T, seats []string) string {
	t.Helper()
	who := ""
	f.until(t, "no substitute", func() bool {
		for _, occupant := range f.panel(t).SeatOccupants {
			if occupant != "" && !slices.Contains(seats, occupant) {
				who = occupant
				return true
			}
		}
		return false
	})
	return who
}

// A silent seat goes to a substitute, whose report is the second one.
func TestRecheckTheSubstituteOfASilentSeatReports(t *testing.T) {
	f := newRCFixture(t, 5, nil)
	seats := f.panelOfOrigin(t)
	require.NoError(t, f.commit(t, seats[2], c3Pass(), f.last))
	f.mustReport(t, f.last, pbUnavailable, seats[0])
	who := f.substitute(t, seats)
	_, found := f.trigger(t)
	require.False(t, found)
	f.mustReport(t, f.last, pbUnavailable, who)
	_, found = f.trigger(t)
	require.True(t, found)
}

// ---- reference Verifiers ----------------------------------------------------------------------

func TestRecheckReferenceReports(t *testing.T) {
	// spare is the reference Verifier that has no seat.
	spare := func(seats []string) string {
		for _, tag := range []byte{0xe1, 0xe2, 0xe3} {
			if operator := c3Addr(tag); !slices.Contains(seats, operator) {
				return operator
			}
		}
		return ""
	}
	for name, c := range map[string]struct {
		on     uint32
		report func(f *rcFixture, t *testing.T, seats []string)
		want   bool
	}{
		"off: a seat and a reference": {on: 0, report: func(f *rcFixture, t *testing.T, seats []string) {
			f.mustReport(t, f.last, pbUnavailable, seats[0])
			f.mustReport(t, f.last, pbEvidence, seats[2])
			f.toReference(t, types.ReferenceArbReasonV1_REFERENCE_ARB_REASON_V1_WORKER_EVIDENCE_INVALID, f.last)
			f.mustReport(t, f.last+1, pbUnavailable, spare(seats))
		}},
		"off: two references": {on: 0, report: func(f *rcFixture, t *testing.T, seats []string) {
			f.mustReport(t, f.last, pbEvidence, seats[2])
			f.toReference(t, types.ReferenceArbReasonV1_REFERENCE_ARB_REASON_V1_WORKER_EVIDENCE_INVALID, f.last)
			f.mustReport(t, f.last+1, pbUnavailable, spare(seats), seats[0])
		}},
		"on: a seat and a reference": {on: 1, want: true, report: func(f *rcFixture, t *testing.T, seats []string) {
			f.mustReport(t, f.last, pbUnavailable, seats[0])
			f.mustReport(t, f.last, pbEvidence, seats[2])
			f.toReference(t, types.ReferenceArbReasonV1_REFERENCE_ARB_REASON_V1_WORKER_EVIDENCE_INVALID, f.last)
			f.mustReport(t, f.last+1, pbUnavailable, spare(seats))
		}},
		"on: two references": {on: 1, report: func(f *rcFixture, t *testing.T, seats []string) {
			f.mustReport(t, f.last, pbEvidence, seats[2])
			f.toReference(t, types.ReferenceArbReasonV1_REFERENCE_ARB_REASON_V1_WORKER_EVIDENCE_INVALID, f.last)
			f.mustReport(t, f.last+1, pbUnavailable, spare(seats), seats[0])
		}},
		"on: one Verifier twice": {on: 1, report: func(f *rcFixture, t *testing.T, seats []string) {
			f.mustReport(t, f.last, pbUnavailable, seats[0])
			f.mustReport(t, f.last, pbEvidence, seats[2])
			f.toReference(t, types.ReferenceArbReasonV1_REFERENCE_ARB_REASON_V1_WORKER_EVIDENCE_INVALID, f.last)
			f.mustReport(t, f.last+1, pbUnavailable, seats[0])
		}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newRCFixture(t, 2, func(v *types.VerificationParamsV1) { v.RecheckCountReferenceReports = c.on })
			c.report(f, t, f.panelOfOrigin(t))
			_, found := f.trigger(t)
			require.Equal(t, c.want, found)
		})
	}
}

// busy takes n places of every Verifier, or gives them back.
func (f *rcFixture) busy(t *testing.T, n int) {
	t.Helper()
	step := 1
	if n < 0 {
		step, n = -1, -n
	}
	for _, tag := range []byte{0xb1, 0xe1, 0xe2, 0xe3} {
		raw, err := f.keeper.addressCodec.StringToBytes(c3Addr(tag))
		require.NoError(t, err)
		for i := 0; i < n; i++ {
			require.NoError(t, f.keeper.v1AddInflight(f.ctx, raw, step))
		}
	}
}

// newUnseatedFixture has the fixture's own order drawn while no Verifier has a
// place, and its material locked.
func newUnseatedFixture(t *testing.T, n int, change func(*types.VerificationParamsV1)) *rcFixture {
	t.Helper()
	f := newRCFixtureDrawn(t, n, change, func(f *rcFixture, draw func()) {
		places := int(f.v1Params.Verification.DefaultVerifierMaxConcurrent)
		f.busy(t, places)
		draw()
		f.busy(t, -places)
	})
	require.Equal(t, stageAwaitingSeats, f.panel(t).Stage)
	f.toReference(t, types.ReferenceArbReasonV1_REFERENCE_ARB_REASON_V1_NO_INITIAL_PANEL, 13)
	require.Empty(t, f.panelOfOrigin(t))
	require.True(t, f.panel(t).AwaitingReferenceArb)
	return f
}

// The panel had no seat: three different reference Verifiers start a recheck. It
// audits the picked orders, has no new order audited and never counts.
func TestRecheckOfAnOrderWithoutSeats(t *testing.T) {
	f := newUnseatedFixture(t, 3, nil)
	f.ctx = sdk.UnwrapSDKContext(f.ctx).WithEventManager(sdk.NewEventManager())
	f.mustReport(t, f.last, pbUnavailable, c3Addr(0xe1), c3Addr(0xe2))
	_, found := f.trigger(t)
	require.False(t, found, "two are not enough")
	f.mustReport(t, f.last+2, pbUnavailable, c3Addr(0xe3))
	row, found := f.trigger(t)
	require.True(t, found)
	require.Equal(t, rcReasonReference, row.Reason)
	require.False(t, row.MustAuditActive)
	require.Zero(t, f.must(t).ActiveRechecks)

	f.auditing(t, 3)
	row, _ = f.trigger(t)
	require.Equal(t, rcCountNone, row.CountReason)
	require.Zero(t, f.must(t).Level)
	for _, id := range f.orders {
		f.passes(t, id, c3Pass())
	}
	f.settled(t)
	require.Equal(t, 3*v1WorkerNet, f.st.earnings[f.worker])
	require.Zero(t, f.must(t).Level)
	require.Empty(t, f.pendingEffects(t))
	require.Empty(t, f.c3.slashes)
	require.Equal(t, types.AuditConclusionV1_AUDIT_CONCLUSION_V1_MATERIAL_UNAVAILABLE, f.meta(t).Conclusion)
	require.Empty(t, eventsOf(sdk.UnwrapSDKContext(f.ctx), "task.v1.EventRecheckNotStarted"), "it did start")
}

// The event about a recheck that did not start names too few reports as the reason,
// so it is not sent when there are enough of them.
func TestRecheckNotStartedEventNeedsTooFewReports(t *testing.T) {
	f := newUnseatedFixture(t, 3, nil)
	f.mustReport(t, f.last, pbUnavailable, c3Addr(0xe1), c3Addr(0xe2), c3Addr(0xe3))
	meta := f.meta(t)
	meta.Conclusion = types.AuditConclusionV1_AUDIT_CONCLUSION_V1_MATERIAL_UNAVAILABLE
	for required, events := range map[uint32]int{3: 0, 4: 1} {
		params := f.v1Params
		params.Verification.RecheckUnseatedReferenceReports = required
		ctx := sdk.UnwrapSDKContext(f.at(int64(f.last))).WithEventManager(sdk.NewEventManager())
		require.NoError(t, f.keeper.v1RecheckNotStarted(ctx, meta, params))
		require.Len(t, eventsOf(ctx, "task.v1.EventRecheckNotStarted"), events, "%d are required", required)
	}
}

// As many reports of reference Verifiers start nothing when the panel has a seat.
func TestRecheckOfAnOrderWithSeatsNeedsASeat(t *testing.T) {
	f := newRCFixture(t, 3, nil)
	require.NotEmpty(t, f.panelOfOrigin(t))
	for _, tag := range []byte{0xd1, 0xd2, 0xd3} {
		raw, err := f.keeper.addressCodec.StringToBytes(c3Addr(tag))
		require.NoError(t, err)
		const stage = types.V1DataUnavailableStageV1_V1_DATA_UNAVAILABLE_STAGE_V1_REFERENCE
		require.NoError(t, f.keeper.V1PB.DataUnavailable.Set(f.ctx, v1DataUnavailableKey(types.NewTaskKey(f.origin), raw, stage), types.V1DataUnavailableReportState{
			TaskId: f.origin, Reporter: c3Addr(tag), Stage: stage, ReportHeight: f.last,
			Reason: types.DataUnavailableReasonV1_DATA_UNAVAILABLE_REASON_V1_BUILDER_UNAVAILABLE,
		}))
	}
	reports, err := f.keeper.v1CountRecheckReports(f.ctx, types.NewTaskKey(f.origin))
	require.NoError(t, err)
	require.True(t, reports.unseatedUnreachable(f.v1Params.Verification))
	require.NoError(t, f.keeper.v1RecheckReported(f.at(int64(f.last)), types.NewTaskKey(f.origin), f.v1Params, f.last))
	_, found := f.trigger(t)
	require.False(t, found)
}

// One reference Verifier that gets the material after all ends the order with a
// verdict, and everything held is let go unaudited.
func TestRecheckOfAnOrderWithoutSeatsThatIsServed(t *testing.T) {
	f := newUnseatedFixture(t, 3, nil)
	f.mustReport(t, f.last, pbUnavailable, c3Addr(0xe1), c3Addr(0xe2), c3Addr(0xe3))
	_, found := f.trigger(t)
	require.True(t, found)
	f.run(t, f.last+4)
	f.pbReferencePass(t, f.last)
	f.until(t, "the recheck did not end", func() bool { _, found := f.trigger(t); return !found })
	require.Empty(t, f.with(t, rcOrderAuditing))
	require.Empty(t, f.with(t, rcOrderRefunded))
	f.settled(t)
	require.Zero(t, f.must(t).Level)
}

// Reference reports start nothing when the parameter is 0, when one is missing, or
// when the panel has seats. Only the second is reported with an event.
func TestRecheckReferenceReportsThatStartNothing(t *testing.T) {
	const event = "task.v1.EventRecheckNotStarted"
	for name, c := range map[string]struct {
		required uint32
		seats    bool
		left     byte
		who      []byte
		events   int
	}{
		"off":               {who: []byte{0xe1, 0xe2, 0xe3}},
		"two of three":      {required: 3, who: []byte{0xe1, 0xe2}, events: 1},
		"one of three":      {required: 3, who: []byte{0xe1}, events: 1},
		"two in service":    {required: 3, left: 0xe3, who: []byte{0xe1, 0xe2}, events: 1},
		"four are required": {required: 4, who: []byte{0xe1, 0xe2, 0xe3}, events: 1},
		"seats":             {required: 3, seats: true},
	} {
		t.Run(name, func(t *testing.T) {
			fixture := newUnseatedFixture
			if c.seats {
				fixture = newRCFixture
			}
			f := fixture(t, 2, func(v *types.VerificationParamsV1) { v.RecheckUnseatedReferenceReports = c.required })
			f.ctx = sdk.UnwrapSDKContext(f.ctx).WithEventManager(sdk.NewEventManager())
			if c.seats {
				seats := f.panelOfOrigin(t)
				f.mustReport(t, f.last, pbUnavailable, seats[0])
			}
			inService := "3"
			if c.left != 0 {
				inService = "2"
				_, err := f.server.SetReferenceVerifiers(f.at(int64(f.last)), &types.MsgSetReferenceVerifiers{Authority: f.authority, Entries: []types.ReferenceVerifierEntry{{
					OperatorAddress: c3Addr(c.left), ModelIds: [][]byte{f.modelID}, EnvClassIds: []string{c3Env},
				}}})
				require.NoError(t, err)
			}
			for i, tag := range c.who {
				f.mustReport(t, f.last+uint64(i), pbUnavailable, c3Addr(tag))
			}
			f.until(t, "the order did not end", func() bool { return !f.hasPanel(t) })
			require.Equal(t, types.AuditConclusionV1_AUDIT_CONCLUSION_V1_MATERIAL_UNAVAILABLE, f.meta(t).Conclusion)
			_, found := f.trigger(t)
			require.False(t, found)
			events := eventsOf(sdk.UnwrapSDKContext(f.ctx), event)
			require.Len(t, events, c.events)
			if c.events == 1 {
				require.Equal(t, fmt.Sprint(len(c.who)), attribute(t, events[0], "reference_reports"))
				require.Equal(t, fmt.Sprint(c.required), attribute(t, events[0], "required"))
				require.Equal(t, inService, attribute(t, events[0], "in_service"))
			}
		})
	}
}

// ---- counting ---------------------------------------------------------------------------------

// possible is what the Worker reads to decide whether to keep an order's material.
func (f *rcFixture) possible(t *testing.T, id []byte) bool {
	t.Helper()
	res, err := NewQueryServerImpl(f.keeper).V1AuditMaterial(f.at(int64(f.last)), &types.QueryV1AuditMaterialRequest{TaskId: id})
	require.NoError(t, err)
	return res.View.RecheckPossible
}

// The Worker is told to keep the material of an order as long as a recheck can
// ask for it, and no longer.
func TestRecheckPossibleUntilTheOrderIsPaid(t *testing.T) {
	f := newRCFixture(t, 3, nil)
	require.False(t, f.possible(t, f.origin)) // sampled: its own audit says so
	for _, id := range f.orders {
		require.True(t, f.possible(t, id))
	}
	seats := f.panelOfOrigin(t)
	f.mustReport(t, f.last, pbUnavailable, seats[0], seats[1])
	f.held(t)
	for _, id := range f.orders {
		require.True(t, f.possible(t, id))
	}
	f.judged(t, f.origin, c3Pass())
	f.requireUntouched(t) // let go and paid
	for _, id := range f.orders {
		require.False(t, f.possible(t, id))
	}

	off := newRCFixture(t, 1, func(v *types.VerificationParamsV1) {
		v.MaterialLockRule, v.MaterialNoProgressBlocks, v.EscalationExtensionsMax, v.MaterialFaultMinReferences = 0, 0, 0, 0
		v.MustAuditOrders, v.MustAuditOrdersMax, v.MustAuditNetworkMaxOpen, v.MustAuditDecayBlocks = 0, 0, 0, 0
		v.RecheckUnpaidOrders, v.RecheckMaxOrderAgeBlocks, v.RecheckHoldMaxBlocks, v.RecheckUnseatedReferenceReports = 0, 0, 0, 0
	})
	require.False(t, off.possible(t, off.orders[0]))
}

// Orders let go while a penalty of an unpaid batch is pending can be picked again:
// the Worker still needs their material.
func TestRecheckPossibleWhileAPenaltyIsPending(t *testing.T) {
	f := newRCFixture(t, 2, nil)
	seats := f.panelOfOrigin(t)
	f.mustReport(t, f.last, pbUnavailable, seats[0], seats[1])
	f.held(t)
	effect := f.cheat(t, f.orders[0])
	f.judged(t, f.origin, c3Pass())
	f.until(t, "the recheck did not end", func() bool { _, found := f.trigger(t); return !found })
	for _, id := range f.orders {
		_, known := f.order(t, id)
		require.False(t, known)
		require.True(t, f.possible(t, id))
	}
	f.withdraw(t, effect)
	f.settled(t)
	for _, id := range f.orders {
		require.False(t, f.possible(t, id))
	}
}

func (f *rcFixture) withdraw(t *testing.T, effect types.PendingCheatEffectState) {
	t.Helper()
	_, err := f.server.ResolvePendingCheatEffect(f.at(int64(f.last)), &types.MsgResolvePendingCheatEffect{
		EffectIds: []uint64{effect.EffectId}, Action: types.PendingCheatResolutionActionV1_PENDING_CHEAT_RESOLUTION_ACTION_V1_CANCEL,
		Reason: "review", Authority: f.authority,
	})
	require.NoError(t, err)
}

// An order older than recheck_max_order_age_blocks, one received after the draw of
// the order that started the recheck and one settled after the reports are left
// alone; the next to them is not.
func TestRecheckPicksOnlyOrdersWithinTheConditions(t *testing.T) {
	f := newRCFixture(t, 4, nil)
	seats := f.panelOfOrigin(t)
	change := func(id []byte, set func(*types.TaskAuditMetaState)) {
		key := types.NewTaskKey(id)
		meta, err := f.keeper.V1.AuditMeta.Get(f.ctx, key)
		require.NoError(t, err)
		set(&meta)
		require.NoError(t, f.keeper.V1.AuditMeta.Set(f.ctx, key, meta))
	}
	drawn := uint64(0)
	change(f.origin, func(m *types.TaskAuditMetaState) { drawn = m.DrawHeight })
	change(f.orders[0], func(m *types.TaskAuditMetaState) { m.ReceiptHeight = drawn + 1 })
	change(f.orders[1], func(m *types.TaskAuditMetaState) { m.ConclusionHeight = f.last + 1000 })
	f.mustReport(t, f.last, pbUnavailable, seats[0], seats[1])
	f.held(t)
	held := f.with(t, rcOrderHeld)
	require.Len(t, held, 2)
	require.NotContains(t, held, f.orders[0])
	require.NotContains(t, held, f.orders[1])

	// The age, at the limit and one block past it.
	trigger, _ := f.trigger(t)
	params, err := f.keeper.ParamsForTask(f.ctx, types.NewTaskKey(f.orders[2]))
	require.NoError(t, err)
	trigger.TriggerHeight = 10 + params.Verification.RecheckMaxOrderAgeBlocks
	ok, err := f.keeper.v1RecheckQualifies(f.ctx, types.NewTaskKey(f.orders[2]), trigger)
	require.NoError(t, err)
	require.True(t, ok)
	trigger.TriggerHeight++
	ok, err = f.keeper.v1RecheckQualifies(f.ctx, types.NewTaskKey(f.orders[2]), trigger)
	require.NoError(t, err)
	require.False(t, ok)
}

// The audits after two reports alone find that the Worker refuses these orders as
// well: it counts, once for all of them.
func TestRecheckOrdersRefusedAgainCountOnce(t *testing.T) {
	f := newRCFixture(t, 3, nil)
	seats := f.panelOfOrigin(t)
	f.mustReport(t, f.last, pbUnavailable, seats[0], seats[1])
	f.auditing(t, 3)
	require.Zero(t, f.must(t).Level)
	f.until(t, "the recheck did not end", func() bool { _, found := f.trigger(t); return !found })
	require.Len(t, f.with(t, rcOrderRefunded), 3)
	require.Equal(t, uint32(20), f.must(t).Level)
	require.Equal(t, uint32(20), f.must(t).Remaining)
}

// ---- the money ----------------------------------------------------------------------------------

// The rest of the batch is paid while orders are audited; a released one is paid
// afterwards.
func TestRecheckReleaseAfterTheBatchWasPaid(t *testing.T) {
	f := newRCFixture(t, 25, nil)
	f.auditing(t, 20)
	f.settled(t)
	require.Equal(t, uint32(20), f.batch(t).RecheckHeldCount)
	require.Equal(t, 5*v1WorkerNet, f.st.earnings[f.worker])
	require.True(t, f.obligations(t))
	f.passes(t, f.with(t, rcOrderAuditing)[0], c3Pass())
	require.Equal(t, 6*v1WorkerNet, f.st.earnings[f.worker])
	require.Equal(t, 6*v1WorkerNet, rcAmount(t, f.batch(t).PaidAmount))
	require.Equal(t, uint32(19), f.batch(t).RecheckHeldCount)
	f.requireSound(t)
}

// What a paid batch still holds goes to the security fund when a cheat takes the
// batch back, with or without a bond to take it from.
func TestRecheckPaidBatchTakenBack(t *testing.T) {
	for name, bond := range map[string]uint64{"with a bond": 1_000_000, "without a bond": 0} {
		t.Run(name, func(t *testing.T) {
			f := newRCFixture(t, 3, func(v *types.VerificationParamsV1) { v.RecheckUnpaidOrders = 2 })
			f.auditing(t, 2)
			f.settled(t)
			f.st.c2.bonds[f.worker] = bond
			f.bank.fund(hubtypes.ServiceBondModuleName, int64(bond))
			f.total = f.bank.total()
			effect := f.cheat(t, f.origin)
			require.False(t, effect.BatchHoldApplied)
			good := f.with(t, rcOrderAuditing)[0]
			f.passes(t, good, c3Pass())
			order, _ := f.order(t, good)
			require.Equal(t, rcOrderReleaseWait, order.Status)
			f.run(t, effect.ExecuteAtHeight+1)
			require.Empty(t, f.pendingEffects(t))
			batch := f.batch(t)
			require.Zero(t, batch.RecheckHeldCount)
			require.Equal(t, shared.NewAmount(2*v1WorkerNet), batch.ForfeitedAmount)
			f.until(t, "the recheck did not end", func() bool { _, found := f.trigger(t); return !found && len(f.with(t, rcOrderReleaseWait)) == 0 })
			require.Len(t, f.with(t, rcOrderForfeited), 2)
			require.Equal(t, v1WorkerNet, f.st.earnings[f.worker], "nothing is paid after it")
		})
	}
}

// A penalty that is withdrawn lets the orders of a paid batch that waited for it go.
// They do not keep the Worker's bond.
func TestRecheckReleaseAfterAWithdrawnPenalty(t *testing.T) {
	f := newRCFixture(t, 3, func(v *types.VerificationParamsV1) { v.RecheckUnpaidOrders = 2 })
	f.auditing(t, 2)
	f.settled(t)
	effect := f.cheat(t, f.origin)
	for _, id := range f.with(t, rcOrderAuditing) {
		f.passes(t, id, c3Pass())
	}
	waiting := f.with(t, rcOrderReleaseWait)
	require.Len(t, waiting, 2)
	require.Equal(t, uint32(2), f.batch(t).RecheckHeldCount)
	for _, id := range waiting {
		require.False(t, f.possible(t, id))
	}
	// Nor when the order was let go before its own audit began.
	key := types.NewTaskKey(waiting[0])
	meta, err := f.keeper.V1.AuditMeta.Get(f.ctx, key)
	require.NoError(t, err)
	unsampled := meta
	unsampled.Sampled = false
	require.NoError(t, f.keeper.V1.AuditMeta.Set(f.ctx, key, unsampled))
	require.False(t, f.possible(t, waiting[0]))
	require.NoError(t, f.keeper.V1.AuditMeta.Set(f.ctx, key, meta))
	f.until(t, "the recheck did not end", func() bool { _, found := f.trigger(t); return !found })
	open, err := f.keeper.v1WorkerHasRecheck(f.ctx, f.workerKey(t))
	require.NoError(t, err)
	require.False(t, open)
	f.withdraw(t, effect)
	f.run(t, f.last+1)
	require.Len(t, f.with(t, rcOrderReleased), 2)
	require.Equal(t, 3*v1WorkerNet, f.st.earnings[f.worker])
}

// The routing fee of a rechecked order was paid when it settled. A penalty for what
// its recheck found does not pay it again.
func TestRecheckRoutingFeeIsPaidOnce(t *testing.T) {
	f := newRCFixture(t, 1, nil)
	gateway := v1TestAddress(0x6d)
	bad := types.NewTaskKey(f.orders[0])
	budget, err := f.keeper.TaskBudget.Get(f.ctx, bad)
	require.NoError(t, err)
	budget.RoutingFeePayee, budget.RoutingFeeBpsSnapshot, budget.RoutingFeeMax = gateway, 500, shared.NewAmount(1_000_000)
	require.NoError(t, f.keeper.TaskBudget.Set(f.ctx, bad, budget))
	paid, err := f.keeper.V1.AuditMeta.Get(f.ctx, bad)
	require.NoError(t, err)
	paid.ReceiptGrossAmount = shared.NewAmount(1_000_000)
	require.NoError(t, f.keeper.V1.AuditMeta.Set(f.ctx, bad, paid))
	f.auditing(t, 1)
	f.passes(t, bad, c3Result{mean: 200_000, billing: types.BillingCheckVerdictV1_BILLING_CHECK_VERDICT_V1_PASSED, units: anchorOnlyGenerated})
	order, _ := f.order(t, bad)
	require.Equal(t, rcOrderRefunded, order.Status)

	effect := f.cheat(t, bad)
	require.Equal(t, shared.NewAmount(0), effect.UnpaidRoutingFee)
	f.run(t, effect.ExecuteAtHeight+1)
	require.Empty(t, f.pendingEffects(t))
	require.Zero(t, f.bank.balances[gateway])

	// The same order found out in the audit it was drawn for had not paid it.
	meta, err := f.keeper.V1.AuditMeta.Get(f.ctx, bad)
	require.NoError(t, err)
	meta.TriggerKind = types.AuditTriggerKindV1_AUDIT_TRIGGER_KIND_V1_RANDOM_TIER
	require.NoError(t, f.keeper.V1.AuditMeta.Set(f.ctx, bad, meta))
	fee, payee, err := f.keeper.v1UnpaidRoutingFee(f.ctx, bad)
	require.NoError(t, err)
	require.NotZero(t, fee)
	require.Equal(t, gateway, payee)
}

// What asks about rechecks in a transaction costs it nothing.
func TestRecheckQuestionsAreFree(t *testing.T) {
	f := newRCFixture(t, 1, nil)
	meter := storetypes.NewGasMeter(1_000_000)
	ctx := sdk.UnwrapSDKContext(f.ctx).WithGasMeter(meter)
	_, err := f.keeper.v1WorkerHasRecheck(ctx, f.workerKey(t))
	require.NoError(t, err)
	require.NoError(t, f.keeper.v1RecheckEffectResolved(ctx, f.workerKey(t), 0))
	require.Zero(t, meter.GasConsumed())
}

// The report that starts a recheck costs its sender no more than the one before it.
func TestRecheckReportGas(t *testing.T) {
	f := newRCFixture(t, 30, nil)
	seats := f.panelOfOrigin(t)
	var used []uint64
	for _, seat := range seats[:2] {
		ctx := f.ctx
		f.ctx = sdk.UnwrapSDKContext(ctx).WithGasMeter(storetypes.NewGasMeter(10_000_000))
		f.mustReport(t, f.last, pbUnavailable, seat)
		used = append(used, sdk.UnwrapSDKContext(f.ctx).GasMeter().GasConsumed())
		f.ctx = ctx
	}
	_, found := f.trigger(t)
	require.True(t, found)
	require.NotZero(t, used[0])
	require.LessOrEqual(t, used[1], used[0]*13/10)
}

// A refund that cannot be paid out never pays the Worker: it is forfeited.
func TestRecheckRefundThatCannotBePaidOut(t *testing.T) {
	f := newRCFixture(t, 2, nil)
	f.auditing(t, 2)
	f.keeper.SetShieldRefundHook(fullNoteTree{&mockShieldRefundHook{}})
	f.closeSession(t, &types.SessionRefundTargetV1{Kind: types.SessionRefundKindV1_SESSION_REFUND_KIND_V1_SHIELD_NOTE,
		Destination: &types.SessionRefundTargetV1_NoteCommitment{NoteCommitment: bytes32(0x5d)}}, v1TestAddress(0x5c))
	fund := f.st.c2.securityFund
	f.passes(t, f.orders[0], c3Result{mean: 200_000, billing: types.BillingCheckVerdictV1_BILLING_CHECK_VERDICT_V1_PASSED, units: anchorOnlyGenerated})
	order, _ := f.order(t, f.orders[0])
	require.Equal(t, rcOrderForfeited, order.Status)
	f.on(f.orders[0], func() {
		require.Equal(t, types.AuditConclusionV1_AUDIT_CONCLUSION_V1_HARD_REJECT, f.meta(t).Conclusion)
	})
	require.Equal(t, fund+v1WorkerNet, f.st.c2.securityFund)
	require.Equal(t, shared.NewAmount(v1WorkerNet), f.batch(t).ForfeitedAmount)
	require.Zero(t, rcAmount(t, f.batch(t).RecheckRefundedAmount))
	require.Zero(t, f.bank.balances[v1ModuleAddr(shared.ShieldPoolModuleName)])
	f.passes(t, f.orders[1], c3Pass())
	f.settled(t)
	require.Equal(t, v1WorkerNet, f.st.earnings[f.worker])
}

type fullNoteTree struct{ *mockShieldRefundHook }

func (fullNoteTree) ReserveShieldPartialWithdrawSlot(context.Context) error {
	return errors.New("the note tree is full")
}

// A paid batch that still holds earnings is not cleaned up.
func TestRecheckBatchWithHeldEarningsIsKept(t *testing.T) {
	f := newRCFixture(t, 3, func(v *types.VerificationParamsV1) { v.RecheckUnpaidOrders = 2 })
	f.auditing(t, 2)
	f.settled(t)
	key := collections.Join(f.workerKey(t), uint64(0))
	prune := func() bool {
		ctx, _ := sdk.UnwrapSDKContext(f.ctx).CacheContext()
		require.NoError(t, f.keeper.WorkerBatchTaskIndex.Clear(ctx, nil))
		require.NoError(t, f.keeper.V1C2.BatchPruneDue.Set(ctx, collections.Join3(f.last, key.K1(), key.K2())))
		require.NoError(t, f.keeper.v1PruneBatches(ctx, f.last, 16, f.v1Params))
		has, err := f.keeper.WorkerBatch.Has(ctx, key)
		require.NoError(t, err)
		return !has
	}
	require.False(t, prune())
	f.until(t, "the recheck did not end", func() bool { _, found := f.trigger(t); return !found })
	require.Zero(t, f.batch(t).RecheckHeldCount)
	require.True(t, prune())
}

// closeSession closes the session of the fixture's orders.
func (f *rcFixture) closeSession(t *testing.T, target *types.SessionRefundTargetV1, account string) ([]byte, types.StreamState) {
	t.Helper()
	core, err := f.keeper.TaskCore.Get(f.ctx, f.taskKey)
	require.NoError(t, err)
	sessionKey, err := sessionStoreKey(core.SessionId)
	require.NoError(t, err)
	stream, err := f.keeper.ReadStream(f.ctx, sessionKey)
	require.NoError(t, err)
	stream.Status, stream.ClosedHeight = types.SessionStatus_SESSION_STATUS_CLOSED, 13
	stream.Balance, stream.FrozenTotal, stream.OpenPendingCount = shared.NewAmount(0), shared.NewAmount(0), 0
	if target != nil {
		stream.XRefundTarget = &types.StreamState_RefundTarget{RefundTarget: target}
		funder := &types.SessionFunderV1{Kind: types.SessionFunderKindV1_SESSION_FUNDER_KIND_V1_ACCOUNT, AccountAddress: account}
		if target.Kind == types.SessionRefundKindV1_SESSION_REFUND_KIND_V1_SHIELD_NOTE {
			funder = &types.SessionFunderV1{Kind: types.SessionFunderKindV1_SESSION_FUNDER_KIND_V1_SHIELD_POOL}
		}
		stream.XFunder = &types.StreamState_Funder{Funder: funder}
	}
	require.NoError(t, f.keeper.Stream.Remove(f.ctx, sessionKey))
	require.NoError(t, f.keeper.WriteStream(f.ctx, sessionKey, stream))
	return sessionKey, stream
}

// The user's session is closed by the time the order is refunded.
func TestRecheckRefundToAClosedSession(t *testing.T) {
	const amount = uint64(7)
	account := v1TestAddress(0x5c)
	note := bytes32(0x5d)
	for name, target := range map[string]*types.SessionRefundTargetV1{
		"the owner":  nil,
		"an account": {Kind: types.SessionRefundKindV1_SESSION_REFUND_KIND_V1_ACCOUNT, Destination: &types.SessionRefundTargetV1_AccountAddress{AccountAddress: account}},
		"a note":     {Kind: types.SessionRefundKindV1_SESSION_REFUND_KIND_V1_SHIELD_NOTE, Destination: &types.SessionRefundTargetV1_NoteCommitment{NoteCommitment: note}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newRCFixture(t, 1, nil)
			hook := &mockShieldRefundHook{}
			f.keeper.SetShieldRefundHook(hook)
			sessionKey, stream := f.closeSession(t, target, account)
			holding, pool := v1ModuleAddr(shared.TaskChallengeEffectModuleName), v1ModuleAddr(shared.ShieldPoolModuleName)
			before := f.bank.balances[holding]
			require.NoError(t, f.keeper.v1RefundUser(f.ctx, f.taskKey, amount))
			require.Equal(t, before-int64(amount), f.bank.balances[holding])
			require.Equal(t, f.total, f.bank.total())
			after, err := f.keeper.ReadStream(f.ctx, sessionKey)
			require.NoError(t, err)
			require.Equal(t, stream.Balance, after.Balance, "a closed session has no balance to pay into")
			switch name {
			case "a note":
				require.Equal(t, int64(amount), f.bank.balances[pool])
				require.Equal(t, 1, hook.reservedPartial)
				require.Equal(t, []mockShieldRefundCall{{sessionID: stream.SessionId, refundOwnerBinding: note, amount: amount}}, hook.calls)
			case "an account":
				require.Equal(t, int64(amount), f.bank.balances[account])
				require.Empty(t, hook.calls)
			default:
				require.Equal(t, int64(amount), f.bank.balances[stream.OwnerUserAddress])
			}
		})
	}
}

// ---- no seed ----------------------------------------------------------------------------------

// With one proposer making every block there is no seed. The recheck waits for
// recheck_hold_max_blocks, picks nothing, and the batch is paid as if it had not
// started; what the Worker did with the origin still counts.
func TestRecheckWithoutASeedEndsAtTheHoldLimit(t *testing.T) {
	f := newRCFixture(t, 3, nil)
	onlyOne := func(from, to uint64) {
		for height := from; height <= to; height++ {
			f.setBeacon(height, "valcons-a", bytes32(byte(height%251+1)))
		}
	}
	onlyOne(14, 20_000)
	end := f.triggered(t).TriggerHeight + f.v1Params.Verification.RecheckHoldMaxBlocks
	f.until(t, "the origin did not end", func() bool { row, _ := f.trigger(t); return row.OriginClosed })
	f.run(t, f.last+3_000)
	onlyOne(end-50, end+20_000)
	f.last = end - 50 // nothing is due in between
	f.run(t, end-1)
	row, found := f.trigger(t)
	require.True(t, found)
	require.Equal(t, rcSeedWait, row.Status)
	require.True(t, row.AuditOrders)
	batch := f.batch(t)
	require.Equal(t, uint32(1), batch.RecheckSelectingCount)
	require.Equal(t, batchClosing, batch.Status, "not paid while it waits")
	require.Zero(t, f.st.earnings[f.worker])

	f.last = end
	events := f.block(t, end)
	require.True(t, hasEvent(events, "task.v1.EventRecheckSeedWaiting"))
	for _, event := range events {
		if event.Type == "task.v1.EventRecheckSeedWaiting" {
			value, ok := event.GetAttribute("given_up")
			require.True(t, ok)
			require.Equal(t, "true", value.Value)
		}
	}
	require.Zero(t, f.batch(t).RecheckSelectingCount)
	f.settled(t)
	require.Equal(t, 3*v1WorkerNet, f.st.earnings[f.worker])
	_, found = f.trigger(t)
	require.False(t, found)
	for _, id := range f.orders {
		_, found := f.order(t, id)
		require.False(t, found)
	}
	require.Equal(t, uint32(20), f.must(t).Level)

	// A second proposer comes back: nothing starts again.
	for height := f.last + 1; height < f.last+50; height++ {
		f.setBeacon(height, []string{"valcons-a", "valcons-b"}[height%2], bytes32(byte(height%251+1)))
	}
	f.run(t, f.last+40)
	_, found = f.trigger(t)
	require.False(t, found)
}

// ---- limits ----------------------------------------------------------------------------------

func TestRecheckPlacesLimitTheAuditsThatRun(t *testing.T) {
	f := newRCFixture(t, 4, func(v *types.VerificationParamsV1) { v.MustAuditNetworkMaxOpen = 2 })
	f.until(t, "the audits did not start", func() bool { return len(f.with(t, rcOrderAuditing)) == 4 })
	for _, id := range f.orders {
		f.on(id, func() { require.Equal(t, applied, f.attest(t, f.last, 0xa1, false)) })
	}
	require.Len(t, f.with(t, rcOrderQueued), 4)
	f.run(t, f.last+1)
	require.Len(t, f.with(t, rcOrderQueued), 2)
	places, err := f.keeper.v1RecheckPlaces(f.ctx)
	require.NoError(t, err)
	require.Equal(t, uint64(2), places)
	// Nobody audits them: each ends for the Worker, and the next takes its place.
	f.until(t, "the orders did not end", func() bool { return len(f.with(t, rcOrderReleased)) == 4 })
	require.Zero(t, rcAmount(t, f.batch(t).RecheckRefundedAmount))
	places, err = f.keeper.v1RecheckPlaces(f.ctx)
	require.NoError(t, err)
	require.Zero(t, places)
}

func TestMustAuditLevels(t *testing.T) {
	f := newRCFixture(t, 0, nil)
	p := f.v1Params
	count := func(height uint64) types.WorkerMustAuditState {
		require.NoError(t, f.keeper.v1CountMustAudit(f.ctx, f.worker, f.origin2key(), rcCountReported, p, height))
		return f.must(t)
	}
	require.Equal(t, uint32(20), count(100).Level)
	for want, height := uint32(40), uint64(200); want <= 640; want, height = want*2, height+100 {
		require.Equal(t, want, count(height).Level)
	}
	require.Equal(t, uint32(640), count(2_000).Level)

	// Time alone does not bring it down.
	later := 2_000 + p.Verification.MustAuditDecayBlocks
	require.Equal(t, uint32(640), count(later).Level)
	key, row, err := f.keeper.v1MustAudit(f.ctx, f.worker)
	require.NoError(t, err)
	row.Delivered = 640
	require.NoError(t, f.keeper.v1SetMustAudit(f.ctx, key, row))
	require.Equal(t, uint32(640), count(later+10).Level, "nor do the orders alone")
	row = f.must(t)
	row.Delivered = 640
	require.NoError(t, f.keeper.v1SetMustAudit(f.ctx, key, row))
	require.Equal(t, uint32(20), count(later+10+p.Verification.MustAuditDecayBlocks).Level)

	// The draw uses them up one by one, except during a recheck.
	row = f.must(t)
	row.Remaining = 1
	require.NoError(t, f.keeper.v1SetMustAudit(f.ctx, key, row))
	meta := types.TaskAuditMetaState{Worker: f.worker}
	require.NoError(t, f.keeper.v1MustAuditRecheckActive(f.ctx, f.worker, true))
	take := func() bool {
		must, err := f.keeper.v1TakeMustAudit(f.ctx, meta, p)
		require.NoError(t, err)
		return must
	}
	require.True(t, take())
	require.Equal(t, uint32(1), f.must(t).Remaining)
	require.NoError(t, f.keeper.v1MustAuditRecheckActive(f.ctx, f.worker, false))
	require.True(t, take())
	require.False(t, take())
}

// ---- off, and genesis --------------------------------------------------------------------------

func TestRecheckOffWritesNothing(t *testing.T) {
	f := newV1C3Fixture(t)
	refPanel(t, f)
	f.quietBlocks(t, 16, 1_500)
	genesis := types.GenesisState{}
	require.NoError(t, f.keeper.exportV1RecheckGenesis(f.ctx, &genesis))
	require.Nil(t, genesis.Recheck)
	any, err := f.keeper.V1RC.OrderSeq.Iterate(f.ctx, nil)
	require.NoError(t, err)
	defer any.Close()
	require.False(t, any.Valid())
}

// The recheck rows survive an export and import at every step.
func TestRecheckGenesisRoundTrip(t *testing.T) {
	f := newRCFixture(t, 6, func(v *types.VerificationParamsV1) { v.MustAuditNetworkMaxOpen = 2 })
	check := func(step string) {
		t.Helper()
		genesis := types.GenesisState{}
		require.NoError(t, f.keeper.exportV1RecheckGenesis(f.ctx, &genesis), step)
		require.NotNil(t, genesis.Recheck, step)
		require.NoError(t, v1CollectMap(f.ctx, f.keeper.V1.AuditMeta, func(_ types.TaskKey, meta types.TaskAuditMetaState) error {
			genesis.TaskAuditMetas = append(genesis.TaskAuditMetas, meta)
			return nil
		}))
		genesis.WorkerBatches = []types.WorkerBatchState{f.batch(t)}
		want := f.recheckIndexes(t)
		f.clearRecheck(t)
		require.NoError(t, f.keeper.initV1RecheckGenesis(f.ctx, genesis), step)
		require.Equal(t, want, f.recheckIndexes(t), step)
		again := types.GenesisState{}
		require.NoError(t, f.keeper.exportV1RecheckGenesis(f.ctx, &again), step)
		require.Equal(t, genesis.Recheck, again.Recheck, step)

		bad := genesis
		batch := bad.WorkerBatches[0]
		batch.RecheckHeldCount++
		batch.RecheckSelectingCount++
		bad.WorkerBatches = []types.WorkerBatchState{batch}
		require.Error(t, f.keeper.initV1RecheckGenesis(f.ctx, bad), step)
	}
	f.triggered(t)
	check("waiting for the seed")
	f.held(t)
	check("held")
	f.until(t, "the audits did not start", func() bool { return len(f.with(t, rcOrderAuditing)) == 6 })
	check("auditing")
	for _, id := range f.orders {
		f.on(id, func() { require.Equal(t, applied, f.attest(t, f.last, 0xa1, false)) })
	}
	f.run(t, f.last+1)
	check("waiting for a place")
	f.until(t, "the recheck did not end", func() bool { _, found := f.trigger(t); return !found })
	check("ended")
}

func (f *rcFixture) recheckIndexes(t *testing.T) []string {
	t.Helper()
	var out []string
	for i, set := range []collections.KeySet[types.DeadlineIndexKey]{f.keeper.V1RC.SelectQueue, f.keeper.V1RC.CloseQueue, f.keeper.V1RC.OrderDue, f.keeper.V1RC.PlaceQueue} {
		require.NoError(t, set.Walk(f.ctx, nil, func(key types.DeadlineIndexKey) (bool, error) {
			out = append(out, fmt.Sprintf("%d %d %X", i, key.K1(), key.K2()))
			return false, nil
		}))
	}
	require.NoError(t, f.keeper.V1RC.WorkerTrigger.Walk(f.ctx, nil, func(key collections.Pair[types.AddrKey, types.Hash32Key]) (bool, error) {
		out = append(out, fmt.Sprintf("worker %X %X", key.K1(), key.K2()))
		return false, nil
	}))
	require.NoError(t, f.keeper.V1RC.OrderSeq.Walk(f.ctx, nil, func(key collections.Triple[types.AddrKey, uint64, uint64], id []byte) (bool, error) {
		out = append(out, fmt.Sprintf("seq %d %d %X", key.K2(), key.K3(), id))
		return false, nil
	}))
	places, err := f.keeper.v1RecheckPlaces(f.ctx)
	require.NoError(t, err)
	return append(out, fmt.Sprintf("places %d", places))
}

func (f *rcFixture) clearRecheck(t *testing.T) {
	t.Helper()
	s := f.keeper.V1RC
	for _, clear := range []func() error{
		func() error { return s.Trigger.Clear(f.ctx, nil) }, func() error { return s.SelectQueue.Clear(f.ctx, nil) },
		func() error { return s.CloseQueue.Clear(f.ctx, nil) }, func() error { return s.WorkerTrigger.Clear(f.ctx, nil) },
		func() error { return s.Hold.Clear(f.ctx, nil) }, func() error { return s.Order.Clear(f.ctx, nil) },
		func() error { return s.OrderDue.Clear(f.ctx, nil) }, func() error { return s.PlaceQueue.Clear(f.ctx, nil) },
		func() error { return s.Places.Remove(f.ctx) }, func() error { return s.OrderSeq.Clear(f.ctx, nil) },
		func() error { return s.ReleaseWait.Clear(f.ctx, nil) }, func() error { return s.ReleaseCheck.Clear(f.ctx, nil) },
		func() error { return s.MustAudit.Clear(f.ctx, nil) },
	} {
		require.NoError(t, clear())
	}
}
