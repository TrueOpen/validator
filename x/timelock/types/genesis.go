package types

import "fmt"

// DefaultGenesis is an empty queue.
func DefaultGenesis() *GenesisState {
	return &GenesisState{
		Params:          DefaultParams(),
		ParamsMeta:      TimelockParamsMetaState{ParamsVersion: 1},
		NextOperationId: 1,
	}
}

// Validate checks the parameters and the operation ids.
func (gs GenesisState) Validate() error {
	if err := gs.Params.Validate(); err != nil {
		return fmt.Errorf("params: %w", err)
	}
	if gs.ParamsMeta.ParamsVersion == 0 {
		return fmt.Errorf("params_meta.params_version must be positive")
	}
	if gs.NextOperationId == 0 {
		return fmt.Errorf("next_operation_id must be positive")
	}
	for i, operation := range gs.Operations {
		if operation.Id == 0 || operation.Id >= gs.NextOperationId {
			return fmt.Errorf("operations[%d]: id must be in [1, next_operation_id)", i)
		}
		if _, known := OperationStatus_name[int32(operation.Status)]; !known || operation.Status == OperationStatus_OPERATION_STATUS_UNSPECIFIED {
			return fmt.Errorf("operations[%d]: status is invalid", i)
		}
	}
	return nil
}
