package types

import (
	"fmt"

	shared "github.com/TrueOpen/node/x/shared/types"
)

// validateSchemaV4State checks the rows Hub parameter schema version 4 adds.
// Below it nothing reads them, so importing one would silently drop a deposit, a
// bond floor, or the time an unbonding entry matures at.
func validateSchemaV4State(gs GenesisState) error {
	if !gs.Params.EconomicsEnabled() {
		return requireNoSchemaV4State(gs)
	}
	for _, model := range gs.Models {
		if model.StatusSinceTime == 0 {
			return fmt.Errorf("model %x status_since_time must be set", model.ModelId)
		}
	}
	return validateTreasurySpendRecords(gs)
}

func validateTreasurySpendRecords(gs GenesisState) error {
	var total, version uint64
	for index, record := range gs.TreasurySpendRecords {
		amount, err := shared.ParseAmount(record.Amount)
		if err != nil || amount == 0 || record.Sequence != uint64(index)+1 || record.ExecutedHeight == 0 ||
			record.RecipientAddress == "" || !IsTreasuryPurposeCode(record.PurposeCode) ||
			len(record.Memo) == 0 || len(record.Memo) > MaxTreasurySpendMemoBytes ||
			record.TreasuryVersionAfter <= version || record.TreasuryVersionAfter > gs.Treasury.TreasuryVersion {
			return fmt.Errorf("treasury spend record %d is invalid", record.Sequence)
		}
		version = record.TreasuryVersionAfter
		if index > 0 && record.SpendYear != gs.TreasurySpendRecords[index-1].SpendYear {
			if record.SpendYear < gs.TreasurySpendRecords[index-1].SpendYear {
				return fmt.Errorf("treasury spend years must not go back")
			}
			total = 0
		}
		if total, err = checkedSum(total, amount); err != nil {
			return fmt.Errorf("treasury spend year total: %w", err)
		}
	}
	count := len(gs.TreasurySpendRecords)
	if count == 0 {
		if gs.TreasurySpendYear != nil || gs.NextTreasurySpendSequence > 1 {
			return fmt.Errorf("treasury spend totals need their records")
		}
		return nil
	}
	if gs.NextTreasurySpendSequence != uint64(count)+1 || gs.TreasurySpendYear == nil ||
		gs.TreasurySpendYear.SpendYear != gs.TreasurySpendRecords[count-1].SpendYear {
		return fmt.Errorf("treasury spend year or next sequence does not match the records")
	}
	if spent, err := shared.ParseAmount(gs.TreasurySpendYear.SpentAmount); err != nil || spent != total {
		return fmt.Errorf("treasury spend year total does not match the records")
	}
	return nil
}

func requireNoSchemaV4State(gs GenesisState) error {
	refuse := func(field string) error {
		return fmt.Errorf("%s needs Hub schema_version %d", field, HubParamsSchemaVersionV4)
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
	for _, fault := range gs.RoleFaults {
		if fault.RecordedTime != 0 {
			return refuse("role_faults.recorded_time")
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
