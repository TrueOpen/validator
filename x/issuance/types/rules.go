package types

import (
	"errors"
	"fmt"

	sdk "github.com/cosmos/cosmos-sdk/types"

	shared "github.com/TrueOpen/node/x/shared/types"
)

const (
	// ParamsSchemaVersionV1 is the only parameter body version.
	ParamsSchemaVersionV1 = uint32(1)

	// maxDepositReferenceBytes has no room for a SHA-256 in hex. A hash of a bank account
	// can be guessed back, so none may be a reference.
	maxDepositReferenceBytes = 36
	uuidBytes                = 36
	addressBytes             = 20
)

// DefaultParams allow no mint. The members of the issuer's account, or the genesis,
// have to set the limits first.
func DefaultParams() IssuanceParamsV1 {
	return IssuanceParamsV1{
		SchemaVersion: ParamsSchemaVersionV1,
		MintLimit:     shared.NewAmount(0), DailyMintLimit: shared.NewAmount(0), MinBurnAmount: shared.NewAmount(0),
	}
}

func (p IssuanceParamsV1) Validate() error {
	if p.SchemaVersion != ParamsSchemaVersionV1 {
		return fmt.Errorf("schema_version must be %d", ParamsSchemaVersionV1)
	}
	for _, limit := range []struct {
		name   string
		amount shared.Amount
	}{{"mint_limit", p.MintLimit}, {"daily_mint_limit", p.DailyMintLimit}, {"min_burn_amount", p.MinBurnAmount}} {
		if _, err := shared.ParseAmount(limit.amount); err != nil {
			return fmt.Errorf("%s: %w", limit.name, err)
		}
	}
	return nil
}

// ValidateDepositReference takes upper case only, so that one deposit has one spelling.
func ValidateDepositReference(reference string) error {
	if len(reference) == 0 || len(reference) > maxDepositReferenceBytes {
		return fmt.Errorf("deposit_reference must have 1-%d characters", maxDepositReferenceBytes)
	}
	for _, c := range []byte(reference) {
		switch {
		case c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '.', c == '_':
		default:
			return errors.New("deposit_reference has a character that is not allowed")
		}
	}
	return nil
}

// ValidateWithdrawalReference takes a UUID in lower case only. A holder writes it, and
// other text could be the name or the bank account of a person.
func ValidateWithdrawalReference(reference string) error {
	valid := len(reference) == uuidBytes
	for i := 0; valid && i < len(reference); i++ {
		c := reference[i]
		switch i {
		case 8, 13, 18, 23:
			valid = c == '-'
		default:
			valid = c >= '0' && c <= '9' || c >= 'a' && c <= 'f'
		}
	}
	if !valid {
		return errors.New("withdrawal_reference must be a UUID in lower case")
	}
	return nil
}

// ParseAddress accepts only the canonical form of a 20-byte account address.
func ParseAddress(field, value string) (sdk.AccAddress, error) {
	raw, err := shared.CanonicalBech32Address(field, value)
	if err != nil {
		return nil, err
	}
	parsed := sdk.AccAddress(raw)
	if len(raw) != addressBytes || parsed.String() != value {
		return nil, fmt.Errorf("%s is not an account address of this chain", field)
	}
	return parsed, nil
}

// Add refuses a sum above 64 bits.
func Add(total shared.Amount, amount uint64) (shared.Amount, error) {
	value, err := shared.ParseAmount(total)
	if err != nil {
		return total, err
	}
	if value+amount < value {
		return total, ErrOverflow
	}
	return shared.NewAmount(value + amount), nil
}
