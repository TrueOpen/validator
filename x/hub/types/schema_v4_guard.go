package types

import (
	"fmt"

	shared "github.com/TrueOpen/node/x/shared/types"
)

// requireNoSchemaV4State refuses rows that only Hub parameter schema version 4
// gives a meaning. No code here reads them, so importing one would silently
// drop a deposit, a bond floor, or the time an unbonding entry matures at.
func requireNoSchemaV4State(gs GenesisState) error {
	refuse := func(field string) error {
		return fmt.Errorf("%s needs a schema_version this binary does not support", field)
	}
	if len(gs.TreasurySpendRecords) != 0 || gs.TreasurySpendYear != nil || gs.NextTreasurySpendSequence != 0 {
		return refuse("treasury_spend_records")
	}
	for _, unbonding := range gs.ServiceUnbondings {
		if unbonding.MatureTime != 0 {
			return refuse("service_unbondings.mature_time")
		}
	}
	for _, bond := range gs.ServiceBonds {
		if len(bond.BondFloorSnapshots) != 0 {
			return refuse("service_bonds.bond_floor_snapshots")
		}
	}
	unset := func(amount shared.Amount) bool { return amount.AtomicUnits == "" || amount.AtomicUnits == "0" }
	for _, model := range gs.Models {
		if !unset(model.RegistrationDeposit) || model.RegistrationDepositStatus != ModelRegistrationDepositStatus_MODEL_REGISTRATION_DEPOSIT_STATUS_UNSPECIFIED {
			return refuse("models.registration_deposit")
		}
	}
	for _, model := range gs.Models {
		if model.StatusSinceTime != 0 || model.StatusSource == ModelStatusSource_MODEL_STATUS_SOURCE_PROPOSER {
			return refuse("models.status_since_time")
		}
	}
	for _, summary := range gs.SlashSummaries {
		if !unset(summary.BootstrapDebit) {
			return refuse("slash_summaries.bootstrap_debit")
		}
	}
	return nil
}
