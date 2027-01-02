package keeper

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	errorsmod "cosmossdk.io/errors"
	storetypes "cosmossdk.io/store/types"
	sdk "github.com/cosmos/cosmos-sdk/types"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// V1 protocol, C3: deadlines, the majority count and the verification fees of a
// panel.

// v1JudgeSnapshot freezes the judge configuration of a model (M1).
func (k Keeper) v1JudgeSnapshot(ctx context.Context, modelID []byte) (types.V1JudgeSnapshotV1, error) {
	hub, ok := k.v1Hub()
	if !ok {
		return types.V1JudgeSnapshotV1{}, fmt.Errorf("the Hub keeper does not support the V1 audit")
	}
	config, found, err := hub.GetModelAuditConfig(ctx, modelID)
	if err != nil {
		return types.V1JudgeSnapshotV1{}, err
	}
	return types.V1JudgeSnapshotOf(config, found), nil
}

// v1PanelJudgeConfig derives the judge of a task: the judge configuration
// frozen on its panel when the task was sampled (M1) and the frozen
// profile's metric specification.
func (k Keeper) v1PanelJudgeConfig(ctx context.Context, panel types.V1PanelAssignmentState) (types.V1JudgeConfig, error) {
	if panel.Judge == nil {
		return types.V1JudgeConfig{}, errorsmod.Wrap(types.ErrInvariantBroken, "V1 panel without a frozen judge configuration")
	}
	core, err := k.TaskCore.Get(ctx, types.NewTaskKey(panel.TaskId))
	if err != nil {
		return types.V1JudgeConfig{}, err
	}
	profile, found := k.hubKeeper.GetProfileState(sdk.UnwrapSDKContext(ctx), core.ModelId, core.ProfileVersion)
	if !found {
		return types.V1JudgeConfig{}, fmt.Errorf("frozen profile is unavailable")
	}
	snapshot := profile.ExecutionSnapshot
	cfg := types.V1JudgeConfigFromSnapshot(*panel.Judge, snapshot.VerificationProfile.Metrics, snapshot.VerificationThresholds)
	// I8: the frozen profile's judgment function selects the logprob judgment.
	cfg.AnomalyBudget = shared.IsAnomalyBudgetJudgment(snapshot.VerificationProfile.JudgmentFunctionVersion)
	return cfg, nil
}

func v1SampleOf(vote types.V1PanelVoteState) types.V1Sample {
	return types.V1Sample{
		MetricSummary: vote.MetricSummary, PrimaryMetrics: vote.PrimaryMetricsFp_1E6,
		IsolatedPositionBreach: vote.IsolatedPositionBreach, BillingCheckVerdict: vote.BillingCheckVerdict,
		VerifiedBillingUnits: vote.VerifiedBillingUnits, IsReference: vote.IsReference,
		MaterialInvalid: types.V1VoteOnMaterial(vote),
	}
}

// v1PanelDue handles a panel whose next deadline has come.
func (k Keeper) v1PanelDue(ctx context.Context, taskKey types.TaskKey, dueHeight, height uint64) error {
	panel, err := k.V1C3.Panel.Get(ctx, taskKey)
	if errIsNotFound(err) {
		return k.V1C3.PanelDue.Remove(ctx, types.NewDeadlineIndexKey(dueHeight, taskKey))
	}
	if err != nil {
		return err
	}
	if panel.NextDueHeight != dueHeight {
		// A stale index entry.
		return k.V1C3.PanelDue.Remove(ctx, types.NewDeadlineIndexKey(dueHeight, taskKey))
	}
	params, _, err := k.v1C3TaskParams(ctx, taskKey)
	if err != nil {
		return err
	}
	if v1StepSeedPending(panel) {
		// Waiting for the step seed: no window runs yet (CHAINFIX1 round 2).
		return k.v1PanelSeedDue(ctx, panel, taskKey, params, height)
	}
	oldDue := panel.NextDueHeight
	// Verifier-side outage pause (C1): the window moves by the pause, or the
	// task closes without fault once the pause outruns the allowance.
	due, outcome, err := k.V1ExtendVerifierSideWindow(ctx, taskKey, panel.NextDueHeight)
	if err != nil {
		return err
	}
	switch outcome {
	case V1WindowExtended:
		shift := due - panel.NextDueHeight
		if err := k.v1ShiftPanelDeadlines(ctx, &panel, shift); err != nil {
			return err
		}
		return k.v1SavePanel(ctx, panel, oldDue)
	case V1WindowUnverifiedTimeout:
		return k.v1PanelConcludeUnverified(ctx, panel, false)
	}
	switch panel.Stage {
	case types.V1PanelStageV1_V1_PANEL_STAGE_V1_AWAITING_ASSIGNMENT:
		return k.v1PanelUnresolved(ctx, panel, types.V1PanelUnresolvedReasonV1_V1_PANEL_UNRESOLVED_REASON_V1_NO_SEATS)
	case types.V1PanelStageV1_V1_PANEL_STAGE_V1_REFERENCE:
		return k.v1PanelConcludeUnverified(ctx, panel, true)
	case types.V1PanelStageV1_V1_PANEL_STAGE_V1_VERIFYING:
	default:
		panel.NextDueHeight = 0
		return k.v1SavePanel(ctx, panel, oldDue)
	}
	if !panel.EarlyRevealOpen {
		votes, err := k.v1PanelVotes(ctx, panel.TaskId)
		if err != nil {
			return err
		}
		for _, vote := range votes {
			if v1IsOccupant(panel, vote) && len(vote.CommitHash) == 0 && !vote.Revealed && vote.CommitDeadlineHeight <= height {
				if err := k.v1MissSeat(ctx, &panel, vote, params, height); err != nil {
					return err
				}
			}
		}
		if panel.BackupCommitDeadlineHeight == 0 || height < panel.BackupCommitDeadlineHeight {
			// The primary commit deadline: wake substitutes for the seats
			// vacated now. Past the substitute deadline nobody is woken.
			if err := k.v1ActivateBackups(ctx, &panel, params, height); err != nil {
				return err
			}
		}
		if panel.BackupCommitDeadlineHeight > height {
			// A substitute (woken now, or earlier by a false material
			// report) is still inside its commit window.
			panel.NextDueHeight = panel.BackupCommitDeadlineHeight
			return k.v1SavePanel(ctx, panel, oldDue)
		}
		if err := k.v1OpenReveals(ctx, &panel, height); err != nil {
			return err
		}
		if err := k.v1SavePanel(ctx, panel, oldDue); err != nil {
			return err
		}
		return k.v1PanelMaybeResolve(ctx, taskKey, height, false)
	}
	return k.v1PanelMaybeResolve(ctx, taskKey, height, true)
}

// v1ShiftPanelDeadlines moves every open deadline of a panel by shift.
func (k Keeper) v1ShiftPanelDeadlines(ctx context.Context, panel *types.V1PanelAssignmentState, shift uint64) error {
	for _, deadline := range []*uint64{&panel.PrimaryCommitDeadlineHeight, &panel.BackupCommitDeadlineHeight,
		&panel.VerifyDeadlineHeight, &panel.ReferenceArbDeadlineHeight, &panel.NextDueHeight} {
		if *deadline == 0 {
			continue
		}
		next, overflow := checkedHeightAdd(*deadline, shift)
		if overflow {
			return errorsmod.Wrap(types.ErrInvariantBroken, "extended panel deadline overflows")
		}
		*deadline = next
	}
	votes, err := k.v1PanelVotes(ctx, panel.TaskId)
	if err != nil {
		return err
	}
	for _, vote := range votes {
		if vote.CommitDeadlineHeight == 0 || len(vote.CommitHash) != 0 || vote.Missed {
			continue
		}
		next, overflow := checkedHeightAdd(vote.CommitDeadlineHeight, shift)
		if overflow {
			return errorsmod.Wrap(types.ErrInvariantBroken, "extended commit deadline overflows")
		}
		vote.CommitDeadlineHeight = next
		if err := k.v1SetVote(ctx, vote); err != nil {
			return err
		}
	}
	return nil
}

// v1PanelMaybeResolve aggregates the panel once every committed seat has
// revealed, or at the verify deadline (final): a committed seat that did not
// reveal is then judged by R3-01 / R4-1.
func (k Keeper) v1PanelMaybeResolve(ctx context.Context, taskKey types.TaskKey, height uint64, final bool) error {
	panel, err := k.V1C3.Panel.Get(ctx, taskKey)
	if err != nil {
		return err
	}
	if panel.Stage != types.V1PanelStageV1_V1_PANEL_STAGE_V1_VERIFYING || !panel.EarlyRevealOpen {
		return nil
	}
	params, _, err := k.v1C3TaskParams(ctx, taskKey)
	if err != nil {
		return err
	}
	votes, err := k.v1PanelVotes(ctx, panel.TaskId)
	if err != nil {
		return err
	}
	var revealed, unrevealed []types.V1PanelVoteState
	for _, vote := range votes {
		switch {
		case vote.Revealed:
			revealed = append(revealed, vote)
		case len(vote.CommitHash) != 0 && !vote.Missed:
			unrevealed = append(unrevealed, vote)
		}
	}
	if !final && len(unrevealed) > 0 {
		return nil
	}
	// I4 item 4: the reveal that completes the panel (or the verify deadline)
	// concludes the audit: aggregation, faults, waking substitutes or the
	// settlement and the seat fees. That work is bounded (at most 5 vote rows,
	// 6 fees, ledgers trimmed to 64) and runs under an infinite gas meter, so
	// the closing reveal does not pay for the whole panel and no reveal has to
	// reserve gas for a close its simulation cannot see. Everything above (the
	// reveal itself and the decision to close) stays metered.
	return v1RunUnmetered(ctx, func(ctx context.Context) error {
		return k.v1PanelResolve(ctx, panel, params, revealed, unrevealed, height)
	})
}

// v1PanelResolve is the closing half of v1PanelMaybeResolve: every committed
// seat revealed (or the deadline passed, final).
func (k Keeper) v1PanelResolve(ctx context.Context, panel types.V1PanelAssignmentState, params types.TaskParamsV1,
	revealed, unrevealed []types.V1PanelVoteState, height uint64,
) error {
	cfg, err := k.v1PanelJudgeConfig(ctx, panel)
	if err != nil {
		return err
	}
	samples := make([]types.V1Sample, len(revealed))
	verdicts := make([]types.V1SampleVerdictV1, len(revealed))
	for i, vote := range revealed {
		samples[i], verdicts[i] = v1SampleOf(vote), vote.SampleVerdict
	}
	meta, err := k.V1.AuditMeta.Get(ctx, types.NewTaskKey(panel.TaskId))
	if err != nil {
		return err
	}
	billed := meta.TriggerKind == types.AuditTriggerKindV1_AUDIT_TRIGGER_KIND_V1_BILLING_PENDING && !meta.RecheckOpen
	agg := cfg.AggregateV1Panel(samples, verdicts, billed)
	excused, err := k.v1PanelExcused(ctx, panel)
	if err != nil {
		return err
	}
	// H4: a commit that never had a block to reveal in is no fault.
	noRevealWindow := panel.RevealOpenHeight >= panel.VerifyDeadlineHeight
	// R3-01 (a)-(d) with R4-1: an unrevealed commit is escalated only when
	// the other reveals deviate or their billing checks disagree; too few
	// reveals alone, or a tier split alone, is a miss.
	for _, vote := range unrevealed {
		vote.Missed = true
		if v1IsOccupant(panel, vote) {
			panel.SeatOccupants[vote.SeatIndex] = ""
		}
		if err := k.v1ReleaseSeat(ctx, &vote); err != nil {
			return err
		}
		if err := k.v1SetVote(ctx, vote); err != nil {
			return err
		}
		if excused || vote.IsReference || noRevealWindow {
			continue
		}
		if err := k.v1FaultUnrevealed(ctx, vote.Verifier, panel.TaskId, agg.Disagree, params, height); err != nil {
			return err
		}
	}
	if !agg.Conclude {
		return k.v1PanelNoMajority(ctx, panel, params, agg.Short, height)
	}
	if billed && agg.Verdict == types.V1SampleVerdictV1_V1_SAMPLE_VERDICT_V1_PASS {
		// Such an order is concluded by the votes that agree on its quantity: nobody
		// else is paid for it. agg.Units is the smallest figure among them.
		revealed = slices.DeleteFunc(revealed, func(vote types.V1PanelVoteState) bool {
			return vote.VerifiedBillingUnits < agg.Units || vote.VerifiedBillingUnits-agg.Units > cfg.Deviation.TolVerifiedBillingUnits
		})
	}
	return k.v1PanelConclude(ctx, panel, types.V1ConclusionOf(agg.Verdict), v1VotesPaid(revealed, agg.Verdict), "", agg.Units)
}

// v1VotesPaid is the votes that earn the seat fee: those on the side of the verdict. GRAY
// and HARD_REJECT are one side.
func v1VotesPaid(votes []types.V1PanelVoteState, verdict types.V1SampleVerdictV1) []types.V1PanelVoteState {
	const pass = types.V1SampleVerdictV1_V1_SAMPLE_VERDICT_V1_PASS
	return v1SeatsPaid(slices.DeleteFunc(slices.Clone(votes), func(vote types.V1PanelVoteState) bool {
		return (vote.SampleVerdict == pass) != (verdict == pass)
	}))
}

// v1SeatsPaid is the votes that are paid when there are more than the panel fee has
// parts: the first panel by seat, then the substitute.
func v1SeatsPaid(votes []types.V1PanelVoteState) []types.V1PanelVoteState {
	slices.SortStableFunc(votes, func(a, b types.V1PanelVoteState) int {
		if a.IsBackup != b.IsBackup {
			if b.IsBackup {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.SeatIndex, b.SeatIndex)
	})
	return votes[:min(len(votes), types.V1PanelPrimarySeats)]
}

// v1PanelUnresolved ends a task that got no seats in time, or whose votes gave no
// majority with the substitute heard. The Worker is paid as for any task that nobody
// could verify, and no seat is.
func (k Keeper) v1PanelUnresolved(ctx context.Context, panel types.V1PanelAssignmentState, reason types.V1PanelUnresolvedReasonV1) error {
	votes, err := k.v1PanelVotes(ctx, panel.TaskId)
	if err != nil {
		return err
	}
	valid := uint32(0)
	for _, vote := range votes {
		if vote.Revealed {
			valid++
		}
	}
	if err := k.v1BacklogReferenceTimeout(ctx, panel.ModelId, panel.RequiredEnvClassId); err != nil {
		return err
	}
	if err := emitTypedEvent(ctx, &types.EventV1PanelUnresolved{
		TaskId: v1CloneBytes(panel.TaskId), Worker: panel.Worker, ModelId: v1CloneBytes(panel.ModelId), EnvClassId: panel.RequiredEnvClassId,
		ValidVotes: valid, Reason: reason,
	}); err != nil {
		return err
	}
	return k.v1PanelConcludeUnverified(ctx, panel, false)
}

// v1PanelConcludeUnverified closes a task as UNVERIFIED_TIMEOUT: the panel came to no
// result, a task of the reference stage was not arbitrated in time (fromReference),
// or the outage outran the extension allowance. Nobody is judged a wrong voter,
// and no seat is paid: no vote is on the side of a conclusion. Under
// material_lock_rule 1 it may conclude MATERIAL_UNAVAILABLE instead, which does not pay
// the Worker either (v1UnresolvedOutcome).
func (k Keeper) v1PanelConcludeUnverified(ctx context.Context, panel types.V1PanelAssignmentState, fromReference bool) error {
	outcome, refReported, err := k.v1UnresolvedOutcome(ctx, types.NewTaskKey(panel.TaskId))
	if err != nil {
		return err
	}
	unavailable := outcome.Conclusion == types.AuditConclusionV1_AUDIT_CONCLUSION_V1_MATERIAL_UNAVAILABLE
	// A reference group that reported the material did not stay silent.
	if fromReference && !refReported {
		if err := k.v1BacklogReferenceTimeout(ctx, panel.ModelId, panel.RequiredEnvClassId); err != nil {
			return err
		}
	}
	if unavailable {
		if err := emitTypedEvent(ctx, &types.EventV1PanelConcluded{TaskId: v1CloneBytes(panel.TaskId), Conclusion: outcome.Conclusion}); err != nil {
			return err
		}
		return k.ApplyV1AuditConclusion(ctx, panel.TaskId, outcome)
	}
	return k.v1PanelConclude(ctx, panel, types.AuditConclusionV1_AUDIT_CONCLUSION_V1_UNVERIFIED_TIMEOUT, nil, "", 0)
}

// v1PanelConclude pays the seats and, when referenceOperator is set, the
// reference arbitration, and applies the conclusion through C1. The panel
// is released by the conclusion hook (OnAuditClosed).
func (k Keeper) v1PanelConclude(ctx context.Context, panel types.V1PanelAssignmentState, conclusion types.AuditConclusionV1,
	paid []types.V1PanelVoteState, referenceOperator string, units uint64,
) error {
	slot, reference, err := k.v1PanelFees(ctx, panel)
	if err != nil {
		return err
	}
	var fees []V1VerifierFee
	for _, vote := range paid {
		fee, err := k.v1VerifierFee(ctx, vote.Verifier, slot)
		if err != nil {
			return err
		}
		fees = append(fees, fee)
	}
	if referenceOperator != "" {
		fee, err := k.v1VerifierFee(ctx, referenceOperator, reference)
		if err != nil {
			return err
		}
		fees = append(fees, fee)
	}
	if err := emitTypedEvent(ctx, &types.EventV1PanelConcluded{
		TaskId: v1CloneBytes(panel.TaskId), Conclusion: conclusion, ByReference: referenceOperator != "", ReferenceOperator: referenceOperator,
	}); err != nil {
		return err
	}
	if err := k.ApplyV1AuditConclusion(ctx, panel.TaskId, V1AuditOutcome{Conclusion: conclusion, VerifiedUnits: units, Fees: fees}); err != nil {
		return err
	}
	// When settlement is held for a missing billing check, OnAuditClosed waits
	// for the hold to end (heldCheckerFees may still read the panel and its
	// revealed votes). Release any in-flight slots, standing substitutes,
	// queues and due entries now so the held panel takes no more work.
	taskKey := types.NewTaskKey(panel.TaskId)
	stillOpen, err := k.V1C3.Panel.Get(ctx, taskKey)
	if errIsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	return k.v1QuietenHeldPanel(ctx, taskKey, stillOpen)
}

func (k Keeper) v1QuietenHeldPanel(ctx context.Context, taskKey types.TaskKey, panel types.V1PanelAssignmentState) error {
	height, err := currentBlockHeight(ctx)
	if err != nil {
		return err
	}
	params, _, err := k.v1C3TaskParams(ctx, taskKey)
	if err != nil {
		return err
	}
	votes, err := k.v1PanelVotes(ctx, panel.TaskId)
	if err != nil {
		return err
	}
	for _, vote := range votes {
		if vote.HoldsInflight {
			if err := k.v1ReleaseSeat(ctx, &vote); err != nil {
				return err
			}
			if err := k.v1SetVote(ctx, vote); err != nil {
				return err
			}
		}
	}
	for _, substitute := range v1PanelSubstitutes(panel) {
		if err := k.v1UnindexSubstitute(ctx, panel.TaskId, substitute); err != nil {
			return err
		}
	}
	if err := k.V1C3.AssignQueue.Remove(ctx, types.NewV1PanelQueueKey(panel)); err != nil {
		return err
	}
	if err := k.v1RoundForget(ctx, panel); err != nil {
		return err
	}
	oldDue := panel.NextDueHeight
	if panel.Stage == types.V1PanelStageV1_V1_PANEL_STAGE_V1_REFERENCE || panel.ReferenceRequestedHeight != 0 {
		backlog, err := k.v1Backlog(ctx, panel.ModelId, panel.RequiredEnvClassId)
		if err != nil {
			return err
		}
		if err := k.v1BacklogReferenceLeave(ctx, &backlog, true, params, height); err != nil {
			return err
		}
		if err := k.v1SetBacklog(ctx, backlog); err != nil {
			return err
		}
	}
	panel.Stage = types.V1PanelStageV1_V1_PANEL_STAGE_V1_AWAITING_MATERIAL
	panel.AwaitingReferenceArb = false
	panel.ReferenceRequestedHeight, panel.ReferenceArbDeadlineHeight, panel.NextDueHeight = 0, 0, 0
	panel.QueuedHeight, panel.RetryAtHeight = 0, 0
	panel.BackupReferenceVerifier, panel.BackupRefActivated = "", false
	panel.BackupIndependentVerifiers, panel.BackupIndActivated = nil, nil
	return k.v1SavePanel(ctx, panel, oldDue)
}

// v1VerifierFee is one seat or arbitration fee, paid to the operator's
// revenue recipient when it set one.
func (k Keeper) v1VerifierFee(ctx context.Context, operator string, gross uint64) (V1VerifierFee, error) {
	beneficiary := operator
	if hub, err := k.v1C3Hub(); err == nil {
		bond, exists, err := hub.V1VerifierBond(ctx, operator)
		if err != nil {
			return V1VerifierFee{}, err
		}
		if exists && bond.RevenueRecipientAddress != "" {
			beneficiary = bond.RevenueRecipientAddress
		}
	}
	return V1VerifierFee{Verifier: operator, Beneficiary: beneficiary, Gross: gross}, nil
}

// v1PanelFees computes the gross seat fee S_slot and the reference
// arbitration fee V_ref of a task (C1 §3.4):
//
//	W      = the Worker's gross for the whole receipt at the task's price, in the
//	         units that price applies to (v1PayableUnits)
//	S_slot = floor(floor(W * eff_panel_verify_ratio_bps / 10000) / 3)
//	V_ref  = floor(3 * S_slot * reference_arb_fee_bps_of_panel / 10000)
//
// eff_panel_verify_ratio_bps is the model's panel_verify_ratio_bps, or
// floor(verify_ratio_bps * 10000 / tier3_audit_rate_bps) when it is 0, at
// most ModelAuditPanelVerifyRatioMaxBps (50,000) either way (L2).
func (k Keeper) v1PanelFees(ctx context.Context, panel types.V1PanelAssignmentState) (slot, reference uint64, err error) {
	taskKey := types.NewTaskKey(panel.TaskId)
	params, _, err := k.v1C3TaskParams(ctx, taskKey)
	if err != nil {
		return 0, 0, err
	}
	infer, err := k.ReadInferReceipt(ctx, taskKey)
	if err != nil {
		return 0, 0, err
	}
	budget, err := k.TaskBudget.Get(ctx, taskKey)
	if err != nil {
		return 0, 0, err
	}
	core, err := k.TaskCore.Get(ctx, taskKey)
	if err != nil {
		return 0, 0, err
	}
	// A speech receipt counts milliseconds; the bid prices the order's work units.
	payable, err := v1PayableUnits(core.TaskType, budget, infer.GeneratedTokenCount, infer.GeneratedTokenCount)
	if err != nil {
		return 0, 0, err
	}
	gross, err := v1ReceiptGross(payable, budget)
	if err != nil {
		return 0, 0, err
	}
	ratio := uint64(0)
	if hub, ok := k.v1Hub(); ok {
		if config, found, err := hub.GetModelAuditConfig(ctx, panel.ModelId); err != nil {
			return 0, 0, err
		} else if found {
			ratio = uint64(config.PanelVerifyRatioBps)
		}
	}
	if ratio == 0 && params.Verification.Tier3AuditRateBps != 0 {
		ratio = uint64(budget.VerifyRatioBpsSnapshot) * uint64(types.BasisPointsMaximum) / uint64(params.Verification.Tier3AuditRateBps)
	}
	ratio = min(ratio, uint64(hubtypes.ModelAuditPanelVerifyRatioMaxBps))
	panelFee, ok := mulDivFloorRound(gross, ratio, uint64(types.BasisPointsMaximum))
	if !ok {
		return 0, 0, errorsmod.Wrap(types.ErrInvariantBroken, "panel fee overflows")
	}
	slot = panelFee / types.V1PanelPrimarySeats
	reference, ok = mulDivFloorRound(slot*types.V1PanelPrimarySeats, uint64(params.Verification.ReferenceArbFeeBpsOfPanel), uint64(types.BasisPointsMaximum))
	if !ok {
		return 0, 0, errorsmod.Wrap(types.ErrInvariantBroken, "reference fee overflows")
	}
	return slot, reference, nil
}

// v1RunUnmetered runs fn under an infinite gas meter (I4 item 4). sdk.Context
// is a value: only the context handed to fn carries the infinite meter, the
// caller's context and meter are unchanged, so gas the caller consumes before
// and after fn is charged as usual and nothing fn consumes reaches the
// transaction's meter. The multistore, event manager and every other field
// are shared, so fn's writes and events are the caller's. Every node runs the
// same fn on the same state, so the gas the transaction reports is the same
// everywhere (deterministic). Only bounded work may run here.
func v1RunUnmetered(ctx context.Context, fn func(context.Context) error) error {
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	return fn(sdk.WrapSDKContext(sdkCtx.WithGasMeter(storetypes.NewInfiniteGasMeter())))
}
