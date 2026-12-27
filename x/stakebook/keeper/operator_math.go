package keeper

import (
	"math/big"
	"math/bits"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/stakebook/types"
)

// Shares of one validator start at one per uto1. A slash lowers the delegated
// total and leaves the shares alone, so from then on a share is worth less than
// one uto1, never more: total shares >= delegated total always holds. Every
// rounding favours those who stay, by less than one uto1 per operation.

const operatorBasisPoints = uint64(10_000)

// shareOfTotal is floor(value * part / whole) for part <= whole and whole > 0.
func shareOfTotal(value, part, whole uint64) uint64 {
	high, low := bits.Mul64(value, part)
	quotient, _ := bits.Div64(high, low, whole)
	return quotient
}

func parseShares(value string) (*big.Int, error) {
	shares, ok := new(big.Int).SetString(value, 10)
	if !ok || shares.Sign() < 0 || shares.String() != value {
		return nil, types.ErrOperatorBook.Wrapf("%q is not a canonical decimal integer", value)
	}
	return shares, nil
}

func units(value uint64) *big.Int { return new(big.Int).SetUint64(value) }

// sharesForDeposit is what a deposit of amount gets.
func sharesForDeposit(amount, delegated uint64, total *big.Int) (*big.Int, error) {
	if total.Sign() == 0 {
		return units(amount), nil
	}
	if delegated == 0 {
		return nil, types.ErrSharesWorthless
	}
	shares := new(big.Int).Mul(units(amount), total)
	return shares.Quo(shares, units(delegated)), nil
}

// sharesValue is floor(shares * delegated / total).
func sharesValue(shares *big.Int, delegated uint64, total *big.Int) uint64 {
	if total.Sign() == 0 {
		return 0
	}
	value := new(big.Int).Mul(shares, units(delegated))
	return value.Quo(value, total).Uint64()
}

// sharesToBurn is what taking amount out of held costs. The caller checked that
// amount is at most the value of held; taking all of the value takes all shares.
func sharesToBurn(amount uint64, held *big.Int, delegated uint64, total *big.Int) *big.Int {
	if amount == sharesValue(held, delegated, total) {
		return new(big.Int).Set(held)
	}
	burn := new(big.Int).Mul(units(amount), total)
	burn.Add(burn, units(delegated-1))
	return burn.Quo(burn, units(delegated))
}

func minShares(a, b *big.Int) *big.Int {
	if a.Cmp(b) <= 0 {
		return a
	}
	return b
}

// sumUnits adds amounts and refuses a sum outside uint64.
func sumUnits(values ...uint64) (uint64, error) {
	total, overflow := shared.CheckedSumUint64(values...)
	if overflow {
		return 0, types.ErrOperatorBook.Wrap("an amount exceeds uint64")
	}
	return total, nil
}

// entriesTotal sums the entries keep accepts.
func entriesTotal(entries []types.UnbondingEntry, keep func(types.UnbondingEntry) bool) (uint64, error) {
	total := uint64(0)
	for _, entry := range entries {
		if !keep(entry) {
			continue
		}
		value, err := shared.ParseAmount(entry.Amount)
		if err != nil {
			return 0, err
		}
		if total, err = sumUnits(total, value); err != nil {
			return 0, err
		}
	}
	return total, nil
}

// takeFromEntries takes up to amount out of the entries reach accepts, in order,
// and drops the ones it empties. It returns new entries and what it took.
func takeFromEntries(entries []types.UnbondingEntry, amount uint64, reach func(types.UnbondingEntry) bool) ([]types.UnbondingEntry, uint64, error) {
	var kept []types.UnbondingEntry
	taken := uint64(0)
	for _, entry := range entries {
		if reach(entry) {
			value, err := shared.ParseAmount(entry.Amount)
			if err != nil {
				return nil, 0, err
			}
			part := min(value, amount-taken)
			taken += part
			if value -= part; value == 0 {
				continue
			}
			entry.Amount = shared.NewAmount(value)
		}
		kept = append(kept, entry)
	}
	return kept, taken, nil
}
