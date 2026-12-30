package keeper

import (
	"bytes"
	"context"

	errorsmod "cosmossdk.io/errors"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// Audit material under material_lock_rule 1 (MaterialLockRuleWorker), frozen
// per task.
//
//   - Only a bundle the Worker committed to is locked: the Task Builder's
//     receipt carries the Worker's signature, or the Worker submits it itself.
//     The first locked hash is the task's only one; there is no re-upload.
//   - The sources open once per task when no Task Builder holds the bundle, a
//     holder states that it cannot serve it, a seat that reported it
//     unavailable has made no progress, or a reference Verifier reports it.
//     Seats and the reference group may then fetch from the Worker, and the
//     windows of those still without a result run once more.
//   - A Task Builder's ruling moves no fault to anybody.
//   - An audit that ends without a result while such a report stands, with a
//     billing quantity in dispute that no Task Builder gave a figure for, or
//     without any material, concludes MATERIAL_UNAVAILABLE: the user is
//     refunded, nobody is paid or charged.

func (k Keeper) v1MaterialByWorker(ctx context.Context, taskKey types.TaskKey) bool {
	params, err := k.ParamsForTask(ctx, taskKey)
	return err == nil && params.Verification.MaterialLockedByWorker()
}

// v1VerifyWorkerCommitment checks the Worker's signature over the bundle a Task
// Builder's receipt names, under the Worker's current service key.
func (k Keeper) v1VerifyWorkerCommitment(ctx context.Context, worker string, in v1MaterialLockInput, nonce uint64, signature []byte, height uint64) error {
	raw, operator, err := k.canonicalAddress("worker", worker)
	if err != nil {
		return err
	}
	digest, err := types.WorkerMaterialCommitmentDigest(sdkChainID(ctx), in.taskID, operator, in.bundleHash, in.sizeBytes, in.keyFingerprint, nonce)
	if err != nil {
		return errorsmod.Wrap(types.ErrInvalidMaterialReceipt, err.Error())
	}
	if err := k.requireCurrentCortexAuthorization(ctx, sdk.UnwrapSDKContext(ctx), raw, operator, nonce); err != nil {
		return errorsmod.Wrap(types.ErrInvalidSignature, err.Error())
	}
	if err := k.hubKeeper.VerifyCurrentCortexServiceDigest(ctx, operator, signature, digest[:], height); err != nil {
		return errorsmod.Wrap(types.ErrInvalidSignature, err.Error())
	}
	return nil
}

// v1AdmitCommittedMaterial applies the rule to one receipt. done is set when
// the material is already locked: the receipt adds a holder or changes nothing.
func (k Keeper) v1AdmitCommittedMaterial(ctx context.Context, in v1MaterialLockInput, lock types.MaterialLockState, taskKey types.TaskKey) (done bool, mutation shared.MutationStatusV1, err error) {
	rejected := shared.MutationStatusV1_MUTATION_STATUS_V1_REJECTED
	switch {
	case !in.committed:
		return false, rejected, errorsmod.Wrap(types.ErrInvalidMaterialReceipt, "the Worker has not committed to the material")
	case in.isReupload:
		return false, rejected, status.Error(codes.FailedPrecondition, "a committed material is never re-uploaded")
	case lock.LockedHeight == 0:
		return false, rejected, nil
	case !bytes.Equal(lock.BundleHash, in.bundleHash) || lock.SizeBytes != in.sizeBytes || !bytes.Equal(lock.KeyFingerprint, in.keyFingerprint):
		return false, rejected, status.Error(codes.AlreadyExists, "a different material is already locked")
	}
	noop := shared.MutationStatusV1_MUTATION_STATUS_V1_NOOP
	if in.holder == "" {
		return true, noop, nil
	}
	for _, holder := range lock.HolderBuilders {
		if holder == in.holder {
			return true, noop, nil
		}
	}
	// Holders are Task Builders selected for the task, so the list is bounded
	// by the selection. No window moves.
	lock.HolderBuilders = append(lock.HolderBuilders, in.holder)
	if lock.HolderBuilder == "" {
		lock.HolderBuilder = in.holder
	}
	return true, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, k.V1C2.MaterialLock.Set(ctx, taskKey, lock)
}

// RegisterAuditMaterial is the winner Worker naming its bundle itself. The
// transaction is signed by the Worker's current service key, so it is the
// commitment.
func (m msgServer) RegisterAuditMaterial(ctx context.Context, req *types.MsgRegisterAuditMaterial) (*types.MsgRegisterAuditMaterialResponse, error) {
	if req == nil || len(req.TaskId) != types.Hash32Len || len(req.MaterialBundleHash) != types.Hash32Len || len(req.AuditKeyFingerprint) != types.Hash32Len {
		return nil, status.Error(codes.InvalidArgument, "task_id, material_bundle_hash and audit_key_fingerprint must be Hash32")
	}
	if _, _, err := m.k.canonicalAddress("submitter_address", req.SubmitterAddress); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	taskKey := types.NewTaskKey(req.TaskId)
	frozen, err := m.k.ParamsForTask(ctx, taskKey)
	if err != nil {
		return nil, status.Error(codes.NotFound, "task is unknown")
	}
	if !v1TaskEnabled(frozen) || !frozen.Verification.MaterialLockedByWorker() {
		return nil, errorsmod.Wrap(types.ErrV1ProtocolDisabled, "the task's frozen parameters do not let the Worker register its material")
	}
	assignment, err := m.k.ReadTaskAssignment(ctx, taskKey)
	if err != nil || assignment.WinnerWorker == "" {
		return nil, status.Error(codes.FailedPrecondition, "task has no winner Worker")
	}
	if err := m.k.RequireCurrentServiceSubmitter(ctx, shared.ParticipantTypeCortexNode, assignment.WinnerWorker, req.SubmitterAddress); err != nil {
		return nil, status.Error(codes.PermissionDenied, "submitter is not the current service address of the task's winner Worker")
	}
	height, err := currentBlockHeight(ctx)
	if err != nil {
		return nil, err
	}
	cacheCtx, write := sdk.UnwrapSDKContext(ctx).CacheContext()
	mutation, err := m.k.v1LockMaterial(sdk.WrapSDKContext(cacheCtx), v1MaterialLockInput{
		taskID: req.TaskId, bundleHash: req.MaterialBundleHash, keyFingerprint: req.AuditKeyFingerprint,
		sizeBytes: req.MaterialSizeBytes, lockedAt: height, committed: true, registered: true,
	}, height)
	if err != nil {
		return nil, err
	}
	write()
	return &types.MsgRegisterAuditMaterialResponse{Status: mutation}, nil
}

// ---- opening the sources --------------------------------------------------------

func v1EmitSourcesOpened(ctx context.Context, taskKey types.TaskKey, lock types.MaterialLockState) error {
	return emitTypedEvent(ctx, &types.EventV1MaterialSourcesOpened{
		TaskId: v1CloneBytes(taskKey), Worker: lock.Worker, Reason: lock.SourcesOpenReason, WindowsRestarted: lock.WindowsRestarted,
	})
}

// v1OpenMaterialSources opens the sources of a locked material and restarts the
// open window of its panel. Once per task; later calls do nothing.
func (k Keeper) v1OpenMaterialSources(ctx context.Context, taskKey types.TaskKey, reason types.V1MaterialSourcesOpenReasonV1, height uint64) error {
	lock, err := k.V1C2.MaterialLock.Get(ctx, taskKey)
	if err != nil {
		return err
	}
	if lock.SourcesOpenHeight != 0 || lock.Phase != types.V1MaterialPhaseV1_V1_MATERIAL_PHASE_V1_LOCKED {
		return nil
	}
	restarted, err := k.v1RestartPanelWindow(ctx, taskKey, height)
	if err != nil {
		return err
	}
	oldDue := lock.DueHeight
	lock.SourcesOpenHeight, lock.SourcesOpenReason, lock.WindowsRestarted, lock.DueHeight = height, reason, restarted, 0
	if err := k.v1SetMaterial(ctx, taskKey, lock, oldDue); err != nil {
		return err
	}
	return v1EmitSourcesOpened(ctx, taskKey, lock)
}

// v1RestartPanelWindow gives the seats without a commit one more commit window
// (commits already made stand, and a seat vacated while its report was open
// comes back unless a substitute holds it), or the reference group one more
// reference window. It does nothing when the audit's life cap leaves no room.
func (k Keeper) v1RestartPanelWindow(ctx context.Context, taskKey types.TaskKey, height uint64) (bool, error) {
	panel, err := k.V1C3.Panel.Get(ctx, taskKey)
	if errIsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if v1StepSeedPending(panel) {
		// No window runs yet; it opens with the step seed.
		return false, nil
	}
	params, _, err := k.v1C3TaskParams(ctx, taskKey)
	if err != nil {
		return false, err
	}
	meta, err := k.V1.AuditMeta.Get(ctx, taskKey)
	if err != nil {
		return false, err
	}
	v := params.Verification
	end, overflow := checkedHeightAdd(meta.DrawHeight, v.MaxAuditLifecycleBlocks)
	if overflow {
		return false, errorsmod.Wrap(types.ErrInvariantBroken, "audit life cap overflows")
	}
	reference, overflow := checkedHeightAdd(height, v.ReferenceWindowBlocks)
	if overflow {
		return false, errorsmod.Wrap(types.ErrInvariantBroken, "reference window overflows")
	}
	oldDue := panel.NextDueHeight
	switch panel.Stage {
	case types.V1PanelStageV1_V1_PANEL_STAGE_V1_REFERENCE:
		if panel.ReferenceArbDeadlineHeight == 0 || reference > end {
			return false, nil
		}
		panel.ReferenceArbDeadlineHeight = max(panel.ReferenceArbDeadlineHeight, reference)
		panel.NextDueHeight = panel.ReferenceArbDeadlineHeight
		return true, k.v1SavePanel(ctx, panel, oldDue)
	case types.V1PanelStageV1_V1_PANEL_STAGE_V1_VERIFYING:
		if panel.EarlyRevealOpen {
			return false, nil
		}
	default:
		return false, nil
	}
	commit, overflowCommit := checkedHeightAdd(height, v.PrimaryCommitWindowBlocks)
	full, overflowFull := checkedHeightAdd(height, v.VerifyWindowBlocks)
	moved, overflowMoved := checkedHeightAdd(panel.VerifyDeadlineHeight, v.PrimaryCommitWindowBlocks)
	least, overflowLeast := checkedHeightAdd(commit, types.V1RevealMarginBlocks)
	if overflowCommit || overflowFull || overflowMoved || overflowLeast {
		return false, errorsmod.Wrap(types.ErrInvariantBroken, "verify window overflows")
	}
	// The life cap counts one more commit window, so the verify deadline moves
	// by at most that.
	verify := max(panel.VerifyDeadlineHeight, min(full, moved), least)
	supplement, ok := v.V1SupplementBlocks()
	if !ok {
		return false, errorsmod.Wrap(types.ErrInvariantBroken, "supplementary round overflows")
	}
	if last, overflow := checkedHeightAdd(verify, supplement); overflow || last > end {
		return false, nil
	}
	votes, err := k.v1PanelVotes(ctx, panel.TaskId)
	if err != nil {
		return false, err
	}
	for _, vote := range votes {
		if len(vote.CommitHash) != 0 || vote.Revealed {
			continue
		}
		if vote.Missed {
			back, err := k.v1RestoreReportedSeat(ctx, &panel, &vote)
			if err != nil {
				return false, err
			}
			if !back {
				continue
			}
		} else if !v1IsOccupant(panel, vote) {
			continue
		}
		vote.CommitDeadlineHeight = max(vote.CommitDeadlineHeight, commit)
		if err := k.v1SetVote(ctx, vote); err != nil {
			return false, err
		}
	}
	panel.PrimaryCommitDeadlineHeight, panel.BackupCommitDeadlineHeight = commit, 0
	panel.VerifyDeadlineHeight, panel.NextDueHeight = verify, commit
	return true, k.v1SavePanel(ctx, panel, oldDue)
}

// v1RestoreReportedSeat puts a seat back that was vacated without a miss while
// its unavailability report stood, unless a substitute took the seat.
func (k Keeper) v1RestoreReportedSeat(ctx context.Context, panel *types.V1PanelAssignmentState, vote *types.V1PanelVoteState) (bool, error) {
	if int(vote.SeatIndex) >= len(panel.SeatOccupants) || panel.SeatOccupants[vote.SeatIndex] != "" {
		return false, nil
	}
	report, found, err := k.v1DataUnavailableReport(ctx, types.NewTaskKey(panel.TaskId), vote.Verifier, types.V1DataUnavailableStageV1_V1_DATA_UNAVAILABLE_STAGE_V1_PANEL)
	if err != nil || !found || !report.MissDeferred {
		return false, err
	}
	report.MissDeferred = false
	if err := k.v1SetDataUnavailableReport(ctx, report); err != nil {
		return false, err
	}
	if !vote.HoldsInflight {
		raw, err := k.v1C3AddrKey("verifier", vote.Verifier)
		if err != nil {
			return false, err
		}
		if err := k.v1AddInflight(ctx, raw, 1); err != nil {
			return false, err
		}
	}
	vote.HoldsInflight, vote.Missed = true, false
	panel.SeatOccupants[vote.SeatIndex] = vote.Verifier
	return true, nil
}

// v1NoteUnavailableReport schedules the opening of the sources for a report
// that the material could not be fetched: at once from the reference group; for
// a seat after material_no_progress_blocks or at its commit deadline, whichever
// comes first. It returns the due height to keep on the report.
func (k Keeper) v1NoteUnavailableReport(ctx context.Context, taskKey types.TaskKey, reporter V1DataUnavailableReporter, params types.TaskParamsV1, height uint64) (uint64, error) {
	if reporter.Stage == types.V1DataUnavailableStageV1_V1_DATA_UNAVAILABLE_STAGE_V1_REFERENCE {
		return 0, k.v1OpenMaterialSources(ctx, taskKey, types.V1MaterialSourcesOpenReasonV1_V1_MATERIAL_SOURCES_OPEN_REASON_V1_REFERENCE_REPORT, height)
	}
	lock, err := k.V1C2.MaterialLock.Get(ctx, taskKey)
	if err != nil || lock.SourcesOpenHeight != 0 {
		return 0, err
	}
	due, overflow := checkedHeightAdd(height, params.Verification.MaterialNoProgressBlocks)
	if overflow {
		return 0, errorsmod.Wrap(types.ErrInvariantBroken, "no-progress window overflows")
	}
	if vote, found, err := k.v1GetVote(ctx, taskKey, reporter.Operator); err != nil {
		return 0, err
	} else if found && vote.CommitDeadlineHeight > height {
		due = min(due, vote.CommitDeadlineHeight)
	}
	if lock.DueHeight != 0 && lock.DueHeight <= due {
		return due, nil
	}
	oldDue := lock.DueHeight
	lock.DueHeight = due
	return due, k.v1SetMaterial(ctx, taskKey, lock, oldDue)
}

// v1MaterialNoProgressDue runs at the due height of a locked material: the
// sources open if a seat whose report fell due still has not committed (an
// accepted commit withdraws the seat's report).
func (k Keeper) v1MaterialNoProgressDue(ctx context.Context, taskKey types.TaskKey, lock types.MaterialLockState, height uint64) error {
	rows, _, err := k.v1TaskReports(ctx, taskKey)
	if err != nil {
		return err
	}
	next := uint64(0)
	for _, report := range rows {
		if report.NoProgressDueHeight == 0 || report.Reason != types.DataUnavailableReasonV1_DATA_UNAVAILABLE_REASON_V1_BUILDER_UNAVAILABLE {
			continue
		}
		if report.NoProgressDueHeight <= height {
			return k.v1OpenMaterialSources(ctx, taskKey, types.V1MaterialSourcesOpenReasonV1_V1_MATERIAL_SOURCES_OPEN_REASON_V1_NO_PROGRESS, height)
		}
		if next == 0 || report.NoProgressDueHeight < next {
			next = report.NoProgressDueHeight
		}
	}
	oldDue := lock.DueHeight
	lock.DueHeight = next
	return k.v1SetMaterial(ctx, taskKey, lock, oldDue)
}

// ---- rulings and reports ----------------------------------------------------------

// v1HolderRuling is a Task Builder's ruling under the rule. It answers a
// standing report and is counted; the only effect is that a holder that cannot
// serve the bundle opens the sources.
func (m msgServer) v1HolderRuling(ctx context.Context, req *types.MsgResolveMaterialDispute, taskKey types.TaskKey, lock types.MaterialLockState, ruler string, height uint64) (*types.MsgResolveMaterialDisputeResponse, error) {
	holds := false
	for _, holder := range lock.HolderBuilders {
		holds = holds || holder == ruler
	}
	if !holds {
		return nil, status.Error(codes.PermissionDenied, "only a Task Builder holding the locked material rules on it")
	}
	unavailable := false
	switch req.Outcome {
	case types.MaterialDisputeOutcomeV1_MATERIAL_DISPUTE_OUTCOME_V1_INFRA_OUTAGE_EXTEND:
		if req.FailedCheckItem != 0 {
			return nil, errorsmod.Wrap(types.ErrInvalidMaterialDispute, "an infrastructure ruling carries no failed check item")
		}
		unavailable = true
	case types.MaterialDisputeOutcomeV1_MATERIAL_DISPUTE_OUTCOME_V1_OBJECT_VALID_FALSE_REPORT:
		if !bytes.Equal(req.ObservedBundleHash, lock.BundleHash) || req.FailedCheckItem != 0 {
			return nil, errorsmod.Wrap(types.ErrInvalidMaterialDispute, "a false-report ruling needs the locked hash and no failed check")
		}
	default:
		return nil, status.Error(codes.FailedPrecondition, "a Task Builder does not rule on the content of a committed material")
	}
	inReference, err := m.k.v1PanelOf().InReferenceStage(ctx, taskKey)
	if err != nil {
		return nil, err
	}
	answered := lock
	answered.HolderBuilder = ruler
	if err := m.k.v1TakeOpenBuilderReport(ctx, taskKey, req.ReporterVerifier, inReference, answered, req.Outcome, height); err != nil {
		// Another holder may have ruled first; one that cannot serve the bundle
		// still opens the sources.
		reported, reportErr := m.k.v1HasUnavailableReport(ctx, taskKey, req.ReporterVerifier)
		if reportErr != nil {
			return nil, reportErr
		}
		if !unavailable || !reported || lock.SourcesOpenHeight != 0 {
			return nil, status.Error(codes.FailedPrecondition, err.Error())
		}
	}
	if unavailable {
		if err := m.k.v1OpenMaterialSources(ctx, taskKey, types.V1MaterialSourcesOpenReasonV1_V1_MATERIAL_SOURCES_OPEN_REASON_V1_HOLDER_UNAVAILABLE, height); err != nil {
			return nil, err
		}
	}
	if err := m.k.v1CountDispute(ctx, lock, req.Outcome); err != nil {
		return nil, err
	}
	if err := m.k.v1NoteBuilderTx(ctx, height); err != nil {
		return nil, err
	}
	return &types.MsgResolveMaterialDisputeResponse{}, emitTypedEvent(ctx, &types.EventV1MaterialDisputeResolved{
		TaskId: v1CloneBytes(req.TaskId), Worker: lock.Worker, ReporterVerifier: req.ReporterVerifier, Outcome: req.Outcome,
		ObservedBundleHash: v1CloneBytes(req.ObservedBundleHash), UsedKeyFingerprint: v1CloneBytes(req.UsedKeyFingerprint),
	})
}

func (k Keeper) v1HasUnavailableReport(ctx context.Context, taskKey types.TaskKey, reporter string) (bool, error) {
	rows, _, err := k.v1TaskReports(ctx, taskKey)
	if err != nil {
		return false, err
	}
	for _, report := range rows {
		if report.Reporter == reporter && report.Reason == types.DataUnavailableReasonV1_DATA_UNAVAILABLE_REASON_V1_BUILDER_UNAVAILABLE {
			return true, nil
		}
	}
	return false, nil
}

// v1ReportCheckVersion handles CHECK_VERSION_UNSUPPORTED: the Verifier's
// software does not know the bundle check version frozen on the panel. Its seat
// is vacated without a miss; it says nothing about the material.
func (m msgServer) v1ReportCheckVersion(ctx context.Context, taskKey types.TaskKey, reporter V1DataUnavailableReporter, lock types.MaterialLockState, height uint64) error {
	if reporter.Stage == types.V1DataUnavailableStageV1_V1_DATA_UNAVAILABLE_STAGE_V1_PANEL {
		panel, err := m.k.V1C3.Panel.Get(ctx, taskKey)
		if err != nil {
			return err
		}
		vote, found, err := m.k.v1GetVote(ctx, taskKey, reporter.Operator)
		if err != nil {
			return err
		}
		if !found || !v1IsOccupant(panel, vote) {
			return status.Error(codes.PermissionDenied, "the signer's seat is not open")
		}
		params, _, err := m.k.v1C3TaskParams(ctx, taskKey)
		if err != nil {
			return err
		}
		oldDue := panel.NextDueHeight
		vote.Missed = true
		if err := m.k.v1ReleaseSeat(ctx, &vote); err != nil {
			return err
		}
		if err := m.k.v1SetVote(ctx, vote); err != nil {
			return err
		}
		panel.SeatOccupants[vote.SeatIndex] = ""
		if err := m.k.v1ActivateBackups(ctx, &panel, params, height); err != nil {
			return err
		}
		if err := m.k.v1RefreshRevealOpen(ctx, &panel, height); err != nil {
			return err
		}
		if err := m.k.v1SavePanel(ctx, panel, oldDue); err != nil {
			return err
		}
	}
	return emitTypedEvent(ctx, &types.EventV1DataUnavailableReported{
		TaskId: v1CloneBytes(taskKey), Reporter: reporter.Operator,
		Reason: types.DataUnavailableReasonV1_DATA_UNAVAILABLE_REASON_V1_CHECK_VERSION_UNSUPPORTED, Height: height,
		Stage: reporter.Stage, HolderBuilder: lock.HolderBuilder, MaterialLockedHeight: lock.LockedHeight,
	})
}

// v1ReferenceMaterialFault concludes HARD_REJECT once
// material_fault_min_references different reference Verifiers found the
// committed bundle invalid. Fewer than that decide nothing.
func (k Keeper) v1ReferenceMaterialFault(ctx context.Context, taskKey types.TaskKey, params types.TaskParamsV1) error {
	rows, _, err := k.v1TaskReports(ctx, taskKey)
	if err != nil {
		return err
	}
	var operators []string
	for _, report := range rows {
		if report.Stage == types.V1DataUnavailableStageV1_V1_DATA_UNAVAILABLE_STAGE_V1_REFERENCE &&
			report.Reason == types.DataUnavailableReasonV1_DATA_UNAVAILABLE_REASON_V1_WORKER_EVIDENCE_INVALID {
			operators = append(operators, report.Reporter)
		}
	}
	if uint32(len(operators)) < params.Verification.MaterialFaultMinReferences {
		return nil
	}
	panel, err := k.V1C3.Panel.Get(ctx, taskKey)
	if err != nil {
		return err
	}
	_, reference, err := k.v1PanelFees(ctx, panel)
	if err != nil {
		return err
	}
	// One arbitration fee, shared by those who ruled.
	var fees []V1VerifierFee
	for _, operator := range operators {
		fee, err := k.v1VerifierFee(ctx, operator, reference/uint64(len(operators)))
		if err != nil {
			return err
		}
		fees = append(fees, fee)
	}
	conclusion := types.AuditConclusionV1_AUDIT_CONCLUSION_V1_HARD_REJECT
	if err := emitTypedEvent(ctx, &types.EventV1PanelConcluded{
		TaskId: v1CloneBytes(panel.TaskId), Conclusion: conclusion, ByReference: true, ReferenceOperator: operators[0],
	}); err != nil {
		return err
	}
	return k.ApplyV1AuditConclusion(ctx, panel.TaskId, V1AuditOutcome{Conclusion: conclusion, Fees: fees})
}

// ---- conclusions ------------------------------------------------------------------

// v1UnresolvedOutcome is the outcome of an audit that ended without a result
// on a locked material. byReference is set when a reference Verifier reported
// it unavailable. An order whose billing quantity is in dispute is billed the
// smaller of the two figures if a Task Builder reported one, and refunded
// otherwise.
func (k Keeper) v1UnresolvedOutcome(ctx context.Context, taskKey types.TaskKey) (outcome V1AuditOutcome, byReference bool, err error) {
	outcome.Conclusion = types.AuditConclusionV1_AUDIT_CONCLUSION_V1_UNVERIFIED_TIMEOUT
	if !k.v1MaterialByWorker(ctx, taskKey) {
		return outcome, false, nil
	}
	meta, err := k.V1.AuditMeta.Get(ctx, taskKey)
	if err != nil {
		return outcome, false, err
	}
	rows, _, err := k.v1TaskReports(ctx, taskKey)
	if err != nil {
		return outcome, false, err
	}
	reason := types.V1MaterialUnavailableReasonV1_V1_MATERIAL_UNAVAILABLE_REASON_V1_UNSPECIFIED
	if meta.TriggerKind == types.AuditTriggerKindV1_AUDIT_TRIGGER_KIND_V1_BILLING_PENDING && !meta.HasBuilderAttestation {
		reason = types.V1MaterialUnavailableReasonV1_V1_MATERIAL_UNAVAILABLE_REASON_V1_BILLING_DISPUTED
	}
	for _, report := range rows {
		switch report.Reason {
		case types.DataUnavailableReasonV1_DATA_UNAVAILABLE_REASON_V1_WORKER_EVIDENCE_INVALID:
			reason = types.V1MaterialUnavailableReasonV1_V1_MATERIAL_UNAVAILABLE_REASON_V1_FAULT_UNCONFIRMED
		case types.DataUnavailableReasonV1_DATA_UNAVAILABLE_REASON_V1_BUILDER_UNAVAILABLE:
			if reason != types.V1MaterialUnavailableReasonV1_V1_MATERIAL_UNAVAILABLE_REASON_V1_FAULT_UNCONFIRMED {
				reason = types.V1MaterialUnavailableReasonV1_V1_MATERIAL_UNAVAILABLE_REASON_V1_UNREACHABLE
			}
			byReference = byReference || report.Stage == types.V1DataUnavailableStageV1_V1_DATA_UNAVAILABLE_STAGE_V1_REFERENCE
		}
	}
	if reason != types.V1MaterialUnavailableReasonV1_V1_MATERIAL_UNAVAILABLE_REASON_V1_UNSPECIFIED {
		outcome = v1MaterialUnavailable(reason)
	}
	return outcome, byReference, nil
}

func v1MaterialUnavailable(reason types.V1MaterialUnavailableReasonV1) V1AuditOutcome {
	return V1AuditOutcome{Conclusion: types.AuditConclusionV1_AUDIT_CONCLUSION_V1_MATERIAL_UNAVAILABLE, UnavailableReason: reason}
}

// v1NoMaterialOutcome is the outcome of an audit whose material never came.
func (k Keeper) v1NoMaterialOutcome(ctx context.Context, taskKey types.TaskKey) V1AuditOutcome {
	if k.v1MaterialByWorker(ctx, taskKey) {
		return v1MaterialUnavailable(types.V1MaterialUnavailableReasonV1_V1_MATERIAL_UNAVAILABLE_REASON_V1_NOT_REGISTERED)
	}
	return V1AuditOutcome{Conclusion: types.AuditConclusionV1_AUDIT_CONCLUSION_V1_WORKER_MATERIAL_EXPIRED}
}

// v1EscalationReturnSlot gives an order of an escalation that concluded
// MATERIAL_UNAVAILABLE back: it proved nothing, so another order takes its
// place. An escalation past its supplement phases counts it as resolved.
func (k Keeper) v1EscalationReturnSlot(ctx context.Context, worker types.AddrKey, escalation types.MinerEscalationState, params types.TaskParamsV1, height uint64) error {
	draining := escalation.Phase == types.EscalationPhaseV1_ESCALATION_PHASE_V1_DRAIN
	if draining && escalation.Extensions >= params.Verification.EscalationExtensionsMax {
		return k.v1AdvanceEscalation(ctx, worker, escalation, params, height)
	}
	if escalation.DrawnOrders > 0 {
		escalation.DrawnOrders--
	}
	if draining {
		return k.v1ExtendEscalation(ctx, worker, escalation, params, height)
	}
	return k.V1C2.Escalation.Set(ctx, worker, escalation)
}

// v1ExtendEscalation opens one more supplement phase.
func (k Keeper) v1ExtendEscalation(ctx context.Context, worker types.AddrKey, escalation types.MinerEscalationState, params types.TaskParamsV1, height uint64) error {
	deadline, overflow := checkedHeightAdd(height, params.Verification.EscalationSupplementBlocks)
	if overflow {
		return errorsmod.Wrap(types.ErrInvariantBroken, "escalation deadline overflows")
	}
	escalation.Extensions++
	escalation.Phase, escalation.PhaseDeadlineHeight = types.EscalationPhaseV1_ESCALATION_PHASE_V1_SUPPLEMENT, deadline
	if err := k.v1SetEscalation(ctx, worker, escalation); err != nil {
		return err
	}
	return emitTypedEvent(ctx, &types.EventMinerEscalationProbeNeeded{
		Worker: escalation.Worker, EscalationId: escalation.EscalationId,
		MissingOrders: escalation.TargetOrders - min(escalation.DrawnOrders, escalation.TargetOrders), PhaseDeadlineHeight: deadline,
	})
}
