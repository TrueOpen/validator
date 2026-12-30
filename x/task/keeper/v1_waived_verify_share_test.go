package keeper

import (
	"testing"

	"cosmossdk.io/collections"
	"github.com/stretchr/testify/require"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// How the first audit of an order can end, and what its user pays: the Worker's part
// W and the verification fee V, or nothing.
func TestVerifyFeeByTheEndOfTheFirstAudit(t *testing.T) {
	for name, tc := range map[string]struct {
		conclusion types.AuditConclusionV1
		reason     types.V1MaterialUnavailableReasonV1
		worker     bool
		fee        bool
	}{
		"not drawn":            {types.AuditConclusionV1_AUDIT_CONCLUSION_V1_UNSELECTED_PASS, 0, true, true},
		"passed":               {types.AuditConclusionV1_AUDIT_CONCLUSION_V1_PASS, 0, true, true},
		"unverified":           {types.AuditConclusionV1_AUDIT_CONCLUSION_V1_UNVERIFIED_TIMEOUT, 0, true, false},
		"gray":                 {types.AuditConclusionV1_AUDIT_CONCLUSION_V1_GRAY, 0, false, false},
		"rejected":             {types.AuditConclusionV1_AUDIT_CONCLUSION_V1_HARD_REJECT, 0, false, false},
		"material unavailable": {types.AuditConclusionV1_AUDIT_CONCLUSION_V1_MATERIAL_UNAVAILABLE, types.V1MaterialUnavailableReasonV1_V1_MATERIAL_UNAVAILABLE_REASON_V1_NOT_REGISTERED, false, false},
	} {
		t.Run("fee rule 3/"+name, func(t *testing.T) {
			f := newV1FixtureUndispatched(t, false)
			settlement := f.endFirstAudit(t, tc.conclusion, tc.reason)
			paid := v1Reserved - mustAmount(settlement.RefundAmount)
			want := uint64(0)
			if tc.worker {
				want += v1Gross + v1RoutingFee + v1ModelRevenue
			}
			if tc.fee {
				want += v1VerifyShare
			}
			require.Equal(t, want, paid)
			f.requireVerifyFee(t, settlement, tc.fee, tc.worker && !tc.fee, v1VerifyShare)
		})
		t.Run("fee rule 5/"+name, func(t *testing.T) {
			f, _ := newFeeRule5Fixture(t, 10_000_000_000, 0)
			reserved := f.balances().escrow
			settlement := f.endFirstAudit(t, tc.conclusion, tc.reason)
			paid := uint64(reserved) - mustAmount(settlement.RefundAmount)
			const compute, fee = uint64(100_000), uint64(2_000)
			want := uint64(0)
			if tc.worker {
				want += compute - fee + compute*2_100/10_000
			}
			if tc.fee {
				want += fee
			}
			require.Equal(t, want, paid)
			f.requireVerifyFee(t, settlement, tc.fee, tc.worker && !tc.fee, fee)
			breakdown, err := (&queryServer{k: f.keeper}).TaskFeeBreakdown(f.ctx, &types.QueryTaskFeeBreakdownRequest{TaskId: f.taskID})
			require.NoError(t, err)
			require.Equal(t, settlement.VerifyPoolAmount, breakdown.VerifyAmount)
		})
	}
}

// endFirstAudit settles the fixture's order with the conclusion and checks where the
// money went.
func (f *v1Fixture) endFirstAudit(t *testing.T, conclusion types.AuditConclusionV1, reason types.V1MaterialUnavailableReasonV1) types.TaskSettlementState {
	t.Helper()
	before := f.balances()
	if conclusion == types.AuditConclusionV1_AUDIT_CONCLUSION_V1_UNSELECTED_PASS {
		f.settleUnselected(t)
	} else {
		drawn := f.sampleFor(t, v1TriggerFirstOrder)
		require.NoError(t, f.conclude(t, drawn+50, V1AuditOutcome{Conclusion: conclusion, UnavailableReason: reason}))
	}
	settlement, err := f.keeper.ReadTaskSettlement(f.ctx, f.taskKey)
	require.NoError(t, err)
	balance, frozen := f.sessionBalance(t)
	require.Zero(t, frozen)
	require.Equal(t, settlement.RefundAmount, shared.NewAmount(balance))
	after := f.balances()
	received := (after.held - before.held) + (after.pool - before.pool) + (after.treasury - before.treasury) +
		(after.rewards - before.rewards) + f.bank.module(types.ValidatorCashPoolModuleName)
	require.Equal(t, before.escrow, int64(balance)+received, "what the user paid and got back is what was reserved")
	f.requireConserved(t)
	return settlement
}

func (f *v1Fixture) requireVerifyFee(t *testing.T, settlement types.TaskSettlementState, charged, waived bool, fee uint64) {
	t.Helper()
	require.NoError(t, types.ValidateTaskSettlementFeeRule(settlement))
	_, err := f.keeper.reconstructSettlementPlan(f.ctx, settlement)
	require.NoError(t, err, "the plan is rebuilt from the row and matches its hash")
	got, err := types.SettledVerifyFee(settlement)
	require.NoError(t, err)
	want := map[bool]uint64{true: fee}
	require.Equal(t, want[charged], got)
	require.Equal(t, shared.NewAmount(want[waived]), settlement.WaivedVerifyShare)

	both := settlement
	if waived {
		both.UnpaidSeatTotal, both.VerifyPoolAmount = shared.NewAmount(1), shared.NewAmount(1)
		require.Error(t, types.ValidateTaskSettlementFeeRule(both), "waived and charged")
	}
}

// The seats of an unverified order are paid by the pool alone: nothing of what they
// cost is covered by the user.
func TestAnUnverifiedOrderCoversNothingOfItsAudit(t *testing.T) {
	for conclusion, subsidy := range map[types.AuditConclusionV1]uint64{
		types.AuditConclusionV1_AUDIT_CONCLUSION_V1_PASS:               v1Seats*v1SeatGross - v1VerifyShare,
		types.AuditConclusionV1_AUDIT_CONCLUSION_V1_UNVERIFIED_TIMEOUT: v1Seats * v1SeatGross,
	} {
		f := newV1FixtureUndispatched(t, false)
		drawn := f.sampleFor(t, v1TriggerFirstOrder)
		require.NoError(t, f.conclude(t, drawn+50, V1AuditOutcome{Conclusion: conclusion, Fees: f.seatFees()}))
		row, err := f.keeper.V1C2.AuditSubsidy.Get(f.ctx, collections.Join(f.workerKey(t), f.meta(t).DispatchPeriod))
		require.NoError(t, err)
		require.Equal(t, shared.NewAmount(subsidy), row.PoolSubsidyPaid, conclusion.String())
		f.requireConserved(t)
	}
}
