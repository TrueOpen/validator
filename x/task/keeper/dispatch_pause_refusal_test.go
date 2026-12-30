package keeper

import (
	"context"
	"testing"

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
