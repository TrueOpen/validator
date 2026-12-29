package keeper

import (
	"testing"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
	"github.com/stretchr/testify/require"
)

// recordTwo records two consecutive orders of the fixture's Worker in one batch, their
// only round in the given pass.
func (f *dispatchFixture) recordTwo(t *testing.T, pass uint32) ([]*types.DispatchEntryV1, *types.MsgRecordDispatchResponse, error) {
	t.Helper()
	entries := []*types.DispatchEntryV1{
		f.entry(t, f.signedOrder(t, 0, f.delegateKey), f.hub.builders[0]),
		f.entry(t, f.signedOrder(t, 1, f.delegateKey), f.hub.builders[0]),
	}
	for _, entry := range entries {
		entry.Record.Rounds[0].Pass = pass
		f.resignEntry(t, entry)
	}
	response, err := NewMsgServerImpl(f.keeper).RecordDispatch(f.ctx, &types.MsgRecordDispatch{SubmitterAddress: f.hub.builders[0],
		Entries: []*types.DispatchRecordEntryV1{dispatchEntryItem(entries[0]), dispatchEntryItem(entries[1])}})
	return entries, response, err
}

// requireSecondRefused asserts that the first order of a batch is recorded and the
// second is refused with a receipt of the given reason.
func (f *dispatchFixture) requireSecondRefused(t *testing.T, entries []*types.DispatchEntryV1, response *types.MsgRecordDispatchResponse, reason types.DispatchWinnerIneligibleReasonV1) {
	t.Helper()
	require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, response.Results[0].Status, response.Results[0].RejectCode)
	require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_REJECTED, response.Results[1].Status)
	require.Equal(t, types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_WINNER_NOT_ELIGIBLE, response.Results[1].RejectCode)
	stored, err := f.keeper.DispatchWinnerIneligible.Get(f.ctx, entries[1].Accept.DispatchTicketHash)
	require.NoError(t, err)
	row, err := f.keeper.ProjectDispatchWinnerIneligibleStore(stored)
	require.NoError(t, err)
	require.Equal(t, reason, row.Reason)
	excluded, _, err := f.keeper.dispatchClaimExcluded(f.ctx, entries[1].Record.TaskId, entries[1].Accept.DispatchTicketHash)
	require.NoError(t, err)
	require.True(t, excluded, "the Task Builder owes nothing for the refused ticket")
}

// A Worker without a bond that reaches the in-flight cap is refused that order only:
// the rest of the batch is recorded, and the refusal is no fault of the Worker.
func TestWinnerAtTheUnstakedCapIsRefusedAlone(t *testing.T) {
	f := newDispatchFixture(t)
	f.hub.pool.WeightRuleVersion, f.hub.pool.StakelessAdmission = hubtypes.WeightRuleVersionV2, true
	facts := f.hub.member.WeightInputs
	facts.ActiveBond, facts.AvailableBond, facts.Staked = shared.NewAmount(0), shared.NewAmount(0), false
	facts.WorkerPenaltyFactorPpm, facts.Profiles[0].WorkerPerformancePpm = 1_000_000, 1_000_000
	f.hub.effectiveBonds = map[string]uint64{f.worker: 0}
	f.hub.unstakedCap, f.hub.inflight = 300, 299
	entries, response, err := f.recordTwo(t, dispatchPassUnbonded)
	require.NoError(t, err)
	f.requireSecondRefused(t, entries, response, types.DispatchWinnerIneligibleReasonV1_DISPATCH_WINNER_INELIGIBLE_REASON_V1_UNSTAKED_INFLIGHT_FULL)
	require.Empty(t, f.hub.roleFaults)
	require.Empty(t, f.hub.ineligibleCounts)
}
