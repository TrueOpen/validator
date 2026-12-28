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
	return gs.validateRecordDays()
}

func (gs GenesisState) validateRecordDays() error {
	days := make(map[uint64]bool, len(gs.DayRecords))
	for _, record := range gs.DayRecords {
		days[record.Day] = true
	}
	for i, row := range gs.NodeRecordDayFlows {
		if !days[row.Day] {
			return fmt.Errorf("node_record_day_flows[%d]: day %d has no record", i, row.Day)
		}
		if row.RecordDay > row.Day || row.Day-row.RecordDay > RecordLagDays {
			return fmt.Errorf("node_record_day_flows[%d]: record day %d does not fit day %d", i, row.RecordDay, row.Day)
		}
		if _, err := shared.CanonicalBech32Address("operator_address", row.OperatorAddress); err != nil {
			return fmt.Errorf("node_record_day_flows[%d]: %w", i, err)
		}
		amount, err := shared.ParseAmount(row.Amount)
		if err != nil {
			return fmt.Errorf("node_record_day_flows[%d]: amount: %w", i, err)
		}
		counted, err := shared.ParseAmount(row.CountedAmount)
		if err != nil {
			return fmt.Errorf("node_record_day_flows[%d]: counted_amount: %w", i, err)
		}
		if row.InferenceWeight > amount || counted > amount {
			return fmt.Errorf("node_record_day_flows[%d]: a part exceeds the amount %d", i, amount)
		}
	}
	for i, row := range gs.DayCheckFees {
		if len(row.ModelId) != 32 || row.ProfileVersion == 0 || row.Weight == 0 || row.ExcludedWeight > row.Weight {
			return fmt.Errorf("day_check_fees[%d] needs a model of 32 bytes, a profile version, and a weight with its excluded part", i)
		}
		for _, address := range []struct{ name, value string }{{"worker_address", row.WorkerAddress}, {"checker_address", row.CheckerAddress}} {
			if _, err := shared.CanonicalBech32Address(address.name, address.value); err != nil {
				return fmt.Errorf("day_check_fees[%d]: %w", i, err)
			}
		}
	}
	return nil
}
