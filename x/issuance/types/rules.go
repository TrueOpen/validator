package types

import (
	"fmt"

	sdk "github.com/cosmos/cosmos-sdk/types"

	shared "github.com/TrueOpen/node/x/shared/types"
)

const (
	// ParamsSchemaVersionV1 is the only parameter body version.
	ParamsSchemaVersionV1 = uint32(1)

	// maxReferenceBytes has room for a UUID with its dashes and none for a SHA-256 in
	// hex. A hash of a bank account can be guessed back, so none may be a reference.
	maxReferenceBytes = 36
	addressBytes      = 20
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
	return validateReference("deposit_reference", reference, false)
}

func ValidateWithdrawalReference(reference string) error {
	return validateReference("withdrawal_reference", reference, true)
}

func validateReference(field, value string, lower bool) error {
	if len(value) == 0 || len(value) > maxReferenceBytes {
		return fmt.Errorf("%s must have 1-%d characters", field, maxReferenceBytes)
	}
	for _, c := range []byte(value) {
		switch {
		case c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '.', c == '_', lower && c >= 'a' && c <= 'z':
		default:
			return fmt.Errorf("%s has a character that is not allowed", field)
		}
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
