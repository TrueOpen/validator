package keeper

import (
	"context"
	"fmt"
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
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

// admissionCheckTestHub is the dispatch hub of a chain whose Workers are checked first.
type admissionCheckTestHub struct {
	*dispatchTestHub
	waits bool
}

func (h *admissionCheckTestHub) GetHubParams(ctx sdk.Context) hubtypes.HubParamsSnapshot {
	params := h.dispatchTestHub.GetHubParams(ctx)
	params.AdmissionCheckRule = hubtypes.AdmissionCheckRuleV1
	return params
}

func (h *admissionCheckTestHub) AdmissionCheckWaits(context.Context, string, []byte) (bool, error) {
	return h.waits, nil
}

func (h *admissionCheckTestHub) StartAdmissionCheck(context.Context, string, []byte, []byte, uint64) error {
	if !h.waits {
		return fmt.Errorf("the check has started")
	}
	h.waits = false
	return nil
}

func (h *admissionCheckTestHub) ConcludeAdmissionCheck(context.Context, string, []byte, []byte, hubtypes.AdmissionCheckReason, uint64) error {
	return nil
}

func (h *admissionCheckTestHub) DropAdmissionChecks(context.Context, string, hubtypes.AdmissionCheckReason) error {
	return nil
}

func newAdmissionCheckFixture(t *testing.T) (*dispatchFixture, *admissionCheckTestHub) {
	f := newDispatchFixture(t)
	hub := &admissionCheckTestHub{dispatchTestHub: f.hub, waits: true}
	f.hub.member.WeightInputs.Profiles[0].InferenceCapable = false
	f.keeper.hubKeeper = hub
	return f, hub
}

func (f *dispatchFixture) recordOne(t *testing.T, entry *types.DispatchEntryV1) *types.BatchItemResultV1 {
	t.Helper()
	result, err := f.recordEntry(entry)
	require.NoError(t, err)
	return result
}

// planOne admits the record without booking it, which needs the V1 protocol.
func (f *dispatchFixture) planOne(t *testing.T, entry *types.DispatchEntryV1) (types.DispatchRecordState, error) {
	t.Helper()
	params, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	authority, err := f.hub.GetBuilderDispatchAuthority(f.ctx, f.hub.builders[0])
	require.NoError(t, err)
	_, state, _, err := f.keeper.planDispatchRecord(f.ctx, entry, authority, params, uint64(sdk.UnwrapSDKContext(f.ctx).BlockHeight()), [32]byte{1})
	return state, err
}

// The roster of a check order names a weight that the pool does not give the Worker, its
// session may stay with a Worker, and the walk may have passed others: none of it keeps
// the record out.
func TestAdmissionCheckOrderIsRecorded(t *testing.T) {
	f, hub := newAdmissionCheckFixture(t)
	entry := f.entry(t, f.signedOrder(t, 0, f.delegateKey), f.hub.builders[0])
	roster := f.committedRoster(t, entry, 1)
	require.EqualValues(t, 1, roster.Members[0].CandidateWeight)
	state, err := f.planOne(t, entry)
	require.NoError(t, err)
	require.True(t, state.AdmissionCheck)

	key := types.NewSessionStoreKey(f.sessionID)
	stream, err := f.keeper.ReadStream(f.ctx, key)
	require.NoError(t, err)
	stream.XLastRecordWinner = &types.StreamState_LastRecordWinner{LastRecordWinner: f.worker}
	stream.StickyAnchorSequence, stream.StickyAnchorHeight, stream.StickyRunCount = 0, entry.SignedOrder.Order.EarliestSubmitHeight, 1
	stream.NextExpectedSequence, stream.LastRecordHeight = 1, stream.StickyAnchorHeight
	require.NoError(t, f.keeper.WriteStream(f.ctx, key, stream))
	next := f.entry(t, f.signedOrder(t, 1, f.delegateKey), f.hub.builders[0])
	next.WinnerTicket.StickyAnchorSequence, next.WinnerTicket.StickyRunCount = 0, 2
	next.Record.StickyAnchorSequence, next.Record.StickyRunCount = 0, 2
	winner := next.Record.Rounds[0].Attempts[0]
	passed := *winner
	passed.Outcome, passed.TimeoutTierOrZero = types.DispatchAttemptOutcomeV1_DISPATCH_ATTEMPT_OUTCOME_V1_TIMEOUT, 1
	passed.DispatchTicketHash = bytes32(0x77)
	passed.Member = &types.CandidateMemberRefV1{CandidatePoolSnapshotId: f.hub.pool.SnapshotId, Slot: 2, SlotVersion: 1, OperatorAddress: f.owner}
	winner.Rank, next.WinnerTicket.Rank = 1, 1
	next.Record.Rounds[0].Attempts = []*types.DispatchAttemptV1{&passed, winner}
	f.resignEntry(t, next)
	state, err = f.planOne(t, next)
	require.NoError(t, err)
	require.True(t, state.AdmissionCheck)

	hub.waits = false
	_, err = f.planOne(t, next)
	require.ErrorContains(t, err, "no eligible frozen profile weight")
}

// A second check order that reached the Worker before the first was recorded is refused,
// and nobody owes or answers for it.
func TestSecondAdmissionCheckOrderEndsWithoutClaim(t *testing.T) {
	f, hub := newAdmissionCheckFixture(t)
	hub.waits = false
	entry := f.entry(t, f.signedOrder(t, 0, f.delegateKey), f.hub.builders[0])
	result := f.recordOne(t, entry)
	require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_REJECTED, result.Status)
	require.Equal(t, types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_WINNER_NOT_ELIGIBLE, result.RejectCode)
	require.Empty(t, f.hub.roleFaults)
	require.Empty(t, f.hub.attemptFacts)

	claim := &types.MsgClaimDispatchCompensation{Order: entry.SignedOrder, Ticket: entry.WinnerTicket, Accept: entry.Accept, SubmitterAddress: f.worker}
	dispatchFixtureHeight(f, 144)
	server := NewMsgServerImpl(f.keeper)
	_, err := server.ClaimDispatchCompensation(f.ctx, claim)
	require.ErrorContains(t, err, "admission check carries no compensation")
	require.Empty(t, f.hub.roleFaults)

	// The claim of an ordinary order stands, whatever became of the check since.
	f.hub.member.WeightInputs.Profiles[0].InferenceCapable = true
	_, err = server.ClaimDispatchCompensation(f.ctx, claim)
	require.NoError(t, err)
}

// A Worker whose bond is on its way out takes no check order, which is no fault of it.
func TestAdmissionCheckOrderOfALeavingWorker(t *testing.T) {
	f, _ := newAdmissionCheckFixture(t)
	f.hub.bondStatus = hubtypes.ServiceBondStatusUnbonding
	entry := f.entry(t, f.signedOrder(t, 0, f.delegateKey), f.hub.builders[0])
	_, err := f.planOne(t, entry)
	require.ErrorContains(t, err, "cannot take its check order")
	require.Equal(t, types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_WINNER_NOT_ELIGIBLE, f.recordOne(t, entry).RejectCode)
	require.Empty(t, f.hub.roleFaults)
	found, err := f.keeper.DispatchWinnerIneligible.Has(f.ctx, entry.Accept.DispatchTicketHash)
	require.NoError(t, err)
	require.False(t, found)
}
