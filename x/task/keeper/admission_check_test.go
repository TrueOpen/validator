package keeper

import (
	"testing"

	"github.com/stretchr/testify/require"

	shared "github.com/TrueOpen/node/x/shared/types"
	internaltypes "github.com/TrueOpen/node/x/task/internal/types"
	"github.com/TrueOpen/node/x/task/types"
)

// A check order is audited whatever its coin says and uses no escalation slot, and it
// says nothing about the other orders of the Worker.
func TestAdmissionCheckOrderIsAudited(t *testing.T) {
	f := newV1FixtureUndispatched(t, false)
	f.hooks.escalate = true
	require.NoError(t, f.keeper.v1FenwickAdd(f.ctx, f.workerKey(t), 0, 1, 1, types.RecommendedDefaultFloorTierAmount))
	require.NoError(t, f.keeper.DispatchRecord.Set(f.ctx, f.taskKey, internaltypes.DispatchRecordStoreState{AdmissionCheck: true}))
	decision, err := f.keeper.v1DecideDraw(f.ctx,
		types.TaskAuditMetaState{TaskId: f.taskID, Worker: f.worker, DispatchSeq: 2, BillingStatus: types.BillingCheckStatusV1_BILLING_CHECK_STATUS_V1_VERIFIED},
		types.DrawHeightSeedState{}, bytes32(1), f.v1Params)
	require.NoError(t, err)
	require.True(t, decision.sampled)
	require.Equal(t, types.AuditTriggerKindV1_AUDIT_TRIGGER_KIND_V1_OPS_FORCE, decision.trigger)
	require.Zero(t, f.hooks.consumed)
}

func TestAdmissionCheckOrderStartsNoRecheck(t *testing.T) {
	for _, check := range []bool{true, false} {
		f := newRCFixture(t, 3, nil)
		require.True(t, f.meta(t).Sampled)
		_, found := f.trigger(t)
		require.False(t, found)
		record, err := f.keeper.DispatchRecord.Get(f.ctx, f.origin2key())
		if !errIsNotFound(err) {
			require.NoError(t, err)
		}
		record.AdmissionCheck = check
		require.NoError(t, f.keeper.DispatchRecord.Set(f.ctx, f.origin2key(), record))
		for _, reason := range []types.RecheckReasonV1{rcReasonNotRegistered, rcReasonUnreachable, rcReasonReference} {
			require.NoError(t, f.keeper.v1RecheckTrigger(f.ctx, f.origin2key(), reason, 14))
		}
		_, found = f.trigger(t)
		require.Equal(t, !check, found)
		require.Equal(t, !check, f.must(t).ActiveRechecks == 1)
	}
}

func TestAdmissionCheckOrderAndTheDraw(t *testing.T) {
	kinds := 0
	for number := range shared.DispatchChallengeKindV1_name {
		kind := shared.DispatchChallengeKindV1(number)
		require.NoError(t, refuseAdmissionCheckChallenge(types.DispatchRecordState{}, kind))
		err := refuseAdmissionCheckChallenge(types.DispatchRecordState{AdmissionCheck: true}, kind)
		if kind == shared.DispatchChallengeKindV1_DISPATCH_CHALLENGE_KIND_V1_DOUBLE_DISPATCH {
			require.NoError(t, err)
			continue
		}
		kinds++
		require.ErrorContains(t, err, "follows no draw")
	}
	require.Positive(t, kinds)
}
