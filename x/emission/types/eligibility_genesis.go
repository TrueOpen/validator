package types

import (
	"fmt"

	shared "github.com/TrueOpen/node/x/shared/types"
)

// validateLimitRows checks the rows the limits of open days read. Duplicates are found
// when the rows are imported.
func (gs GenesisState) validateLimitRows() error {
	for i, row := range gs.NodeWeightShares {
		if len(row.ModelId) != 32 || row.SharePpb == 0 || row.SharePpb > ShareDenominator {
			return fmt.Errorf("node_weight_shares[%d] needs a model of 32 bytes and a share in [1, %d]", i, ShareDenominator)
		}
		if _, err := shared.CanonicalBech32Address("worker_address", row.WorkerAddress); err != nil {
			return fmt.Errorf("node_weight_shares[%d]: %w", i, err)
		}
	}
	for i, row := range gs.DayModelPoolWeights {
		if len(row.ModelId) != 32 || row.TotalWeight == 0 {
			return fmt.Errorf("day_model_pool_weights[%d] needs a model of 32 bytes and a positive total", i)
		}
	}
	for i, row := range gs.NodeDayBonds {
		if _, err := shared.CanonicalBech32Address("worker_address", row.WorkerAddress); err != nil {
			return fmt.Errorf("node_day_bonds[%d]: %w", i, err)
		}
		if _, err := shared.ParseAmount(row.Bond); err != nil {
			return fmt.Errorf("node_day_bonds[%d]: bond: %w", i, err)
		}
	}
	return nil
}
