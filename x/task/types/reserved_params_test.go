package types

import (
	"testing"

	"github.com/stretchr/testify/require"

	shared "github.com/TrueOpen/node/x/shared/types"
)

// A body with a parameter of a rule that this version does not have is refused at
// every schema version. The version that adds the rule removes its fields here.
func TestReservedParametersAreRefused(t *testing.T) {
	require.NoError(t, DefaultTaskParamsV2().Validate())
	for name, set := range map[string]func(*TaskParamsV1){
		"246":         func(p *TaskParamsV1) { p.Verification.TimeoutFaultRule = 1 },
		"247":         func(p *TaskParamsV1) { p.Verification.MaterialPauseBlocks = 1 },
		"248":         func(p *TaskParamsV1) { p.Verification.MaterialPauseWindowBlocks = 1 },
		"249":         func(p *TaskParamsV1) { p.Verification.MaterialPauseMaxBlocks = 1 },
		"251":         func(p *TaskParamsV1) { p.Verification.MaxRefusedReceiptRecordsPerPeriod = 1 },
		"dispatch 33": func(p *TaskParamsV1) { p.Dispatch.UnbondingClaimExclusionHeight = 1 },
		"dispatch 34": func(p *TaskParamsV1) { p.Dispatch.WorkerClaimWindowBlocks = 1 },
		"dispatch 35": func(p *TaskParamsV1) { p.Dispatch.MaxWorkerClaimsPerWindow = 1 },
		"fee 16":      func(p *TaskParamsV1) { p.Fee.QuotaRetryIntervalBlocks = 1 },
	} {
		for _, schema := range []uint32{TaskParamsSchemaVersionV2, TaskParamsSchemaVersionV3} {
			params := DefaultTaskParamsV2()
			params.SchemaVersion = schema
			if schema == TaskParamsSchemaVersionV3 {
				for _, amount := range []**shared.Amount{
					&params.Verification.DefaultFloorTierAmount, &params.Verification.AuditPoolTargetReserve,
					&params.Verification.AuditPoolAutoTopupMaxPerBlock, &params.Verification.AuditPoolTreasuryMinReserve,
				} {
					zero := shared.NewAmount(0)
					*amount = &zero
				}
			}
			set(&params)
			require.ErrorContains(t, params.Validate(), "not supported", name)
		}
	}
}

func TestReservedGenesisIsRefused(t *testing.T) {
	require.NoError(t, GenesisState{}.refuseReservedGenesis())
	require.Error(t, GenesisState{WorkerRefusedReceiptCounts: []WorkerRefusedReceiptCountState{{}}}.refuseReservedGenesis())
	require.Error(t, GenesisState{RefusedReceiptTaskIds: [][]byte{{1}}}.refuseReservedGenesis())
}
