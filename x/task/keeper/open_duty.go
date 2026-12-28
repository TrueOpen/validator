package keeper

import (
	"context"
	"fmt"

	sdk "github.com/cosmos/cosmos-sdk/types"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// OpenDuty reports whether the chain waits, at the height of ctx, for this very
// message from its signer, and names the duty. Such a message needs no fee: not
// sending it costs a penalty, or the pay for work already done.
//
// It follows the admission rules of the message's handler and looks only at the
// duty, not at the content. A node's bond, pause or balance does not matter
// unless the handler itself refuses the node. Every duty takes a bounded number
// of reads, and anything unexpected means there is none.
func (k Keeper) OpenDuty(ctx context.Context, msg sdk.Msg) (string, bool) {
	height, err := currentBlockHeight(ctx)
	if err != nil {
		return "", false
	}
	duty := func(name string, id []byte, round uint32, holder string, open bool) (string, bool) {
		if !open {
			return "", false
		}
		return fmt.Sprintf("%s/%x/%d/%s", name, id, round, holder), true
	}
	switch m := msg.(type) {
	case *types.MsgSubmitVerifyCommit:
		c := m.Commit
		open := k.isServiceOf(ctx, c.VerifierOperatorAddress, m.SubmitterAddress) && k.commitDue(ctx, c.TaskId, c.VerifyRound, c.VerifierOperatorAddress, height)
		return duty("commit", c.TaskId, c.VerifyRound, c.VerifierOperatorAddress, open)
	case *types.MsgSubmitVerifyResult:
		r := m.Receipt
		open := k.isServiceOf(ctx, r.VerifierOperatorAddress, m.SubmitterAddress) && k.revealDue(ctx, r.TaskId, r.VerifyRound, r.VerifierOperatorAddress, height)
		return duty("reveal", r.TaskId, r.VerifyRound, r.VerifierOperatorAddress, open)
	case *types.MsgReportDataUnavailable:
		return duty("data", m.TaskId, m.VerifyRound, m.SubmitterAddress, k.dataReportDue(ctx, m, height))
	case *types.MsgSubmitReferenceVerdict:
		return duty("reference", m.TaskId, 0, m.ReferenceOperator, k.referenceVerdictDue(ctx, m.TaskId, m.ReferenceOperator))
	case *types.MsgSubmitSignedMaterialReceipt:
		return duty("material", m.Receipt.TaskId, 0, m.SubmitterAddress, k.materialReceiptDue(ctx, m))
	case *types.MsgRegisterAuditMaterial:
		return duty("material", m.TaskId, 0, m.SubmitterAddress, k.materialRegistrationDue(ctx, m))
	case *types.MsgSubmitInferReceipt:
		return duty("infer", m.Receipt.TaskId, 0, m.SubmitterAddress, k.inferReceiptDue(ctx, m, height))
	case *types.MsgRespondDispatchChallenge:
		return duty("challenge", m.ChallengeId, 0, m.ResponderAddress, k.challengeAnswerDue(ctx, m, height))
	case *types.MsgRebutDispatchCompensation:
		return duty("rebuttal", m.DispatchTicketHash, 0, m.ResponderAddress, k.rebuttalDue(ctx, m, height))
	}
	return "", false
}

func (k Keeper) isServiceOf(ctx context.Context, operator, submitter string) bool {
	return k.RequireCurrentServiceSubmitter(ctx, shared.ParticipantTypeCortexNode, operator, submitter) == nil
}

// commitOf returns the verifier's commit of a round without a V1 panel.
func (k Keeper) commitOf(ctx context.Context, taskID []byte, round uint32, operator string) (types.CommitState, bool, error) {
	key, err := types.DeriveCommitKey(sdkChainID(ctx), taskID, round, operator)
	if err != nil {
		return types.CommitState{}, false, err
	}
	return k.getCommitStateIfExists(ctx, types.NewCommitKey(key[:]))
}

func (k Keeper) hasResultReceipt(ctx context.Context, taskID []byte, round uint32, operator string) bool {
	key, err := types.DeriveCommitKey(sdkChainID(ctx), taskID, round, operator)
	if err != nil {
		return false
	}
	_, found, err := k.getResultReceiptStateIfExists(ctx, types.NewCommitKey(key[:]))
	return err != nil || found
}

func (k Keeper) commitDue(ctx context.Context, taskID []byte, round uint32, operator string, height uint64) bool {
	if len(taskID) != types.Hash32Len {
		return false
	}
	taskKey := types.NewTaskKey(taskID)
	if k.v1PanelRound(ctx, taskID, round) {
		panel, err := k.V1C3.Panel.Get(ctx, taskKey)
		if err != nil || panel.Stage != types.V1PanelStageV1_V1_PANEL_STAGE_V1_VERIFYING || panel.EarlyRevealOpen {
			return false
		}
		vote, found, err := k.v1GetVote(ctx, taskID, operator)
		return err == nil && found && len(vote.CommitHash) == 0 && !vote.Missed && v1IsOccupant(panel, vote) && height <= vote.CommitDeadlineHeight
	}
	if audit, index, ok := k.anchorPanelRoundOf(ctx, taskID, round); ok {
		clock, open := k.anchorRoundClockFor(ctx, audit, index, taskID, operator, height)
		if !open || height < audit.PanelRounds[index].AssignmentHeight || height > clock.CommitDeadline {
			return false
		}
		_, found, err := k.commitOf(ctx, taskID, round, operator)
		return err == nil && !found
	}
	assignment, open := k.roundAssignment(ctx, taskKey, taskID, round,
		types.VerificationStatus_VERIFICATION_STATUS_VERIFIER_ASSIGNED, types.VerificationStatus_VERIFICATION_STATUS_COMMITTING)
	if !open || !selectedVerifier(assignment, operator) || height > assignment.CommitDeadlineHeight {
		return false
	}
	_, found, err := k.commitOf(ctx, taskID, round, operator)
	return err == nil && !found
}

func (k Keeper) revealDue(ctx context.Context, taskID []byte, round uint32, operator string, height uint64) bool {
	if len(taskID) != types.Hash32Len {
		return false
	}
	taskKey := types.NewTaskKey(taskID)
	if k.v1PanelRound(ctx, taskID, round) {
		panel, err := k.V1C3.Panel.Get(ctx, taskKey)
		if err != nil || panel.Stage != types.V1PanelStageV1_V1_PANEL_STAGE_V1_VERIFYING || !panel.EarlyRevealOpen || height > panel.VerifyDeadlineHeight {
			return false
		}
		vote, found, err := k.v1GetVote(ctx, taskID, operator)
		return err == nil && found && !vote.Revealed && !vote.Missed && len(vote.CommitHash) != 0
	}
	if audit, index, ok := k.anchorPanelRoundOf(ctx, taskID, round); ok {
		clock, open := k.anchorRoundClockFor(ctx, audit, index, taskID, operator, height)
		if !open || !clock.revealing() || height > clock.RevealDeadline {
			return false
		}
	} else {
		assignment, open := k.roundAssignment(ctx, taskKey, taskID, round, types.VerificationStatus_VERIFICATION_STATUS_REVEALING)
		if !open || !selectedVerifier(assignment, operator) || height > assignment.RevealDeadlineHeight {
			return false
		}
	}
	commit, found, err := k.commitOf(ctx, taskID, round, operator)
	return err == nil && found && commit.Status == types.CommitStatusV1_COMMIT_STATUS_V1_ACCEPTED && !k.hasResultReceipt(ctx, taskID, round, operator)
}

// anchorRoundClockFor returns the windows of an open anchor panel round that the
// operator is a member of.
func (k Keeper) anchorRoundClockFor(ctx context.Context, audit types.AnchorAuditState, index int, taskID []byte, operator string, height uint64) (anchorPanelClock, bool) {
	round := audit.PanelRounds[index]
	if audit.ResultHeight != 0 || round.ClosedHeight != 0 || round.AssignmentHeight == 0 || !anchorPanelMember(round, operator) {
		return anchorPanelClock{}, false
	}
	params, err := k.ParamsForTask(ctx, types.NewTaskKey(taskID))
	if err != nil {
		return anchorPanelClock{}, false
	}
	clock, err := k.anchorPanelRoundClock(ctx, taskID, round, params, height)
	return clock, err == nil
}

// roundAssignment returns the verifiers of a round before the V1 protocol while
// it is in one of the given states.
func (k Keeper) roundAssignment(ctx context.Context, taskKey types.TaskKey, taskID []byte, round uint32, states ...types.VerificationStatus) (types.VerifierAssignmentState, bool) {
	core, err := k.TaskCore.Get(ctx, taskKey)
	if err != nil || k.validateActiveVerifierStage(ctx, taskKey, core, round, states...) != nil {
		return types.VerifierAssignmentState{}, false
	}
	assignment, err := k.ReadVerifierAssignment(ctx, types.NewVerifyRoundKey(taskKey, round))
	return assignment, err == nil && validateVerifierAssignmentScope(assignment, taskID, round) == nil
}

func (k Keeper) dataReportDue(ctx context.Context, m *types.MsgReportDataUnavailable, height uint64) bool {
	if len(m.TaskId) != types.Hash32Len {
		return false
	}
	taskKey := types.NewTaskKey(m.TaskId)
	if k.v1TaskForDataUnavailable(ctx, taskKey) {
		if !k.v1AuditOpen(ctx, taskKey) {
			return false
		}
		lock, err := k.V1C2.MaterialLock.Get(ctx, taskKey)
		if err != nil || lock.Phase != types.V1MaterialPhaseV1_V1_MATERIAL_PHASE_V1_LOCKED {
			return false
		}
		reporter, err := k.v1PanelOf().DataUnavailableReporter(ctx, taskKey, m.SubmitterAddress, height)
		if err != nil {
			return false
		}
		report, found, err := k.v1DataUnavailableReport(ctx, taskKey, reporter.Operator, reporter.Stage)
		if err != nil {
			return false
		}
		// One report on one material, and another only after a ruling on it. The
		// chain rules on invalid evidence at once, so repeating that says nothing.
		return !found || report.MaterialLockedHeight != lock.LockedHeight ||
			(report.ResolvedHeight != 0 && (report.Reason != m.Reason || m.Reason != types.DataUnavailableReasonV1_DATA_UNAVAILABLE_REASON_V1_WORKER_EVIDENCE_INVALID))
	}
	assignment, open := k.roundAssignment(ctx, taskKey, m.TaskId, m.VerifyRound,
		types.VerificationStatus_VERIFICATION_STATUS_VERIFIER_ASSIGNED, types.VerificationStatus_VERIFICATION_STATUS_COMMITTING)
	if !open || height > assignment.CommitDeadlineHeight {
		return false
	}
	verifier, _, err := k.resolveDataUnavailableSubmitter(ctx, sdk.UnwrapSDKContext(ctx), assignment, m.SubmitterAddress)
	if err != nil {
		return false
	}
	if _, found, err := k.getDataUnavailableReportIfExists(ctx, types.NewVerifyActorKey(taskKey, m.VerifyRound, verifier)); err != nil || found {
		return false
	}
	_, found, err := k.commitOf(ctx, m.TaskId, m.VerifyRound, verifier)
	return err == nil && !found
}

func (k Keeper) v1AuditOpen(ctx context.Context, taskKey types.TaskKey) bool {
	meta, err := k.V1.AuditMeta.Get(ctx, taskKey)
	return err == nil && meta.Sampled && meta.Conclusion == types.AuditConclusionV1_AUDIT_CONCLUSION_V1_UNSPECIFIED && meta.ForceClosedHeight == 0
}

func (k Keeper) referenceVerdictDue(ctx context.Context, taskID []byte, signer string) bool {
	if len(taskID) != types.Hash32Len {
		return false
	}
	panel, err := k.V1C3.Panel.Get(ctx, types.NewTaskKey(taskID))
	if err != nil || panel.Stage != types.V1PanelStageV1_V1_PANEL_STAGE_V1_REFERENCE || panel.MaterialLockedHeight == 0 || v1StepSeedPending(panel) {
		return false
	}
	raw, operator, err := k.canonicalAddress("reference_operator", signer)
	if err != nil {
		return false
	}
	if ref, err := k.V1C3.Reference.Get(ctx, raw); err == nil && v1ReferenceCovers(ref, panel.ModelId, panel.RequiredEnvClassId) {
		return true
	}
	_, _, ref, ok := k.resolveReferenceOperatorByServiceSigner(ctx, operator)
	return ok && v1ReferenceCovers(ref, panel.ModelId, panel.RequiredEnvClassId)
}

func (k Keeper) materialReceiptDue(ctx context.Context, m *types.MsgSubmitSignedMaterialReceipt) bool {
	if len(m.Receipt.TaskId) != types.Hash32Len {
		return false
	}
	taskKey := types.NewTaskKey(m.Receipt.TaskId)
	assignment, err := k.ReadTaskAssignment(ctx, taskKey)
	if err != nil || assignment.WinnerWorker == "" || !k.isServiceOf(ctx, assignment.WinnerWorker, m.SubmitterAddress) || !k.v1AuditOpen(ctx, taskKey) {
		return false
	}
	lock, err := k.V1C2.MaterialLock.Get(ctx, taskKey)
	if err != nil || lock.AwaitingReuploadReceipt != m.Receipt.IsReupload {
		return false
	}
	return lock.AwaitingReuploadReceipt || (lock.LockedHeight == 0 &&
		(lock.Phase == types.V1MaterialPhaseV1_V1_MATERIAL_PHASE_V1_AWAITING_UPLOAD || lock.Phase == types.V1MaterialPhaseV1_V1_MATERIAL_PHASE_V1_AWAITING_LATE))
}

// materialRegistrationDue reports whether the Worker still has to register the
// material of its audited task: nothing is locked for it yet.
func (k Keeper) materialRegistrationDue(ctx context.Context, m *types.MsgRegisterAuditMaterial) bool {
	if len(m.TaskId) != types.Hash32Len {
		return false
	}
	taskKey := types.NewTaskKey(m.TaskId)
	params, err := k.ParamsForTask(ctx, taskKey)
	if err != nil || !params.Verification.MaterialLockedByWorker() || !k.v1AuditOpen(ctx, taskKey) {
		return false
	}
	assignment, err := k.ReadTaskAssignment(ctx, taskKey)
	if err != nil || assignment.WinnerWorker == "" || !k.isServiceOf(ctx, assignment.WinnerWorker, m.SubmitterAddress) {
		return false
	}
	lock, err := k.V1C2.MaterialLock.Get(ctx, taskKey)
	return err == nil && lock.LockedHeight == 0 &&
		(lock.Phase == types.V1MaterialPhaseV1_V1_MATERIAL_PHASE_V1_AWAITING_UPLOAD || lock.Phase == types.V1MaterialPhaseV1_V1_MATERIAL_PHASE_V1_AWAITING_LATE)
}

func (k Keeper) inferReceiptDue(ctx context.Context, m *types.MsgSubmitInferReceipt, height uint64) bool {
	if len(m.Receipt.TaskId) != types.Hash32Len {
		return false
	}
	taskKey := types.NewTaskKey(m.Receipt.TaskId)
	core, err := k.TaskCore.Get(ctx, taskKey)
	if err != nil || core.TaskPhase != types.TaskPhase_TASK_PHASE_INFER_PENDING || core.ReceiptStatus != types.ReceiptStatus_RECEIPT_STATUS_NONE {
		return false
	}
	assignment, err := k.ReadTaskAssignment(ctx, taskKey)
	if err != nil || assignment.WinnerWorker == "" || !k.isServiceOf(ctx, assignment.WinnerWorker, m.SubmitterAddress) {
		return false
	}
	sdkCtx := sdkContextFrom(ctx)
	if sdkCtx.IsCheckTx() {
		// The state is that of the last block; the message runs in a later one.
		height++
	}
	if height > assignment.InferDeadlineHeight {
		return false
	}
	profile, found := k.hubKeeper.GetProfileState(sdkCtx, core.ModelId, core.ProfileVersion)
	if !found {
		return false
	}
	if _, diffusion := shared.DiffusionAnchorRequirement(profile.ExecutionSnapshot.VerificationProfile.EvidenceSchema); !diffusion {
		return true
	}
	// Such a receipt is the Worker's to submit only after the Task Builders'
	// window, or without that window as long as its refusal can be recorded;
	// otherwise the message would fail.
	params, err := k.ParamsForTask(ctx, taskKey)
	if err != nil || !v1TaskEnabled(params) {
		return false
	}
	if params.Verification.RecordsRefusedFileReceipts() {
		meta, err := k.V1.AuditMeta.Get(ctx, taskKey)
		if err != nil {
			return false
		}
		_, _, room, err := k.refusedReceiptRoom(ctx, taskKey, meta, params)
		return err == nil && room
	}
	return height > params.Verification.BuilderReceiptWindowEnd(assignment.RecordHeight, assignment.InferDeadlineHeight)
}

func (k Keeper) challengeAnswerDue(ctx context.Context, m *types.MsgRespondDispatchChallenge, height uint64) bool {
	if len(m.ChallengeId) != types.Hash32Len {
		return false
	}
	row, err := k.readDispatchChallenge(ctx, m.ChallengeId)
	if err != nil || !dispatchChallengePending(row.Status) || height > row.GetProofDeadlineHeight() {
		return false
	}
	selection, err := k.GetTaskBuilderSelection(ctx, row.TaskId)
	if err != nil {
		return false
	}
	_, err = k.authorizeDispatchResponse(ctx, row.BuilderAddress, selection.SelectedTaskBuilders, m.ResponderAddress, dispatchTaskBuilderScope)
	return err == nil
}

func (k Keeper) rebuttalDue(ctx context.Context, m *types.MsgRebutDispatchCompensation, height uint64) bool {
	if len(m.DispatchTicketHash) != types.Hash32Len {
		return false
	}
	row, err := k.readDispatchClaim(ctx, m.DispatchTicketHash)
	if err != nil || row.Status != types.DispatchCompensationClaimStatusV1_DISPATCH_COMPENSATION_CLAIM_STATUS_V1_PENDING_REBUTTAL || height > row.RebuttalDeadlineHeight {
		return false
	}
	_, err = k.authorizeDispatchResponse(ctx, row.BuilderAddress, nil, m.ResponderAddress, dispatchCurrentBuilderScope)
	return err == nil
}

// GatewayOf returns the account of the gateway in the governed set whose current
// service address the signer is.
func (k Keeper) GatewayOf(ctx context.Context, signer string) (string, bool) {
	height, err := currentBlockHeight(ctx)
	if err != nil {
		return "", false
	}
	set, err := k.hubKeeper.GetBuilderSetForHeight(sdkContextFrom(ctx), height)
	if err != nil {
		return "", false
	}
	for _, operator := range set.ActiveBuilders {
		if k.RequireCurrentServiceSubmitter(ctx, shared.ParticipantTypeBuilder, operator, signer) == nil {
			return operator, true
		}
	}
	return "", false
}

// challengeCreditor returns the allowance a challenge took once it is upheld.
type challengeCreditor interface {
	CreditUpheldChallenge(ctx context.Context, challenger string) error
}

// creditUpheldChallenge never fails the block step that upheld the challenge.
func (k Keeper) creditUpheldChallenge(ctx context.Context, row types.DispatchChallengeState) {
	creditor, ok := k.hubKeeper.(challengeCreditor)
	if !ok || row.Status != types.DispatchChallengeStatusV1_DISPATCH_CHALLENGE_STATUS_V1_UPHELD {
		return
	}
	cacheCtx, write := sdk.UnwrapSDKContext(ctx).CacheContext()
	if err := creditor.CreditUpheldChallenge(sdk.WrapSDKContext(cacheCtx), row.ChallengerAddress); err != nil {
		cacheCtx.Logger().Error("challenge allowance not returned", "module", types.ModuleName, "challenge", fmt.Sprintf("%x", row.ChallengeId), "err", err)
		return
	}
	write()
}
