package types

import "fmt"

// ValidateV1C3Genesis checks the C3 rows of a genesis on their own: keys are
// unique, ids below the sequence, every seat belongs to a panel, and the
// per-row fields are consistent. The in-flight counts and the indexes are
// rebuilt at import and are not part of the genesis.
func ValidateV1C3Genesis(gs V1PanelGenesisState) error {
	panels := map[string]V1PanelAssignmentState{}
	queuedPairs := map[string]bool{}
	for _, panel := range gs.Panels {
		if len(panel.TaskId) != Hash32Len || len(panel.ModelId) != Hash32Len || panel.Worker == "" {
			return fmt.Errorf("V1 panel task_id, model_id and worker are required")
		}
		if _, seen := panels[string(panel.TaskId)]; seen {
			return fmt.Errorf("V1 panel task_id is repeated")
		}
		if panel.Stage == V1PanelStageV1_V1_PANEL_STAGE_V1_UNSPECIFIED || panel.Stage == V1PanelStageV1_V1_PANEL_STAGE_V1_CLOSED {
			return fmt.Errorf("V1 panel stage is not an open stage")
		}
		if len(panel.SeatOccupants) != len(panel.SeatIsReference) || len(panel.SeatOccupants) > V1PanelPrimarySeats ||
			len(panel.PrimaryVerifiers) != len(panel.PrimaryIsReference) || len(panel.BackupIndActivated) != len(panel.BackupIndependentVerifiers) {
			return fmt.Errorf("V1 panel seat lists disagree")
		}
		if (panel.Stage == V1PanelStageV1_V1_PANEL_STAGE_V1_REFERENCE) != panel.AwaitingReferenceArb {
			return fmt.Errorf("V1 panel reference flag and stage disagree")
		}
		// step_seed_height alone is a panel waiting for its seed (round 2 N1).
		if len(panel.StepSeed) == 0 {
			if panel.StepSeedDegraded {
				return fmt.Errorf("V1 panel step seed degraded flag without a step seed")
			}
		} else if len(panel.StepSeed) != Hash32Len || panel.StepSeedHeight == 0 {
			return fmt.Errorf("V1 panel step seed must be Hash32 with its anchor height")
		}
		switch panel.DrawRule {
		case V1PanelDrawRuleSampled:
			if panel.QueuedHeight != 0 || panel.DrawCount != 0 || panel.RetryAtHeight != 0 {
				return fmt.Errorf("V1 panel drawn when sampled carries round draw fields")
			}
		case V1PanelDrawRuleRounds:
			if panel.Stage != V1PanelStageV1_V1_PANEL_STAGE_V1_AWAITING_ASSIGNMENT {
				if panel.QueuedHeight != 0 || panel.RetryAtHeight != 0 {
					return fmt.Errorf("seated V1 panel carries draw queue fields")
				}
			} else if panel.QueuedHeight == 0 {
				if panel.DrawCount != 0 || panel.RetryAtHeight != 0 || panel.ReferenceRequestedHeight != 0 ||
					panel.ReferenceArbDeadlineHeight != 0 || panel.NextDueHeight != 0 {
					return fmt.Errorf("unqueued V1 panel carries draw wait fields")
				}
			} else {
				queuedPairs[string(V1PanelPairID(panel.ModelId, panel.RequiredEnvClassId))] = true
			}
		default:
			return fmt.Errorf("V1 panel draw_rule %d is invalid", panel.DrawRule)
		}
		panels[string(panel.TaskId)] = panel
	}
	seats := map[string]bool{}
	heldInReference := map[string]bool{}
	for _, vote := range gs.Votes {
		panel, ok := panels[string(vote.TaskId)]
		if !ok || vote.Verifier == "" {
			return fmt.Errorf("V1 panel seat has no panel")
		}
		key := string(vote.TaskId) + "/" + vote.Verifier
		if seats[key] {
			return fmt.Errorf("V1 panel seat is repeated")
		}
		seats[key] = true
		if int(vote.SeatIndex) >= V1PanelPrimarySeats || (vote.Revealed && len(vote.CommitHash) != Hash32Len && !V1VoteOnMaterial(vote)) {
			return fmt.Errorf("V1 panel seat index or commit is invalid")
		}
		// Package B: on a panel sent to the reference group by a
		// WORKER_EVIDENCE_INVALID report the reporter keeps its slot.
		evidenceHold := panel.ReferenceArbReason == ReferenceArbReasonV1_REFERENCE_ARB_REASON_V1_WORKER_EVIDENCE_INVALID
		if vote.HoldsInflight && (vote.Revealed || vote.Missed || (panel.Stage == V1PanelStageV1_V1_PANEL_STAGE_V1_REFERENCE && !evidenceHold)) {
			return fmt.Errorf("V1 panel seat holds an in-flight slot it released")
		}
		if vote.HoldsInflight && panel.Stage == V1PanelStageV1_V1_PANEL_STAGE_V1_REFERENCE {
			if heldInReference[string(vote.TaskId)] {
				return fmt.Errorf("V1 panel in the reference group holds more than one in-flight slot")
			}
			heldInReference[string(vote.TaskId)] = true
		}
	}
	seenBacklog := map[string]bool{}
	for _, backlog := range gs.Backlogs {
		key := string(backlog.ModelId) + "/" + backlog.EnvClassId
		if len(backlog.ModelId) != Hash32Len || seenBacklog[key] {
			return fmt.Errorf("V1 backlog key is invalid or repeated")
		}
		seenBacklog[key] = true
	}
	seenStanding := map[string]bool{}
	for _, standing := range gs.Standings {
		if standing.Verifier == "" || seenStanding[standing.Verifier] {
			return fmt.Errorf("V1 Verifier standing is invalid or repeated")
		}
		seenStanding[standing.Verifier] = true
		if len(standing.MissedPeriods_30D) > V1VerifierLedgerEntriesMax || len(standing.WrongVoteHeights_90D) > V1VerifierLedgerEntriesMax ||
			len(standing.UnrevealedCommitPeriods_90D) > V1VerifierLedgerEntriesMax || len(standing.WrongVotes_90D) > V1VerifierLedgerEntriesMax {
			return fmt.Errorf("V1 Verifier standing ledger is too long")
		}
	}
	seenPenalty := map[uint64]bool{}
	for _, penalty := range gs.PendingPenalties {
		if penalty.PenaltyId == 0 || penalty.PenaltyId >= gs.Seq.NextPenaltyId || seenPenalty[penalty.PenaltyId] {
			return fmt.Errorf("V1 Verifier penalty id %d is invalid or repeated", penalty.PenaltyId)
		}
		seenPenalty[penalty.PenaltyId] = true
		if penalty.Verifier == "" || penalty.SlashBps == 0 || penalty.SlashBps > BasisPointsMaximum || penalty.ExecuteAtHeight == 0 {
			return fmt.Errorf("V1 Verifier penalty %d is invalid", penalty.PenaltyId)
		}
		if err := (penaltyWait{
			penalty.FixedAmount, penalty.WaitingSinceHeight, penalty.HeldByAddress, penalty.ManualHold, penalty.HoldUsed, penalty.Extended, penalty.LockReduced, penalty.LockReleased,
		}).validate(); err != nil {
			return fmt.Errorf("V1 Verifier penalty %d: %w", penalty.PenaltyId, err)
		}
	}
	if len(gs.ReferenceVerifiers) > V1MaxReferenceVerifiers {
		return fmt.Errorf("at most %d reference Verifiers", V1MaxReferenceVerifiers)
	}
	seenRef := map[string]bool{}
	for _, ref := range gs.ReferenceVerifiers {
		if ref.OperatorAddress == "" || seenRef[ref.OperatorAddress] {
			return fmt.Errorf("reference Verifier is invalid or repeated")
		}
		seenRef[ref.OperatorAddress] = true
	}
	seenExempt := map[string]bool{}
	for _, validator := range gs.ExemptValidators {
		if validator.ValidatorAddress == "" || seenExempt[validator.ValidatorAddress] {
			return fmt.Errorf("exempt validator is invalid or repeated")
		}
		seenExempt[validator.ValidatorAddress] = true
	}
	seenEnv := map[string]bool{}
	for _, env := range gs.OperatorEnvClasses {
		if env.OperatorAddress == "" || env.EnvClassId == "" || seenEnv[env.OperatorAddress] {
			return fmt.Errorf("operator environment class is invalid or repeated")
		}
		seenEnv[env.OperatorAddress] = true
	}
	seenTask := map[string]bool{}
	for _, frozen := range gs.TaskEnvClasses {
		if len(frozen.TaskId) != Hash32Len || seenTask[string(frozen.TaskId)] {
			return fmt.Errorf("frozen task environment class is invalid or repeated")
		}
		seenTask[string(frozen.TaskId)] = true
	}
	seenSnapshot := map[string]bool{}
	for _, snapshot := range gs.PoolSnapshots {
		key := fmt.Sprintf("%x/%s/%d", snapshot.ModelId, snapshot.EnvClassId, snapshot.Height)
		if len(snapshot.ModelId) != Hash32Len || snapshot.EnvClassId == "" || seenSnapshot[key] ||
			len(snapshot.Entries) > V1MaxVerifiersPerEnvClass {
			return fmt.Errorf("V1 pool snapshot is invalid or repeated")
		}
		seenSnapshot[key] = true
		for _, entry := range snapshot.Entries {
			if entry.OperatorAddress == "" || entry.Capacity == 0 {
				return fmt.Errorf("V1 pool snapshot entry is invalid")
			}
		}
	}
	seenRound := map[string]bool{}
	for _, round := range gs.DrawRounds {
		if len(round.ModelId) != Hash32Len || round.EnvClassId == "" || len(round.EnvClassId) > V1MaxEnvClassIDBytes || round.AnchorHeight == 0 ||
			len(round.Entries) > V1MaxVerifiersPerEnvClass {
			return fmt.Errorf("V1 panel draw round is invalid")
		}
		pair := string(V1PanelPairID(round.ModelId, round.EnvClassId))
		if seenRound[pair] {
			return fmt.Errorf("V1 panel draw round pair is repeated")
		}
		seenRound[pair] = true
		if !queuedPairs[pair] {
			return fmt.Errorf("V1 panel draw round has no queued panel")
		}
		if (len(round.ResumeAfterTaskId) == 0) != (round.ResumeAfterQueuedHeight == 0) ||
			(len(round.ResumeAfterTaskId) != 0 && len(round.ResumeAfterTaskId) != Hash32Len) {
			return fmt.Errorf("V1 panel draw round resume cursor is invalid")
		}
		seenEntry := map[string]bool{}
		for _, entry := range round.Entries {
			if entry.OperatorAddress == "" || entry.Capacity == 0 || !entry.Idle || seenEntry[entry.OperatorAddress] {
				return fmt.Errorf("V1 panel draw round entry is invalid")
			}
			seenEntry[entry.OperatorAddress] = true
		}
	}
	return nil
}

// V1VoteOnMaterial reports whether a seat voted by reporting the locked material
// invalid: it made no commitment and measured nothing.
func V1VoteOnMaterial(vote V1PanelVoteState) bool {
	return vote.Revealed && !vote.Missed && len(vote.CommitHash) == 0 &&
		vote.SampleVerdict == V1SampleVerdictV1_V1_SAMPLE_VERDICT_V1_HARD_REJECT &&
		vote.BillingCheckVerdict == BillingCheckVerdictV1_BILLING_CHECK_VERDICT_V1_UNSPECIFIED
}
