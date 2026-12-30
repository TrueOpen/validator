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

// requireRefusedWithReceipt asserts that an order is refused with a receipt of the given
// reason, which leaves its ticket out of compensation.
func (f *dispatchFixture) requireRefusedWithReceipt(t *testing.T, entry *types.DispatchEntryV1, result *types.BatchItemResultV1, reason types.DispatchWinnerIneligibleReasonV1) {
	t.Helper()
	require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_REJECTED, result.Status)
	require.Equal(t, types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_WINNER_NOT_ELIGIBLE, result.RejectCode)
	stored, err := f.keeper.DispatchWinnerIneligible.Get(f.ctx, entry.Accept.DispatchTicketHash)
	require.NoError(t, err)
	row, err := f.keeper.ProjectDispatchWinnerIneligibleStore(stored)
	require.NoError(t, err)
	require.Equal(t, reason, row.Reason)
	excluded, _, err := f.keeper.dispatchClaimExcluded(f.ctx, entry.Record.TaskId, entry.Accept.DispatchTicketHash)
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
	require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, response.Results[0].Status, response.Results[0].RejectCode)
	f.requireRefusedWithReceipt(t, entries[1], response.Results[1], types.DispatchWinnerIneligibleReasonV1_DISPATCH_WINNER_INELIGIBLE_REASON_V1_UNSTAKED_INFLIGHT_FULL)
	require.Empty(t, f.hub.roleFaults)
	require.Empty(t, f.hub.ineligibleCounts)
}

// On a chain that waives the bond, a Worker whose open orders alone use up what the
// chain credits it with is refused without a fault. Without a waived bond, and for a bond
// that would not cover the order with nothing reserved, the refusal stays a fault.
func TestWinnerWhoseBondIsUsedUpByOpenOrders(t *testing.T) {
	const (
		short     = types.DispatchWinnerIneligibleReasonV1_DISPATCH_WINNER_INELIGIBLE_REASON_V1_BOND_INSUFFICIENT
		liability = types.DispatchWinnerIneligibleReasonV1_DISPATCH_WINNER_INELIGIBLE_REASON_V1_LIABILITY_INSUFFICIENT
	)
	for name, tc := range map[string]struct {
		waived, effective, perDuty uint64
		inflight                   uint32
		status                     hubtypes.ServiceBondStatus
		reason                     types.DispatchWinnerIneligibleReasonV1
		fault                      bool
	}{
		"waived, less than one reservation left": {waived: 4_000_000, effective: 4_000_000, perDuty: 1_500_000, inflight: 2, reason: liability},
		"waived, less than the minimum left":     {waived: 4_000_000, effective: 4_000_000, perDuty: 1_250_000, inflight: 3, reason: short},
		"waived, nothing left":                   {waived: 4_000_000, effective: 4_000_000, perDuty: 1_000_000, inflight: 4, reason: short},
		"waived, bond itself below the minimum":  {waived: 900_000, effective: 900_000, perDuty: 30_000, inflight: 1, reason: short, fault: true},
		"waived, bond itself below the duty":     {waived: 1_200_000, effective: 1_200_000, perDuty: 1_500_000, reason: liability, fault: true},
		"waived, unbonding":                      {waived: 4_000_000, effective: 4_000_000, perDuty: 1_500_000, inflight: 2, status: hubtypes.ServiceBondStatusUnbonding, reason: types.DispatchWinnerIneligibleReasonV1_DISPATCH_WINNER_INELIGIBLE_REASON_V1_UNBONDING, fault: true},
		"real bond, less than one reservation":   {effective: 4_000_000, perDuty: 1_500_000, inflight: 2, reason: liability, fault: true},
		"real bond, less than the minimum":       {effective: 4_000_000, perDuty: 1_250_000, inflight: 3, reason: short, fault: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newDispatchFixture(t)
			f.hub.waivedBond, f.hub.bondStatus = tc.waived, tc.status
			f.hub.effectiveBonds, f.hub.availableBond = map[string]uint64{f.worker: tc.effective}, &tc.effective
			f.hub.reservePerDuty, f.hub.inflight = tc.perDuty, tc.inflight
			entry, result := f.recordResult(t, 0)
			f.requireRefusedWithReceipt(t, entry, result, tc.reason)
			want := 0
			if tc.fault {
				want = 1
			}
			require.Len(t, f.hub.roleFaults, want)
			require.Len(t, f.hub.ineligibleCounts, want)
		})
	}
}
