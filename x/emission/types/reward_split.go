package types

import (
	"fmt"
	"math/big"

	shared "github.com/TrueOpen/node/x/shared/types"
)

// ShareOf is floor(amount * part / total). part may not exceed total, and a
// total of zero gives nothing.
func ShareOf(amount, part, total uint64) (uint64, error) {
	if part > total {
		return 0, fmt.Errorf("part %d exceeds the total %d", part, total)
	}
	if total == 0 {
		return 0, nil
	}
	return mulDivFloor(amount, part, total), nil
}

// ShareOfBig is ShareOf for weights that do not fit in 64 bits.
func ShareOfBig(amount uint64, part, total *big.Int) (uint64, error) {
	if part.Sign() < 0 || part.Cmp(total) > 0 {
		return 0, fmt.Errorf("part %s is outside [0, %s]", part, total)
	}
	if total.Sign() == 0 {
		return 0, nil
	}
	share := new(big.Int).SetUint64(amount)
	return share.Mul(share, part).Quo(share, total).Uint64(), nil
}

// ParseInteger reads a canonical unsigned decimal integer of any size. An empty
// string is zero.
func ParseInteger(value string) (*big.Int, error) {
	if value == "" {
		return new(big.Int), nil
	}
	if len(value) > 100 || (len(value) > 1 && value[0] == '0') {
		return nil, fmt.Errorf("integer is not canonical")
	}
	for i := range value {
		if value[i] < '0' || value[i] > '9' {
			return nil, fmt.Errorf("integer is not canonical")
		}
	}
	parsed, _ := new(big.Int).SetString(value, 10)
	return parsed, nil
}

// SplitValidatorIncome divides an income of the validators into the part that
// follows blocks signed alone and the part that also follows the stake.
func SplitValidatorIncome(income uint64, equalShareBps uint32) (equal, stake uint64, err error) {
	equal, err = ShareOf(income, uint64(equalShareBps), uint64(maxBasisPoints))
	return equal, income - equal, err
}

// DelegatorPart is what the delegators get of a validator's stake income after
// commission: gross - ceil(gross * commission) of gross = floor(income *
// delegated / (self + delegated)). It never shrinks when income grows.
func DelegatorPart(income, self, delegated uint64, commissionBps uint32) (uint64, error) {
	if commissionBps > maxBasisPoints {
		return 0, fmt.Errorf("commission %d exceeds %d basis points", commissionBps, maxBasisPoints)
	}
	total, overflow := shared.CheckedAddUint64(self, delegated)
	if overflow {
		return 0, fmt.Errorf("validator stake overflows")
	}
	gross, err := ShareOf(income, delegated, total)
	if err != nil {
		return 0, err
	}
	return ShareOf(gross, uint64(maxBasisPoints-commissionBps), uint64(maxBasisPoints))
}

// WithValidatorFloor returns the state from which SettleDay runs the next day
// with exactly this floor, also when the day starts a new period and SettleDay
// decays the floor first.
func (s SettlementState) WithValidatorFloor(floor uint64, params DailyParams) (SettlementState, error) {
	if err := params.Validate(); err != nil {
		return s, err
	}
	s.ValidatorFloor = floor
	if s.Day == 0 || s.Day%params.PeriodDays != 0 || params.DecayNum == 0 {
		return s, nil
	}
	before := new(big.Int).SetUint64(floor)
	before.Mul(before, new(big.Int).SetUint64(params.DecayDen))
	before.Add(before, new(big.Int).SetUint64(params.DecayNum-1))
	before.Quo(before, new(big.Int).SetUint64(params.DecayNum))
	if !before.IsUint64() {
		return s, fmt.Errorf("validator floor %d is too large", floor)
	}
	s.ValidatorFloor = before.Uint64()
	return s, nil
}
