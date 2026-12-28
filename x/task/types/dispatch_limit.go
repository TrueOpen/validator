package types

import "fmt"

// Bounds of the recent dispatch limits (x/task/keeper/dispatch_limit.go).
const (
	// MaxDispatchLimitTerms equals the bound of the Hub part.
	MaxDispatchLimitTerms = 16
	// MaxModelEnvPauses bounds the ended pauses kept of one pair. The two earliest
	// are joined when there are more, which only makes a pause look longer.
	MaxModelEnvPauses = 16
)

func validateDispatchLimitGenesis(gs GenesisState) error {
	if len(gs.DispatchLimitTerms) > MaxDispatchLimitTerms {
		return fmt.Errorf("more than %d dispatch limit terms", MaxDispatchLimitTerms)
	}
	for i, terms := range gs.DispatchLimitTerms {
		if i > 0 && terms.Height < gs.DispatchLimitTerms[i-1].Height {
			return fmt.Errorf("dispatch limit terms are out of order")
		}
	}
	pairs := make(map[string]struct{}, len(gs.ModelEnvPauseHistories))
	for _, row := range gs.ModelEnvPauseHistories {
		key := string(row.ModelId) + "\x00" + row.EnvClassId
		if _, known := pairs[key]; known || len(row.ModelId) != Hash32Len || row.EnvClassId == "" || len(row.Pauses) > MaxModelEnvPauses {
			return fmt.Errorf("invalid pause history of model %x and environment class %q", row.ModelId, row.EnvClassId)
		}
		pairs[key] = struct{}{}
		for i, pause := range row.Pauses {
			if pause.EndHeight < pause.StartHeight || i > 0 && pause.EndHeight < row.Pauses[i-1].EndHeight ||
				pause.Reason != V1BacklogPauseReasonReference && pause.Reason != V1BacklogPauseReasonUncovered {
				return fmt.Errorf("invalid pause of model %x and environment class %q", row.ModelId, row.EnvClassId)
			}
		}
	}
	return nil
}
