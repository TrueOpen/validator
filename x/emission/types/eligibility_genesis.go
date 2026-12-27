package types

import (
	"fmt"

	shared "github.com/TrueOpen/node/x/shared/types"
)

// validateLimitRows checks the rows the limits of open days read. Duplicates are found
// when the rows are imported.
func (gs GenesisState) validateLimitRows() error {
	type nodeDay struct {
		day    uint64
		worker string
	}
	models := map[nodeDay]uint64{}
	for i, row := range gs.NodeWeightShares {
		if err := validateLimitRow(row.ModelId, row.WorkerAddress); err != nil {
			return fmt.Errorf("node_weight_shares[%d]: %w", i, err)
		}
		models[nodeDay{row.Day, row.WorkerAddress}]++
	}
	for i, row := range gs.NodeWeightShares {
		// A share is stored times the models the node served at the read, and each of them
		// has a row on the day.
		if served := models[nodeDay{row.Day, row.WorkerAddress}]; row.SharePpb == 0 || (row.SharePpb-1)/ShareDenominator >= served {
			return fmt.Errorf("node_weight_shares[%d]: share_ppb %d does not fit a node with %d models", i, row.SharePpb, served)
		}
	}
	for i, row := range gs.DayModelPoolWeights {
		if len(row.ModelId) != 32 || row.TotalWeight == 0 {
			return fmt.Errorf("day_model_pool_weights[%d] needs a model of 32 bytes and a positive total", i)
		}
	}
	for i, row := range gs.NodeDayBonds {
		if err := validateLimitRow(nil, row.WorkerAddress); err != nil {
			return fmt.Errorf("node_day_bonds[%d]: %w", i, err)
		}
	}
	for i, row := range gs.DayNodeQuotas {
		if row.ValueBpsOfBond == 0 {
			return fmt.Errorf("day_node_quotas[%d]: value_bps_of_bond must be positive", i)
		}
	}
	return nil
}

func validateLimitRow(modelID []byte, worker string) error {
	if modelID != nil && len(modelID) != 32 {
		return fmt.Errorf("model_id must have 32 bytes")
	}
	_, err := shared.CanonicalBech32Address("worker_address", worker)
	return err
}
