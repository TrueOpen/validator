package types

import (
	"fmt"

	"github.com/TrueOpen/node/x/shared/modulekit"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// DefaultGenesis is the state of a chain that has issued nothing. A chain with
// the native token writes its allocations and first-period amounts explicitly.
func DefaultGenesis() *GenesisState {
	zero := shared.NewAmount(0)
	return &GenesisState{
		Params:     DefaultParams(),
		ParamsMeta: EmissionParamsMetaState{ParamsVersion: 1},
		MintLedger: MintLedger{GenesisMinted: zero, SupplySideMinted: zero, BuilderSideMinted: zero},
		Bucket: BucketState{
			Water: zero, SupplySideStandard: zero, BuilderSideStandard: zero, ValidatorFloor: zero,
		},
		OverflowVault: OverflowVaultState{Balance: zero, SpentInYear: zero, SpentTotal: zero},

		ValidatorCashPool: ValidatorCashPoolState{Balance: zero},
	}
}

// Totals reads the ledger into the checked form of the mint limits.
func (l MintLedger) Totals() (MintTotals, error) {
	var totals MintTotals
	for _, part := range []struct {
		name   string
		amount shared.Amount
		out    *uint64
	}{
		{"genesis_minted", l.GenesisMinted, &totals.Genesis},
		{"supply_side_minted", l.SupplySideMinted, &totals.SupplySide},
		{"builder_side_minted", l.BuilderSideMinted, &totals.BuilderSide},
	} {
		value, err := shared.ParseAmount(part.amount)
		if err != nil {
			return MintTotals{}, fmt.Errorf("mint_ledger.%s: %w", part.name, err)
		}
		*part.out = value
	}
	return totals, totals.Validate()
}

// Ledger is the stored form of the totals.
func (t MintTotals) Ledger() MintLedger {
	return MintLedger{
		GenesisMinted:     shared.NewAmount(t.Genesis),
		SupplySideMinted:  shared.NewAmount(t.SupplySide),
		BuilderSideMinted: shared.NewAmount(t.BuilderSide),
	}
}

// Total is everything ever minted. It cannot wrap for validated totals.
func (t MintTotals) Total() uint64 { return t.Genesis + t.SupplySide + t.BuilderSide }

// Issued reports whether the state holds anything but parameters, which a
// chain without the native token must not have.
func (gs GenesisState) Issued() bool {
	totals, err := gs.MintLedger.Totals()
	return err != nil || totals != (MintTotals{}) || gs.Bucket.GenesisDay != 0 ||
		!isZero(gs.ValidatorCashPool.Balance) ||
		len(gs.BuilderPayees)+len(gs.RewardBalances)+len(gs.RewardSweeps)+len(gs.ValidatorDayRewards)+
			len(gs.RewardClaimCursors)+len(gs.ValidatorCashBalances)+len(gs.PendingWhitelist)+
			len(gs.VestingGrants)+len(gs.DayRecords)+len(gs.DayModelFlows)+len(gs.DayPayeeWeights)+
			len(gs.DayDispatchFlows)+len(gs.DayModelSamples)+len(gs.DayPayerSamples)+len(gs.DayClawbacks)+
			len(gs.Whitelist)+len(gs.SubsidyPayers) != 0
}

func isZero(amount shared.Amount) bool {
	value, err := shared.ParseAmount(amount)
	return err == nil && value == 0
}

// ValidateBuilderPayees requires one payee per builder category, ascending. A
// chain with the native token cannot start without them.
func (gs GenesisState) ValidateBuilderPayees() error {
	categories := []BuilderCategory{
		BuilderCategory_BUILDER_CATEGORY_TEAM,
		BuilderCategory_BUILDER_CATEGORY_INVESTOR,
		BuilderCategory_BUILDER_CATEGORY_FOUNDATION,
	}
	if len(gs.BuilderPayees) != len(categories) {
		return fmt.Errorf("builder_payees must hold one row for each of the %d categories", len(categories))
	}
	for i, payee := range gs.BuilderPayees {
		if payee.Category != categories[i] {
			return fmt.Errorf("builder_payees[%d]: category must be %s", i, categories[i])
		}
		if _, err := shared.CanonicalBech32Address("payee_address", payee.PayeeAddress); err != nil {
			return fmt.Errorf("builder_payees[%d]: %w", i, err)
		}
		if payee.PendingPayeeAddress == "" {
			continue
		}
		if _, err := shared.CanonicalBech32Address("pending_payee_address", payee.PendingPayeeAddress); err != nil {
			return fmt.Errorf("builder_payees[%d]: %w", i, err)
		}
	}
	return nil
}

// Validate checks what does not need the store. Duplicate keys and addresses
// are checked when the rows are imported.
func (gs GenesisState) Validate() error {
	if err := gs.Params.Validate(); err != nil {
		return fmt.Errorf("params: %w", err)
	}
	if err := gs.validateLimitRows(); err != nil {
		return err
	}
	if gs.ParamsMeta.ParamsVersion == 0 {
		return fmt.Errorf("params_meta.params_version must be positive")
	}
	if (gs.NextParams == nil) != (gs.NextParamsMeta == nil) {
		return fmt.Errorf("next_params and next_params_meta must be set together")
	}
	if gs.NextParams != nil {
		if err := gs.NextParams.Validate(); err != nil {
			return fmt.Errorf("next_params: %w", err)
		}
		if gs.NextParamsMeta.ParamsVersion != gs.ParamsMeta.ParamsVersion+1 {
			return fmt.Errorf("next_params_meta.params_version must follow params_meta.params_version")
		}
	} else if gs.NextValidatorFloor != nil {
		return fmt.Errorf("next_validator_floor needs next_params")
	}
	if _, err := gs.MintLedger.Totals(); err != nil {
		return err
	}
	if len(gs.BuilderPayees) != 0 {
		if err := gs.ValidateBuilderPayees(); err != nil {
			return err
		}
	}
	for i, row := range gs.DayClawbacks {
		if err := row.Validate(); err != nil {
			return fmt.Errorf("day_clawbacks[%d]: %w", i, err)
		}
	}
	for i, record := range gs.DayRecords {
		aside := record.Status == DayStatus_DAY_STATUS_SET_ASIDE
		if aside && (record.SetAside == nil || (record.ClosedHeight == 0 && record.SetAside.Bucket == nil)) {
			return fmt.Errorf("day_records[%d]: day %d was set aside without what it needs to be settled", i, record.Day)
		}
		if record.SetAside != nil && record.Status == DayStatus_DAY_STATUS_OPEN {
			return fmt.Errorf("day_records[%d]: day %d is open and was set aside", i, record.Day)
		}
	}
	return modulekit.ValidateAmounts(gs)
}
