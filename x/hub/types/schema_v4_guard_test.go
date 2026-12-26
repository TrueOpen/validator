package types

import (
	"testing"

	"github.com/stretchr/testify/require"

	shared "github.com/TrueOpen/node/x/shared/types"
)

func TestGenesisRefusesSchemaV4State(t *testing.T) {
	require.NoError(t, requireNoSchemaV4State(*DefaultGenesis()))
	require.NoError(t, requireNoSchemaV4State(GenesisState{
		Models: []ModelState{{RegistrationDeposit: shared.NewAmount(0)}}, SlashSummaries: []SlashSummaryState{{}},
	}))
	for name, state := range map[string]GenesisState{
		"spend record":    {TreasurySpendRecords: []TreasurySpendRecordState{{Sequence: 1}}},
		"spend year":      {TreasurySpendYear: &TreasurySpendYearState{}},
		"spend sequence":  {NextTreasurySpendSequence: 1},
		"mature time":     {ServiceUnbondings: []UnbondingState{{MatureTime: 1}}},
		"bond floor":      {ServiceBonds: []ServiceBondState{{BondFloorSnapshots: []BondFloorSnapshotV1{{}}}}},
		"model deposit":   {Models: []ModelState{{RegistrationDeposit: shared.NewAmount(1)}}},
		"status time":     {Models: []ModelState{{StatusSinceTime: 1}}},
		"proposer delist": {Models: []ModelState{{StatusSource: ModelStatusSource_MODEL_STATUS_SOURCE_PROPOSER}}},
		"bootstrap debit": {SlashSummaries: []SlashSummaryState{{BootstrapDebit: shared.NewAmount(1)}}},
	} {
		t.Run(name, func(t *testing.T) {
			require.ErrorContains(t, requireNoSchemaV4State(state), "schema_version")
		})
	}
}
