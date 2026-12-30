package keeper

import (
	"context"
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

func dutyOpen(ctx context.Context, k Keeper, msg sdk.Msg) bool {
	_, open := k.OpenDuty(ctx, msg)
	return open
}

func (f *v1C3Fixture) commitDuty(operator string, height uint64) bool {
	return dutyOpen(f.at(int64(height)), f.keeper, &types.MsgSubmitVerifyCommit{SubmitterAddress: operator,
		Commit: types.VerifyCommitV1{TaskId: f.taskID, VerifyRound: 1, VerifierOperatorAddress: operator}})
}

func (f *v1C3Fixture) revealDuty(operator string, height uint64) bool {
	return dutyOpen(f.at(int64(height)), f.keeper, &types.MsgSubmitVerifyResult{SubmitterAddress: operator,
		Receipt: types.ResultReceiptV3{TaskId: f.taskID, VerifyRound: 1, VerifierOperatorAddress: operator}})
}

func (f *v1C3Fixture) dataDuty(submitter string, height uint64, reason types.DataUnavailableReasonV1) bool {
	return dutyOpen(f.at(int64(height)), f.keeper, &types.MsgReportDataUnavailable{TaskId: f.taskID, VerifyRound: 1, SubmitterAddress: submitter, Reason: reason})
}

func (f *v1C3Fixture) referenceDuty(signer string, height uint64) bool {
	return dutyOpen(f.at(int64(height)), f.keeper, &types.MsgSubmitReferenceVerdict{TaskId: f.taskID, ReferenceOperator: signer})
}

func TestOpenDutyOfAPanelSeat(t *testing.T) {
	f := newV1C3Fixture(t)
	primaries := pbPurePanel(t, f)
	vote, found, err := f.keeper.v1GetVote(f.ctx, f.taskID, primaries[0])
	require.NoError(t, err)
	require.True(t, found)
	outlier := c3Pass()
	outlier.mean = 400_000
	results := [3]c3Result{c3Pass(), c3Pass(), outlier}

	for _, verifier := range primaries {
		require.True(t, f.commitDuty(verifier, 20))
		require.True(t, f.commitDuty(verifier, vote.CommitDeadlineHeight))
		require.False(t, f.commitDuty(verifier, vote.CommitDeadlineHeight+1), "the window is over")
		require.False(t, f.revealDuty(verifier, 20), "nothing to reveal")
		require.True(t, f.dataDuty(verifier, 20, pbUnavailable))
	}
	var spare string
	for tag := byte(0xb1); tag <= 0xb8 && spare == ""; tag++ {
		if addr := c3Addr(tag); addr != primaries[0] && addr != primaries[1] && addr != primaries[2] {
			spare = addr
		}
	}
	require.False(t, f.commitDuty(spare, 20), "no seat")
	require.False(t, f.dataDuty(spare, 20, pbUnavailable))
	require.False(t, f.referenceDuty(c3Addr(0xe1), 20), "the panel is still voting")
	// The seat, not the bond, makes the duty.
	f.bond(primaries[0], 0)
	require.True(t, f.commitDuty(primaries[0], 20))
	f.bond(primaries[0], 1_000)

	for i, verifier := range primaries {
		require.NoError(t, f.commit(t, verifier, results[i], uint64(20+i)))
		require.False(t, f.commitDuty(verifier, uint64(20+i)), "done")
	}
	deadline := f.panel(t).VerifyDeadlineHeight
	release := f.holdPanel(t)
	for i, verifier := range primaries {
		require.True(t, f.revealDuty(verifier, 30))
		require.False(t, f.revealDuty(verifier, deadline+1))
		require.NoError(t, f.reveal(t, verifier, results[i], uint64(30+i)))
		require.False(t, f.revealDuty(verifier, uint64(30+i)), "done")
	}
	release()
	f.toReference(t, types.ReferenceArbReasonV1_REFERENCE_ARB_REASON_V1_OUTLIER_DETECTED, 33)
	require.True(t, f.referenceDuty(c3Addr(0xe1), 40))
	require.False(t, f.referenceDuty(primaries[0], 40))
	f.pbReferencePass(t, 40)
	require.False(t, f.referenceDuty(c3Addr(0xe1), 41), "concluded")
	require.False(t, f.dataDuty(c3Addr(0xe1), 41, pbUnavailable))
}

func TestOpenDutyOneReportPerMaterial(t *testing.T) {
	f := newV1C3Fixture(t)
	reporter := pbPurePanel(t, f)[0]
	_, _, err := f.pbReport(20, reporter, pbUnavailable)
	require.NoError(t, err)
	require.False(t, f.dataDuty(reporter, 21, pbUnavailable), "repeated")
	require.False(t, f.dataDuty(reporter, 21, pbEvidence), "the first one waits for its ruling")

	require.NoError(t, f.pbRule(21, f.builders[0], reporter, pbInfra))
	require.True(t, f.dataDuty(reporter, 22, pbUnavailable), "still unavailable after the ruling")
	require.True(t, f.dataDuty(reporter, 22, pbEvidence))
	_, _, err = f.pbReport(22, reporter, pbEvidence)
	require.NoError(t, err)
	require.False(t, f.dataDuty(reporter, 23, pbEvidence), "ruled on at once: repeating it changes nothing")
}

func TestOpenDutyOfAWorkerReceipt(t *testing.T) {
	f := newV1Fixture(t, false)
	msg := &types.MsgSubmitInferReceipt{SubmitterAddress: f.worker, Receipt: types.InferReceiptV3{TaskId: f.taskID}}
	assignment, err := f.keeper.ReadTaskAssignment(f.ctx, f.taskKey)
	require.NoError(t, err)
	require.True(t, dutyOpen(f.at(8), f.keeper, msg))
	require.False(t, dutyOpen(f.at(int64(assignment.InferDeadlineHeight)+1), f.keeper, msg))
	require.False(t, dutyOpen(f.at(8), f.keeper, &types.MsgSubmitInferReceipt{SubmitterAddress: f.worker}))
}

func TestOpenDutyOfAGatewayAnswer(t *testing.T) {
	f := newDispatchFixture(t)
	hub := installDispatchResponseKeys(t, f)
	entry := f.entry(t, f.signedOrder(t, 0, f.delegateKey), f.hub.builders[0])
	roster := f.committedRoster(t, entry, 0)
	f.record(t, entry)
	server := NewMsgServerImpl(f.keeper)
	opened, err := server.ReportDispatchRosterUnavailable(f.ctx, &types.MsgReportDispatchRosterUnavailable{TaskId: entry.Record.TaskId, DispatchRound: 0, ReporterAddress: f.owner})
	require.NoError(t, err)
	answer := func(responder string) *types.MsgRespondDispatchChallenge {
		return &types.MsgRespondDispatchChallenge{ChallengeId: opened.Challenge.ChallengeId, ResponderAddress: responder, Response: &types.MsgRespondDispatchChallenge_Roster{Roster: roster}}
	}
	late := sdk.UnwrapSDKContext(f.ctx).WithBlockHeight(int64(opened.Challenge.GetProofDeadlineHeight()) + 1)
	require.True(t, dutyOpen(f.ctx, f.keeper, answer(f.hub.builders[0])))
	require.True(t, dutyOpen(f.ctx, f.keeper, answer(f.hub.builders[2])))
	require.False(t, dutyOpen(late, f.keeper, answer(f.hub.builders[0])))
	require.False(t, dutyOpen(f.ctx, f.keeper, answer(f.worker)))
	hub.revoke(t, f.ctx, f.hub.builders[1])
	require.False(t, dutyOpen(f.ctx, f.keeper, answer(f.hub.builders[1])), "a revoked key")
	_, err = server.RespondDispatchChallenge(f.ctx, answer(f.hub.builders[2]))
	require.NoError(t, err)
	require.False(t, dutyOpen(f.ctx, f.keeper, answer(f.hub.builders[0])), "answered")
}

func TestOpenDutyRefusesMalformedMessages(t *testing.T) {
	f := newV1C3Fixture(t)
	for _, msg := range []sdk.Msg{
		&types.MsgSubmitVerifyCommit{}, &types.MsgSubmitVerifyResult{}, &types.MsgReportDataUnavailable{}, &types.MsgSubmitReferenceVerdict{},
		&types.MsgSubmitSignedMaterialReceipt{}, &types.MsgRegisterAuditMaterial{}, &types.MsgSubmitInferReceipt{}, &types.MsgRespondDispatchChallenge{},
		&types.MsgRebutDispatchCompensation{}, &types.MsgRecordDispatch{}, nil,
	} {
		require.False(t, dutyOpen(f.at(20), f.keeper, msg))
	}
}

type creditHub struct {
	types.HubKeeper
	credited []string
	fail     error
}

func (h *creditHub) CreditUpheldChallenge(_ context.Context, challenger string) error {
	h.credited = append(h.credited, challenger)
	return h.fail
}

func TestUpheldChallengeIsCredited(t *testing.T) {
	f := newV1C3Fixture(t)
	hub := &creditHub{HubKeeper: f.keeper.hubKeeper}
	k := f.keeper
	k.hubKeeper = hub
	row := types.DispatchChallengeState{ChallengerAddress: "a", Status: types.DispatchChallengeStatusV1_DISPATCH_CHALLENGE_STATUS_V1_UPHELD}
	k.creditUpheldChallenge(f.ctx, row)
	hub.fail = types.ErrV1ProtocolDisabled
	k.creditUpheldChallenge(f.ctx, row)
	row.Status = types.DispatchChallengeStatusV1_DISPATCH_CHALLENGE_STATUS_V1_DISMISSED
	k.creditUpheldChallenge(f.ctx, row)
	require.Equal(t, []string{"a", "a"}, hub.credited)
}

func TestTxOutcomeCounts(t *testing.T) {
	f := newV1C3Fixture(t)
	outcome := &shared.TxOutcome{}
	ctx := shared.WithTxOutcome(sdk.UnwrapSDKContext(f.ctx), outcome)
	noteItems(ctx, []types.BatchItemResultV1{{Status: shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED}, {Status: shared.MutationStatusV1_MUTATION_STATUS_V1_NOOP}, {Status: shared.MutationStatusV1_MUTATION_STATUS_V1_REJECTED}})
	require.Equal(t, shared.TxOutcome{Messages: 1, Applied: 1, Total: 3}, *outcome)
	upheld := &types.DispatchChallengeState{Status: types.DispatchChallengeStatusV1_DISPATCH_CHALLENGE_STATUS_V1_UPHELD}
	noteChallenge(ctx, upheld, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED)
	noteChallenge(ctx, upheld, shared.MutationStatusV1_MUTATION_STATUS_V1_NOOP)
	noteChallenge(ctx, &types.DispatchChallengeState{}, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED)
	require.Equal(t, shared.TxOutcome{Messages: 4, Applied: 2, Total: 6}, *outcome)
	noteItems(f.ctx, nil)
}

// The Worker owes the registration of its audited material until something is
// locked.
func TestOpenDutyOfAMaterialRegistration(t *testing.T) {
	f, _ := workerRuleC2(t)
	due := func(submitter string) bool {
		return dutyOpen(f.at(15), f.keeper, &types.MsgRegisterAuditMaterial{TaskId: f.taskID, MaterialBundleHash: bytes32(0xa1), SubmitterAddress: submitter})
	}
	require.True(t, due(f.worker))
	require.False(t, due(f.builders[0]))
	status, err := f.register(15, f.worker, 0xa1)
	require.NoError(t, err)
	require.Equal(t, applied, status)
	require.False(t, due(f.worker), "locked")

	f, _ = newV1C2Fixture(t)
	f.sample(t)
	require.False(t, dutyOpen(f.at(15), f.keeper, &types.MsgRegisterAuditMaterial{TaskId: f.taskID, SubmitterAddress: f.worker}), "without the rule")
}
