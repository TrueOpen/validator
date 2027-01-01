package keeper

import (
	"context"
	"testing"

	"cosmossdk.io/collections"
	"github.com/stretchr/testify/require"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// pausingHub keeps the reasons that the module stops a Worker for, as x/hub does.
type pausingHub struct{ *dispatchTestHub }

func (h *pausingHub) SetWorkerDispatchPause(_ context.Context, _ string, reason uint32, paused bool) (uint32, bool, error) {
	old := h.pauseReasons
	h.pauseReasons &^= reason
	if paused {
		h.pauseReasons |= reason
	}
	return h.pauseReasons, old != h.pauseReasons, nil
}

func requirePausedReceipt(t *testing.T, f *dispatchFixture, entry *types.DispatchEntryV1, result *types.BatchItemResultV1) {
	t.Helper()
	require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_REJECTED, result.Status)
	require.Equal(t, types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_WINNER_NOT_ELIGIBLE, result.RejectCode)
	receipt, err := f.keeper.DispatchWinnerIneligible.Get(f.ctx, entry.Accept.DispatchTicketHash)
	require.NoError(t, err)
	require.EqualValues(t, types.DispatchWinnerIneligibleReasonV1_DISPATCH_WINNER_INELIGIBLE_REASON_V1_PAUSED, receipt.Reason)
	require.Empty(t, f.hub.roleFaults, "a stop is no fault of the ticket")
	require.NoError(t, f.keeper.EnsureDispatchInvariant(f.ctx))
}

// A Worker stopped for late audit material is refused by the chain. The Task Builder sent
// the record in time and owes nothing for it.
func TestStopForLateMaterialExcludesCompensation(t *testing.T) {
	f := newDispatchFixtureAtHeight(t, claimLimitsFixtureHeight, func(p *types.TaskParamsV1) { *p = p.WithTimeoutFaultsRecorded() })
	f.keeper.hubKeeper = &pausingHub{f.hub}
	params, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	require.NoError(t, f.keeper.noteLateMaterial(f.ctx, params, types.TaskAuditMetaState{TaskId: make([]byte, 32), Worker: f.worker}, true, claimLimitsFixtureHeight))
	require.Equal(t, hubtypes.WorkerPauseReasonTimeout, f.hub.pauseReasons)
	entry, result := f.recordResult(t, 0)
	requirePausedReceipt(t, f, entry, result)
	requireNotClaimable(t, f, entry, f.claimAfterDeadline(t, entry))
}

// Which stops exclude the ticket, and that it takes the rule for faults of being
// late, except for the stop that the Worker asked for. Without the rule the claim is
// registered as before.
func TestWhichStopsExcludeCompensation(t *testing.T) {
	const late, timeout = hubtypes.WorkerPauseReasonLateSubmission, hubtypes.WorkerPauseReasonTimeout
	for _, tc := range []struct {
		name        string
		reasons     uint32
		rule        bool
		height      uint64
		belowOrder  bool
		waived      uint64
		wantReceipt bool
	}{
		{name: "late submission, rule", reasons: late, rule: true, wantReceipt: true},
		{name: "timeout, rule", reasons: timeout, rule: true, wantReceipt: true},
		{name: "end of a freeze, rule", reasons: hubtypes.WorkerPauseReasonFreezeEnding, rule: true, wantReceipt: true},
		{name: "asked for by the Worker, rule", reasons: hubtypes.WorkerPauseReasonOperator, rule: true, wantReceipt: true},
		{name: "asked for by the Worker without the rule", reasons: hubtypes.WorkerPauseReasonOperator, wantReceipt: true},
		{name: "with another stop", reasons: timeout | hubtypes.WorkerPauseReasonPendingCheat, rule: true, wantReceipt: true},
		{name: "with a bond below the order multiple", reasons: timeout, rule: true, belowOrder: true, wantReceipt: true},
		{name: "no bond of its own", reasons: late, rule: true, waived: 4_000_000, wantReceipt: true},
		{name: "a jail alone", reasons: 4, rule: true},
		{name: "a pending penalty alone", reasons: hubtypes.WorkerPauseReasonPendingCheat, rule: true, height: 1},
		{name: "late submission without the rule", reasons: late, height: 1},
		{name: "timeout without the rule", reasons: timeout, height: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDispatchFixtureAtHeight(t, claimLimitsFixtureHeight, func(p *types.TaskParamsV1) {
				if tc.rule {
					*p = p.WithTimeoutFaultsRecorded()
				}
				p.Dispatch.UnbondingClaimExclusionHeight = tc.height
			})
			f.hub.pauseReasons, f.hub.waivedBond = tc.reasons, tc.waived
			if tc.belowOrder {
				f.hub.quotaTerms.BondOrderValueMultiple = 1
				f.hub.effectiveBonds = map[string]uint64{f.worker: 0}
			}
			entry, result := f.recordResult(t, 0)
			if tc.wantReceipt {
				requirePausedReceipt(t, f, entry, result)
				requireNotClaimable(t, f, entry, f.claimAfterDeadline(t, entry))
				return
			}
			f.requireRefusedWithoutFault(t, entry, result)
			requireClaimed(t, f, entry, f.claimAfterDeadline(t, entry))
		})
	}
}

// A record past its deadline was missed by the Task Builder, whatever stopped the Worker
// since then: the ticket keeps its compensation.
func TestLateRecordOfAStoppedWorkerKeepsTheCompensation(t *testing.T) {
	f := newDispatchFixtureAtHeight(t, claimLimitsFixtureHeight, func(p *types.TaskParamsV1) { *p = p.WithTimeoutFaultsRecorded() })
	entry := f.entry(t, f.signedOrder(t, 0, f.delegateKey), f.hub.builders[0])
	_, deadline := f.i4RecordWindow(t, entry)
	dispatchFixtureHeight(f, deadline+1)
	f.hub.pauseReasons = hubtypes.WorkerPauseReasonTimeout
	response, err := NewMsgServerImpl(f.keeper).RecordDispatch(f.ctx, &types.MsgRecordDispatch{SubmitterAddress: f.hub.builders[0], Entries: []*types.DispatchRecordEntryV1{dispatchEntryItem(entry)}})
	require.NoError(t, err)
	require.Equal(t, types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_RECORD_LATE, response.Results[0].RejectCode)
	require.Empty(t, f.hub.roleFaults)
	requireClaimed(t, f, entry, f.claimAfterDeadline(t, entry))
}

// A record sent before the height the Worker accepted at says nothing about the ticket:
// the stop can be over by then.
func TestEarlyRecordOfAStoppedWorkerExcludesNothing(t *testing.T) {
	f := newDispatchFixtureAtHeight(t, claimLimitsFixtureHeight, func(p *types.TaskParamsV1) {
		*p = p.WithTimeoutFaultsRecorded()
		p.Dispatch.AcceptExpiryBlocks, p.Dispatch.WorkerRecordWindowBlocks = 5, 10
	})
	entry := f.entry(t, f.signedOrder(t, 0, f.delegateKey), f.hub.builders[0])
	start, _ := f.i4RecordWindow(t, entry)
	entry.Accept.AcceptHeight = start + 1
	signDispatchTestMaterial(t, dispatchAcceptMessageName, entry.Accept, f.hub.keys[f.worker], func(signature []byte) { entry.Accept.ServiceSignature = signature })
	record := func() *types.BatchItemResultV1 {
		response, err := NewMsgServerImpl(f.keeper).RecordDispatch(f.ctx, &types.MsgRecordDispatch{SubmitterAddress: f.hub.builders[0], Entries: []*types.DispatchRecordEntryV1{dispatchEntryItem(entry)}})
		require.NoError(t, err)
		return response.Results[0]
	}
	dispatchFixtureHeight(f, start)
	f.hub.pauseReasons = hubtypes.WorkerPauseReasonTimeout
	require.Equal(t, types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_ACCEPT_SIGNATURE_INVALID, record().RejectCode)
	has, err := f.keeper.DispatchWinnerIneligible.Has(f.ctx, entry.Accept.DispatchTicketHash)
	require.NoError(t, err)
	require.False(t, has)
	dispatchFixtureHeight(f, start+1)
	f.hub.pauseReasons = 0
	require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, record().Status)
}

// recordRun records orders of one Session in one batch as a Task Builder sends them: each
// ticket counts on the order before it. The first one is refused for its own signature if
// spoiled. With apart, every order comes in a transaction of its own.
func (f *dispatchFixture) recordRun(t *testing.T, count int, spoiled, apart bool) ([]*types.DispatchEntryV1, []*types.BatchItemResultV1) {
	t.Helper()
	entries := make([]*types.DispatchEntryV1, count)
	items := make([]*types.DispatchRecordEntryV1, count)
	for i := range entries {
		entries[i] = f.entry(t, f.signedOrder(t, uint64(i), f.delegateKey), f.hub.builders[0])
		for _, sticky := range []struct {
			anchor *uint64
			run    *uint32
		}{
			{&entries[i].WinnerTicket.StickyAnchorSequence, &entries[i].WinnerTicket.StickyRunCount},
			{&entries[i].Record.StickyAnchorSequence, &entries[i].Record.StickyRunCount},
		} {
			*sticky.anchor, *sticky.run = 0, uint32(i+1)
		}
		f.resignEntry(t, entries[i])
		items[i] = dispatchEntryItem(entries[i])
	}
	if spoiled {
		entries[0].SignedOrder.UserSignature[3] ^= 1
	}
	batches := [][]*types.DispatchRecordEntryV1{items}
	if apart {
		batches = nil
		for i := range items {
			batches = append(batches, items[i:i+1])
		}
	}
	var results []*types.BatchItemResultV1
	for _, batch := range batches {
		response, err := NewMsgServerImpl(f.keeper).RecordDispatch(f.ctx, &types.MsgRecordDispatch{SubmitterAddress: f.hub.builders[0], Entries: batch})
		require.NoError(t, err)
		results = append(results, response.Results...)
	}
	return entries, results
}

// An order after a refused one of its Session is refused as such, and its Worker is looked
// at all the same: one that is stopped, or unbonding, is owed nothing for that ticket either.
func TestOrdersAfterARefusedOneExcludeCompensationToo(t *testing.T) {
	const (
		paused    = types.DispatchWinnerIneligibleReasonV1_DISPATCH_WINNER_INELIGIBLE_REASON_V1_PAUSED
		unbonding = types.DispatchWinnerIneligibleReasonV1_DISPATCH_WINNER_INELIGIBLE_REASON_V1_UNBONDING
	)
	none := uint64(0)
	for _, tc := range []struct {
		name    string
		rule    bool
		height  uint64
		spoiled bool // the first order is refused for another reason
		change  func(*dispatchFixture)
		want    types.DispatchWinnerIneligibleReasonV1
	}{
		{name: "stopped", rule: true, change: func(f *dispatchFixture) { f.hub.pauseReasons = hubtypes.WorkerPauseReasonTimeout }, want: paused},
		{name: "stopped, the first refused for its signature", rule: true, spoiled: true, change: func(f *dispatchFixture) { f.hub.pauseReasons = hubtypes.WorkerPauseReasonLateSubmission }, want: paused},
		{name: "stopped near the end of a freeze", rule: true, change: func(f *dispatchFixture) { f.hub.pauseReasons = hubtypes.WorkerPauseReasonFreezeEnding }, want: paused},
		{name: "stopped by itself, without a rule", change: func(f *dispatchFixture) { f.hub.pauseReasons = hubtypes.WorkerPauseReasonOperator }, want: paused},
		{name: "unbonding", height: 1, change: func(f *dispatchFixture) {
			f.hub.pauseReasons, f.hub.pendingUnbonding = hubtypes.WorkerPauseReasonUnbonding, 1
		}, want: unbonding},
		{name: "stopped without the rule", change: func(f *dispatchFixture) { f.hub.pauseReasons = hubtypes.WorkerPauseReasonTimeout }},
		{name: "unbonding without the rule", change: func(f *dispatchFixture) {
			f.hub.pauseReasons, f.hub.pendingUnbonding = hubtypes.WorkerPauseReasonUnbonding, 1
		}},
		{name: "a Worker that could take it", rule: true, height: 1, spoiled: true, change: func(*dispatchFixture) {}},
		{name: "a jail alone", rule: true, height: 1, change: func(f *dispatchFixture) { f.hub.pauseReasons = 4 }},
		{name: "a bond too small, which is a fault", rule: true, height: 1, spoiled: true, change: func(f *dispatchFixture) { f.hub.availableBond = &none }},
	} {
		for how, code := range map[string]types.DispatchRejectCodeV1{
			"in one transaction": types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_CONFLICT,
			"each in its own":    types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_STICKY_MISMATCH,
		} {
			t.Run(tc.name+", "+how, func(t *testing.T) {
				f := newDispatchFixtureAtHeight(t, claimLimitsFixtureHeight, func(p *types.TaskParamsV1) {
					if tc.rule {
						*p = p.WithTimeoutFaultsRecorded()
					}
					p.Dispatch.UnbondingClaimExclusionHeight = tc.height
				})
				tc.change(f)
				entries, results := f.recordRun(t, 3, tc.spoiled, how == "each in its own")
				require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_REJECTED, results[0].Status)
				for i := 1; i < len(entries); i++ {
					require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_REJECTED, results[i].Status)
					require.Equal(t, code, results[i].RejectCode)
					receipt, err := f.keeper.DispatchWinnerIneligible.Get(f.ctx, entries[i].Accept.DispatchTicketHash)
					if tc.want == 0 {
						require.ErrorIs(t, err, collections.ErrNotFound)
						continue
					}
					require.NoError(t, err)
					require.EqualValues(t, tc.want, receipt.Reason)
				}
				require.Empty(t, f.hub.roleFaults)
				require.NoError(t, f.keeper.EnsureDispatchInvariant(f.ctx))
				if err := f.claimAfterDeadline(t, entries[1]); tc.want != 0 {
					requireNotClaimable(t, f, entries[1], err)
				} else {
					requireClaimed(t, f, entries[1], err)
				}
			})
		}
	}
}

// The order in between can be taken by another Worker before the next one comes: its ticket
// is then next, and still counts on the refused one.
func TestAnOrderIsLookedAtAfterTheRefusedOneWasReplaced(t *testing.T) {
	f := newDispatchFixtureAtHeight(t, claimLimitsFixtureHeight, func(p *types.TaskParamsV1) { *p = p.WithTimeoutFaultsRecorded() })
	second := f.entry(t, f.signedOrder(t, 1, f.delegateKey), f.hub.builders[0])
	second.WinnerTicket.StickyAnchorSequence, second.WinnerTicket.StickyRunCount = 0, 3
	second.Record.StickyAnchorSequence, second.Record.StickyRunCount = 0, 3
	f.resignEntry(t, second)
	f.record(t, f.entry(t, f.signedOrder(t, 0, f.delegateKey), f.hub.builders[0]))
	f.hub.pauseReasons = hubtypes.WorkerPauseReasonTimeout
	response, err := NewMsgServerImpl(f.keeper).RecordDispatch(f.ctx, &types.MsgRecordDispatch{SubmitterAddress: f.hub.builders[0],
		Entries: []*types.DispatchRecordEntryV1{dispatchEntryItem(second)}})
	require.NoError(t, err)
	require.Equal(t, types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_STICKY_MISMATCH, response.Results[0].RejectCode)
	requireNotClaimable(t, f, second, f.claimAfterDeadline(t, second))
}

// As with a single order, what stopped the Worker after the deadline excludes nothing.
func TestLateOrdersAfterARefusedOneKeepTheCompensation(t *testing.T) {
	f := newDispatchFixtureAtHeight(t, claimLimitsFixtureHeight, func(p *types.TaskParamsV1) { *p = p.WithTimeoutFaultsRecorded() })
	first := f.entry(t, f.signedOrder(t, 0, f.delegateKey), f.hub.builders[0])
	second := f.entry(t, f.signedOrder(t, 1, f.delegateKey), f.hub.builders[0])
	_, deadline := f.i4RecordWindow(t, second)
	dispatchFixtureHeight(f, deadline+1)
	f.hub.pauseReasons = hubtypes.WorkerPauseReasonTimeout
	response, err := NewMsgServerImpl(f.keeper).RecordDispatch(f.ctx, &types.MsgRecordDispatch{SubmitterAddress: f.hub.builders[0],
		Entries: []*types.DispatchRecordEntryV1{dispatchEntryItem(first), dispatchEntryItem(second)}})
	require.NoError(t, err)
	require.Equal(t, types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_CONFLICT, response.Results[1].RejectCode)
	requireClaimed(t, f, second, f.claimAfterDeadline(t, second))
}
