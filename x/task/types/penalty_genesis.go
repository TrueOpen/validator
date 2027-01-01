package types

import (
	"fmt"

	shared "github.com/TrueOpen/node/x/shared/types"
)

// IsEmpty reports a state without any row.
func (g PenaltyRulesGenesisState) IsEmpty() bool { return g.Size() == 0 }

// Validate checks the rows of the penalty rules.
func (g PenaltyRulesGenesisState) Validate() error {
	if len(g.EmissionRevocations)+len(g.RevocationAnchors)+len(g.GatewayFaultPayClaims)+len(g.QuotaOvercharges) != 0 {
		return fmt.Errorf("penalty_rules has rows of a rule that is not supported")
	}
	for i, row := range g.DayStartHeights {
		if row.Height == 0 || i > 0 && (row.Day <= g.DayStartHeights[i-1].Day || row.Height <= g.DayStartHeights[i-1].Height) {
			return fmt.Errorf("day_start_heights[%d] is not in order", i)
		}
	}
	for i, row := range g.InferTimeoutPauses {
		if _, err := shared.CanonicalBech32Address("worker_address", row.WorkerAddress); err != nil {
			return fmt.Errorf("infer_timeout_pauses[%d]: %w", i, err)
		}
		for j, entry := range row.Entries {
			if _, err := shared.CanonicalBech32Address("gateway_address", entry.GatewayAddress); err != nil {
				return fmt.Errorf("infer_timeout_pauses[%d].entries[%d]: %w", i, j, err)
			}
			if len(entry.TaskId) != 32 {
				return fmt.Errorf("infer_timeout_pauses[%d].entries[%d].task_id must have 32 bytes", i, j)
			}
			if entry.Height == 0 || j > 0 && entry.Height < row.Entries[j-1].Height {
				return fmt.Errorf("infer_timeout_pauses[%d].entries[%d] is not in order", i, j)
			}
		}
	}
	for i, row := range g.PenaltyHoldCounts {
		if _, err := shared.CanonicalBech32Address("authority_address", row.AuthorityAddress); err != nil || row.ExpiredTotal == 0 {
			return fmt.Errorf("penalty_hold_counts[%d] is invalid", i)
		}
	}
	for i, row := range g.MaterialPauses {
		if _, err := shared.CanonicalBech32Address("worker_address", row.WorkerAddress); err != nil {
			return fmt.Errorf("material_pauses[%d]: %w", i, err)
		}
		if row.LastPauseBlocks == 0 || row.LastPauseBlocks > materialPauseMaximum || !shared.IsBlockHeightV1(row.RepeatUntilHeight) || row.PausedUntilHeight > row.RepeatUntilHeight {
			return fmt.Errorf("material_pauses[%d] is invalid", i)
		}
		// Only if it began under freeze_rule 1 or with fault_pause_rules, and gone once the stop was undone.
		if len(row.TaskId) == 0 {
			if row.PausedHeight != 0 || row.PreviousPauseBlocks != 0 || row.PreviousRepeatUntilHeight != 0 {
				return fmt.Errorf("material_pauses[%d] names no order", i)
			}
		} else if len(row.TaskId) != Hash32Len || row.PausedHeight == 0 || row.PausedHeight >= row.RepeatUntilHeight ||
			row.PreviousPauseBlocks > materialPauseMaximum || (row.PreviousPauseBlocks == 0) != (row.PreviousRepeatUntilHeight == 0) ||
			(row.PreviousRepeatUntilHeight != 0 && !shared.IsBlockHeightV1(row.PreviousRepeatUntilHeight)) {
			return fmt.Errorf("material_pauses[%d] has a malformed stop", i)
		}
	}
	return nil
}

// penaltyWait is what a pending penalty of a Worker and one of a Verifier have in
// common.
type penaltyWait struct {
	fixed                                         *shared.Amount
	since                                         uint64
	heldBy                                        string
	manualHold, used, extended, reduced, released bool
}

func (p penaltyWait) validate() error {
	if p.fixed != nil {
		if _, err := shared.ParseAmount(*p.fixed); err != nil {
			return fmt.Errorf("fixed_amount: %w", err)
		}
	}
	if p.heldBy != "" {
		if _, err := shared.CanonicalBech32Address("held_by_address", p.heldBy); err != nil {
			return err
		}
	}
	switch {
	case p.reduced && p.fixed == nil:
		return fmt.Errorf("lock_reduced needs a fixed_amount")
	case p.reduced && p.released:
		return fmt.Errorf("lock_reduced and lock_released exclude each other")
	case p.since == 0 && (p.reduced || p.released || p.extended || p.used):
		return fmt.Errorf("it had a wait that has no waiting_since_height")
	case p.heldBy != "" && (!p.manualHold || !p.used):
		return fmt.Errorf("held_by_address without a hold")
	}
	return nil
}
