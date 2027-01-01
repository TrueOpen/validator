package types

import (
	"fmt"

	shared "github.com/TrueOpen/node/x/shared/types"
)

// ForfeitedRangesMax is how many ranges are kept of a Worker, whatever cheat_tombstone_at is
// now. The oldest two are joined beyond it.
const ForfeitedRangesMax = int(cheatTombstoneAtMaximum)

// validateForfeits checks the penalties under freeze_rule 1: the one of a Worker that is
// executed, what the executed ones cover, and the hits they are for.
func validateForfeits(gs GenesisState, rows FreezeGenesisState) error {
	through := make(map[string][]WorkerForfeitedRangeV1, len(rows.ForfeitedThrough))
	seen := make(map[string]struct{}, len(rows.ForfeitedThrough))
	for i, row := range rows.ForfeitedThrough {
		if err := addWorker(seen, "freeze.forfeited_through", i, row.Worker); err != nil {
			return err
		}
		if len(row.Ranges) == 0 || len(row.Ranges) > ForfeitedRangesMax {
			return fmt.Errorf("freeze.forfeited_through[%d] has no range or too many", i)
		}
		last := uint64(0)
		for _, covered := range row.Ranges {
			if covered.ThroughHeight <= last || covered.FirstSubsidyPeriod > covered.LastSubsidyPeriod {
				return fmt.Errorf("freeze.forfeited_through[%d] has a malformed range", i)
			}
			last = covered.ThroughHeight
		}
		through[row.Worker] = row.Ranges
	}
	effects := make(map[uint64]PendingCheatEffectState)
	executing := 0
	for i, effect := range gs.GetV1Consequences().GetPendingCheatEffects() {
		if effect.BatchHoldApplied || effect.ExecutionFailed || effect.FixedAmount != nil || effect.LockReduced || effect.LockReleased || !ascendingIDs(effect.IncidentIds) {
			return fmt.Errorf("pending_cheat_effects[%d] is not one of freeze_rule %d", i, FreezeRuleHold)
		}
		if effect.Executing {
			executing++
		}
		effects[effect.EffectId] = effect
	}
	seen = make(map[string]struct{}, len(rows.Forfeits))
	for i, row := range rows.Forfeits {
		if err := addWorker(seen, "freeze.forfeits", i, row.Worker); err != nil {
			return err
		}
		effect, found := effects[row.EffectId]
		if !found || !effect.Executing || effect.Worker != row.Worker || effect.ConfirmedHeight != row.ThroughHeight || effect.SlashBps != row.SlashBps || effect.WaitingSinceHeight == 0 {
			return fmt.Errorf("freeze.forfeits[%d] disagrees with its penalty", i)
		}
		if err := validateForfeit(row, effect, through[row.Worker]); err != nil {
			return fmt.Errorf("freeze.forfeits[%d]: %w", i, err)
		}
	}
	if executing != len(rows.Forfeits) {
		return fmt.Errorf("a pending penalty is executed and freeze.forfeits does not have it")
	}
	return validateHits(gs, rows)
}

func validateForfeit(row WorkerForfeitState, effect PendingCheatEffectState, ranges []WorkerForfeitedRangeV1) error {
	covered := false
	for _, one := range ranges {
		if row.ThroughHeight <= one.ThroughHeight {
			covered = row.NextSubsidyPeriod >= one.FirstSubsidyPeriod && row.LastSubsidyPeriod <= one.LastSubsidyPeriod
			break
		}
	}
	if !covered || row.StartedHeight == 0 || row.NextSubsidyPeriod > row.LastSubsidyPeriod+1 {
		return fmt.Errorf("what it covers is malformed")
	}
	none := row.Cursor.Period == 0 && len(row.Cursor.TaskId) == 0
	valid := false
	switch row.Phase {
	case ForfeitPhaseV1_FORFEIT_PHASE_V1_ORDERS:
		switch row.Cursor.Stage {
		case SettlementSweepStageV1_SETTLEMENT_SWEEP_STAGE_V1_BATCHES:
			valid = true
		case SettlementSweepStageV1_SETTLEMENT_SWEEP_STAGE_V1_HELD_PAY:
			valid = row.Cursor.Period == 0
		case SettlementSweepStageV1_SETTLEMENT_SWEEP_STAGE_V1_CASE_ORDERS:
			valid = none
		}
		valid = valid && effect.NextAttemptHeight == 0
	case ForfeitPhaseV1_FORFEIT_PHASE_V1_BOND:
		valid = row.Cursor.Stage == 0 && none && effect.NextAttemptHeight != 0
	}
	if !valid || row.Cursor.CaseId != 0 || (len(row.Cursor.TaskId) != 0 && len(row.Cursor.TaskId) != Hash32Len) {
		return fmt.Errorf("its phase and cursor disagree")
	}
	forfeited, err := shared.ParseAmount(row.ForfeitedAmount)
	if err != nil {
		return err
	}
	repaid, err := shared.ParseAmount(row.RepaidAmount)
	if err == nil && repaid > forfeited {
		err = fmt.Errorf("it repaid more than it forfeited")
	}
	return err
}

// validateHits checks the fields of the sporadic hits and of the gray reviews and watches
// that name probes and cases.
func validateHits(gs GenesisState, rows FreezeGenesisState) error {
	cases := make(map[uint64]string)
	for _, review := range rows.ReviewCases {
		if review.Kind == SettlementReviewKindV1_SETTLEMENT_REVIEW_KIND_V1_CONVICTION {
			cases[review.CaseId] = review.Worker
		}
	}
	for i, hits := range gs.GetV1Consequences().GetMinerSporadicHits() {
		for _, hit := range hits.Hits {
			if !ascendingTasks(hit.ProbeTaskIds) || (hit.ReviewCaseId != 0 && (!hit.Consumed || cases[hit.ReviewCaseId] != hits.Worker)) {
				return fmt.Errorf("miner_sporadic_hits[%d] has a malformed hit", i)
			}
		}
	}
	for i, review := range gs.GetV1Consequences().GetMinerGrayReviews() {
		if !ascendingTasks(review.BadProbeTaskIds) {
			return fmt.Errorf("miner_gray_reviews[%d].bad_probe_task_ids are malformed", i)
		}
	}
	for i, watch := range gs.GetV1Consequences().GetMinerGrayWatches() {
		if !ascendingTasks(watch.BadProbeTaskIds) {
			return fmt.Errorf("miner_gray_watches[%d].bad_probe_task_ids are malformed", i)
		}
	}
	return nil
}

func ascendingIDs(ids []uint64) bool {
	for i := range ids {
		if i > 0 && ids[i] <= ids[i-1] {
			return false
		}
	}
	return true
}

func ascendingTasks(ids [][]byte) bool {
	for i := range ids {
		if len(ids[i]) != Hash32Len || (i > 0 && string(ids[i]) <= string(ids[i-1])) {
			return false
		}
	}
	return true
}
