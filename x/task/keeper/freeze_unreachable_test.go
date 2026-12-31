package keeper

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/task/types"
)

// Material that was registered in time and that the seats report they cannot have: the
// recheck comes first, and the Worker is frozen for what it finds.

// unreachable registers the material of the origin and has two seats report it.
func (f *rcFixture) unreachable(t *testing.T) {
	t.Helper()
	seats := f.panelOfOrigin(t)
	f.mustReport(t, f.last, pbUnavailable, seats[0], seats[1])
	row, found := f.trigger(t)
	require.True(t, found)
	require.Equal(t, rcReasonUnreachable, row.Reason)
}

// What the recheck did not pick is paid while it goes on, what it picked is held, and the
// user of the first order is refunded. Orders that are in order leave no trace.
func TestUnreachableMaterialFreezesNothingByItself(t *testing.T) {
	f := newFreezeFixture(t, 3, func(v *types.VerificationParamsV1) { v.RecheckUnpaidOrders = 1 })
	hub := f.serve(t)
	f.unreachable(t)
	require.Empty(t, f.causes(t))
	f.held(t)
	picked := f.with(t, rcOrderHeld)
	require.Len(t, picked, 1)
	f.auditing(t, 1)
	require.Equal(t, matUnavailable, f.meta(t).Conclusion)
	require.Equal(t, payRefunded, f.pay(t, f.origin))
	f.settled(t)
	require.Equal(t, 2*v1WorkerNet, f.st.earnings[f.worker])
	require.Equal(t, payRecheckHeld, f.pay(t, picked[0]))
	f.requireFreezeRoundTrip(t, "the recheck audits")

	for _, leaves := range []bool{false, true} {
		reason, err := f.keeper.WorkerExitBlocked(f.ctx, f.worker, leaves)
		require.NoError(t, err)
		require.Equal(t, "other orders of it are audited for missing material", reason)
	}
	_, _, err := f.setPause(hub, f.worker, true)
	require.ErrorContains(t, err, "other orders of it are audited for missing material")

	f.passes(t, picked[0], c3Pass())
	f.recheckGone(t)
	_, frozen := f.freeze(t)
	require.False(t, frozen)
	f.until(t, "the order was not paid", func() bool { return f.st.earnings[f.worker] == 3*v1WorkerNet })
	reason, err := f.keeper.WorkerExitBlocked(f.ctx, f.worker, false)
	require.NoError(t, err)
	require.Empty(t, reason)
}

// The first picked order without its material freezes the Worker, and the orders that are
// in order do not clear it.
func TestUnreachableMaterialFreezesAtTheSecondOrder(t *testing.T) {
	f := newFreezeFixture(t, 3, nil)
	f.unreachable(t)
	f.auditing(t, 3)
	f.passes(t, f.orders[0], c3Pass())
	require.Empty(t, f.causes(t))
	f.until(t, "nothing froze the Worker", func() bool { _, frozen := f.freeze(t); return frozen })
	freeze, _ := f.freeze(t)
	require.Len(t, freeze.Causes, 1)
	require.Equal(t, freezeMaterial, freeze.Causes[0].Kind)
	require.Equal(t, f.origin, freeze.Causes[0].TaskId)
	require.True(t, freeze.Causes[0].AwaitsRecheck)
	f.requireFreezeRoundTrip(t, "frozen by the recheck")
	f.recheckGone(t)
	f.run(t, f.last+3)
	require.Equal(t, causeCount{freezeMaterial: 1}, f.causes(t))
	f.requireFreezeRoundTrip(t, "after the recheck")
	out, err := f.dismiss(t, freezeMaterial, f.origin, nil)
	require.NoError(t, err)
	require.True(t, out.Unfrozen)
}

// A dismissed cause does not come back with the next order of the same recheck.
func TestUnreachableMaterialDismissedOnce(t *testing.T) {
	f := newFreezeFixture(t, 3, nil)
	f.unreachable(t)
	f.auditing(t, 3)
	f.on(f.orders[0], func() { require.Equal(t, applied, f.attest(t, f.last, 0xa1, false)) })
	f.until(t, "nothing froze the Worker", func() bool { _, frozen := f.freeze(t); return frozen })
	_, err := f.dismiss(t, freezeMaterial, f.origin, nil)
	require.NoError(t, err)
	f.recheckGone(t)
	require.Empty(t, f.causes(t))
}

// A hard reject freezes for itself.
func TestUnreachableMaterialAndAHardReject(t *testing.T) {
	f := newFreezeFixture(t, 1, nil)
	f.unreachable(t)
	f.auditing(t, 1)
	f.passes(t, f.orders[0], c3Result{mean: 200_000, billing: types.BillingCheckVerdictV1_BILLING_CHECK_VERDICT_V1_PASSED, units: anchorOnlyGenerated})
	f.recheckGone(t)
	require.Equal(t, causeCount{freezeHardReject: 1}, f.causes(t))
}

// Nothing is held against the Worker when no order was audited.
func TestUnreachableMaterialWithNothingAudited(t *testing.T) {
	f := newFreezeFixture(t, 0, nil)
	f.unreachable(t)
	f.until(t, "the audit did not end", func() bool { return f.meta(t).Conclusion == matUnavailable })
	f.recheckGone(t)
	_, frozen := f.freeze(t)
	require.False(t, frozen)
	require.Equal(t, payRefunded, f.pay(t, f.origin))
}

// The result of an order counts for every recheck that picked it.
func TestUnreachableMaterialOfASharedOrder(t *testing.T) {
	f := newFreezeFixture(t, 1, nil)
	f.unreachable(t)
	f.held(t)
	second := f.secondRecheck(t)
	require.Equal(t, causeCount{freezeMaterial: 1}, f.causes(t), "nothing was registered for the second")
	f.auditing(t, 1)
	f.endSecondOrigin(t, second)
	f.recheckGone(t)
	require.Equal(t, causeCount{freezeMaterial: 2}, f.causes(t))
}

// An order whose material is then not registered freezes the Worker at that time, once,
// and a report does not take that back.
func TestUnreachableMaterialThatIsNotRegistered(t *testing.T) {
	f := newFreezeFixture(t, 3, nil)
	f.unreachable(t)
	for _, reason := range []types.RecheckReasonV1{rcReasonNotRegistered, rcReasonNotRegistered, rcReasonUnreachable} {
		require.NoError(t, f.keeper.v1RecheckTrigger(f.at(int64(f.last)), f.origin2key(), reason, f.last))
		require.Equal(t, causeCount{freezeMaterial: 1}, f.causes(t))
		row, _ := f.trigger(t)
		require.Equal(t, rcReasonNotRegistered, row.Reason)
		require.Equal(t, uint32(1), f.must(t).ActiveRechecks)
	}
	require.NoError(t, f.keeper.v1RecheckMaterialLocked(f.at(int64(f.last)), f.origin2key()))
	require.Zero(t, f.must(t).ActiveRechecks)
	require.NoError(t, f.keeper.v1RecheckTrigger(f.at(int64(f.last)), f.origin2key(), rcReasonUnreachable, f.last))
	row, _ := f.trigger(t)
	require.Equal(t, rcReasonNotRegistered, row.Reason)
	require.Equal(t, uint32(1), f.must(t).ActiveRechecks)
}

func TestUnreachableMaterialAtTheUpgrade(t *testing.T) {
	f := newUpgradeFixture(t, 3, nil)
	f.unreachable(t)
	f.held(t)
	f.upgrade(t)
	require.Empty(t, f.causes(t))
	require.Equal(t, payRecheckHeld, f.pay(t, f.orders[0]))
	f.auditing(t, 3)
	f.passes(t, f.orders[0], c3Pass())
	f.recheckGone(t)
	require.Equal(t, causeCount{freezeMaterial: 1}, f.causes(t))
}

// endsReported registers the material of a picked order and has some of its seats report
// it, during an outage if so. No verdict is reached.
func (f *rcFixture) endsReported(t *testing.T, id []byte, reports int, outage bool) {
	t.Helper()
	f.on(id, func() {
		require.Equal(t, applied, f.attest(t, f.last, 0xa1, false))
		f.until(t, "no panel", func() bool { return f.hasPanel(t) && len(f.panel(t).PrimaryVerifiers) != 0 })
		seats := f.panel(t).PrimaryVerifiers
		f.run(t, f.last+1)
		require.NoError(t, f.commit(t, seats[2], c3Pass(), f.last))
		if outage {
			_, err := f.setOutage(f.last, types.MsgSetInfraOutage{Active: true, MaxDurationBlocks: 100, SubmitterAddress: f.builders[0]})
			require.NoError(t, err)
		}
		f.mustReport(t, f.last, pbUnavailable, seats[:reports]...)
		if outage {
			f.run(t, f.last+3)
			_, err := f.setOutage(f.last, types.MsgSetInfraOutage{SubmitterAddress: f.builders[0]})
			require.NoError(t, err)
		}
		f.until(t, "the audit did not end", func() bool {
			return f.meta(t).Conclusion != types.AuditConclusionV1_AUDIT_CONCLUSION_V1_UNSPECIFIED
		})
		require.Equal(t, matUnavailable, f.meta(t).Conclusion)
		require.Equal(t, whyUnreachable, f.meta(t).UnavailableReason)
	})
}

// A single seat cannot have a Worker frozen, nor can reports made during an outage,
// whichever way the result of the picked order reaches the recheck. It takes what counts
// for the forced audits.
func TestUnreachableMaterialTakesTwoSeats(t *testing.T) {
	for name, tc := range map[string]struct {
		reports int
		outage  bool
		freezes bool
	}{
		"one seat":               {reports: 1},
		"two seats in an outage": {reports: 2, outage: true},
		"two seats":              {reports: 2, freezes: true},
	} {
		check := func(t *testing.T, f *rcFixture, rechecks int) {
			t.Helper()
			want := causeCount{}
			if tc.freezes {
				want[freezeMaterial] = rechecks
			}
			require.Equal(t, want, f.causes(t))
			require.Empty(t, allValues(t, f, f.keeper.V1RC.Trigger))
		}
		origin := func(t *testing.T, f *rcFixture) types.TaskKey {
			key := f.secondRecheckFor(t, rcReasonUnreachable)
			for _, tag := range []byte{0xb1, 0xb2} {
				require.NoError(t, f.keeper.v1SetDataUnavailableReport(f.ctx, types.V1DataUnavailableReportState{
					TaskId: key[:], Reporter: c3Addr(tag), Reason: pbUnavailable, ReportHeight: f.last,
					Stage: types.V1DataUnavailableStageV1_V1_DATA_UNAVAILABLE_STAGE_V1_PANEL,
				}))
			}
			return key
		}
		end := func(t *testing.T, f *rcFixture, key types.TaskKey) {
			f.endSecondOriginFor(t, key, whyUnreachable)
			for _, tag := range []byte{0xb1, 0xb2} {
				raw, err := f.keeper.v1C3AddrKey("reporter", c3Addr(tag))
				require.NoError(t, err)
				require.NoError(t, f.keeper.V1PB.DataUnavailable.Remove(f.ctx, v1DataUnavailableKey(key, raw, types.V1DataUnavailableStageV1_V1_DATA_UNAVAILABLE_STAGE_V1_PANEL)))
			}
		}
		t.Run(name+", the recheck audits it", func(t *testing.T) {
			f := newFreezeFixture(t, 1, nil)
			f.unreachable(t)
			f.auditing(t, 1)
			f.endsReported(t, f.orders[0], tc.reports, tc.outage)
			f.run(t, f.last+1)
			check(t, f, 1)
		})
		t.Run(name+", another recheck waits for it", func(t *testing.T) {
			f := newFreezeFixture(t, 1, nil)
			f.unreachable(t)
			f.held(t)
			second := origin(t, f)
			f.auditing(t, 1)
			end(t, f, second)
			require.Equal(t, 1, f.waiting(t))
			f.endsReported(t, f.orders[0], tc.reports, tc.outage)
			f.run(t, f.last+1)
			check(t, f, 2)
		})
		// The recheck that audited it has frozen the Worker by then, and is not cleared.
		t.Run(name+", another recheck comes to it later", func(t *testing.T) {
			f := newFreezeFixture(t, 1, nil)
			f.unreachable(t)
			f.held(t)
			second := origin(t, f)
			f.auditing(t, 1)
			f.endsReported(t, f.orders[0], tc.reports, tc.outage)
			f.run(t, f.last+1)
			f.requireFreezeRoundTrip(t, "one recheck left")
			end(t, f, second)
			f.run(t, f.last+1)
			check(t, f, 1)
		})
	}
}
