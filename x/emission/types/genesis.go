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
		len(gs.VestingGrants)+len(gs.DayRecords)+len(gs.DayModelFlows)+len(gs.DayPayeeWeights)+
			len(gs.DayDispatchFlows)+len(gs.DayModelSamples)+len(gs.DayPayerSamples)+
			len(gs.Whitelist)+len(gs.SubsidyPayers) != 0
}

// Validate checks what does not need the store. Duplicate keys and addresses
// are checked when the rows are imported.
func (gs GenesisState) Validate() error {
	if err := gs.Params.Validate(); err != nil {
		return fmt.Errorf("params: %w", err)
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
	return modulekit.ValidateAmounts(gs)
}
