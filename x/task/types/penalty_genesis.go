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
	return nil
}
