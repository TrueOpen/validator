package types

import (
	"fmt"

	"github.com/TrueOpen/node/x/shared/modulekit"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// DefaultGenesis has no records and allows no mint.
func DefaultGenesis() *GenesisState {
	none := shared.NewAmount(0)
	return &GenesisState{
		Params: DefaultParams(), ParamsMeta: IssuanceParamsMetaState{ParamsVersion: 1},
		Totals:   IssuanceTotals{OpeningSupply: none, Minted: none, Reminted: none, Burned: none},
		DayUsage: IssuanceDayUsage{Amount: none},
	}
}

// Validate recomputes every total from the records. InitGenesis compares them with the
// supply.
func (gs GenesisState) Validate() error {
	if err := modulekit.ValidateAmounts(gs); err != nil {
		return err
	}
	if err := gs.Params.Validate(); err != nil {
		return fmt.Errorf("params: %w", err)
	}
	if gs.ParamsMeta.ParamsVersion == 0 {
		return fmt.Errorf("params_meta.params_version must be positive")
	}
	if err := gs.Pause.validate(); err != nil {
		return fmt.Errorf("pause: %w", err)
	}

	none := shared.NewAmount(0)
	totals := IssuanceTotals{OpeningSupply: gs.Totals.OpeningSupply, Minted: none, Reminted: none, Burned: none}
	today := none
	create := func(total *shared.Amount, amount shared.Amount, time uint64) error {
		value, err := positive(amount)
		if err != nil {
			return err
		}
		if *total, err = Add(*total, value); err != nil {
			return err
		}
		if time/SecondsPerDay == gs.DayUsage.Day {
			today, err = Add(today, value)
		}
		return err
	}

	deposits := make(map[string]struct{}, len(gs.Mints))
	for i, mint := range gs.Mints {
		if err := mint.validate(uint64(i) + 1); err != nil {
			return fmt.Errorf("mints[%d]: %w", i, err)
		}
		if _, ok := deposits[DepositKey(mint.DepositReference)]; ok {
			return fmt.Errorf("mints[%d]: deposit_reference %s is there twice", i, mint.DepositReference)
		}
		deposits[DepositKey(mint.DepositReference)] = struct{}{}
		if err := create(&totals.Minted, mint.Amount, mint.Time); err != nil {
			return fmt.Errorf("mints[%d]: %w", i, err)
		}
		totals.MintCount++
	}

	type withdrawal struct{ address, reference string }
	withdrawals := make(map[withdrawal]struct{}, len(gs.Burns))
	for i, burn := range gs.Burns {
		if err := burn.validate(uint64(i) + 1); err != nil {
			return fmt.Errorf("burns[%d]: %w", i, err)
		}
		key := withdrawal{burn.BurnerAddress, burn.WithdrawalReference}
		if _, ok := withdrawals[key]; ok {
			return fmt.Errorf("burns[%d]: %s used withdrawal_reference %s twice", i, key.address, key.reference)
		}
		withdrawals[key] = struct{}{}
		amount, err := positive(burn.Amount)
		if err != nil {
			return fmt.Errorf("burns[%d]: %w", i, err)
		}
		if totals.Burned, err = Add(totals.Burned, amount); err != nil {
			return fmt.Errorf("burns[%d]: %w", i, err)
		}
		totals.BurnCount++
		if burn.Remint != nil {
			if err := create(&totals.Reminted, burn.Amount, burn.Remint.Time); err != nil {
				return fmt.Errorf("burns[%d]: %w", i, err)
			}
			totals.RemintCount++
		}
	}
	if totals != gs.Totals {
		return fmt.Errorf("totals are not those of the records")
	}
	if today != gs.DayUsage.Amount {
		return fmt.Errorf("day_usage is not what the records say for day %d", gs.DayUsage.Day)
	}
	return nil
}

func positive(amount shared.Amount) (uint64, error) {
	value, err := shared.ParseAmount(amount)
	if err == nil && value == 0 {
		err = fmt.Errorf("amount must be positive")
	}
	return value, err
}

func (p IssuancePauseState) validate() error {
	if !p.Paused {
		if p != (IssuancePauseState{}) {
			return fmt.Errorf("must be empty while mints are allowed")
		}
		return nil
	}
	_, err := ParseAddress("paused_by_address", p.PausedByAddress)
	return err
}

func (m MintRecord) validate(sequence uint64) error {
	if m.Sequence != sequence {
		return fmt.Errorf("sequence must be %d", sequence)
	}
	if m.ProposalId == 0 {
		return fmt.Errorf("proposal_id must be positive")
	}
	if _, err := ParseAddress("recipient_address", m.RecipientAddress); err != nil {
		return err
	}
	return ValidateDepositReference(m.DepositReference)
}

func (b BurnRecord) validate(sequence uint64) error {
	if b.Sequence != sequence {
		return fmt.Errorf("sequence must be %d", sequence)
	}
	if b.Remint != nil && b.Remint.ProposalId == 0 {
		return fmt.Errorf("remint.proposal_id must be positive")
	}
	if _, err := ParseAddress("burner_address", b.BurnerAddress); err != nil {
		return err
	}
	return ValidateWithdrawalReference(b.WithdrawalReference)
}
