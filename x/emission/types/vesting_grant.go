package types

import (
	"fmt"
	"math"
	"time"

	shared "github.com/TrueOpen/node/x/shared/types"
)

const (
	daySeconds = uint64(86_400)

	// PresetBeneficiaryChangeDelay and PresetBeneficiaryChangeExpiry are the
	// preset parameters, in seconds from the proposal.
	PresetBeneficiaryChangeDelay  = 7 * daySeconds
	PresetBeneficiaryChangeExpiry = 30 * daySeconds
)

// ValidateBeneficiaryChangeWindow keeps a real notice and leaves the new
// beneficiary at least a week to accept.
func ValidateBeneficiaryChangeWindow(delay, expiry uint64) error {
	if delay < daySeconds {
		return fmt.Errorf("the waiting period must be at least one day")
	}
	if expiry > 365*daySeconds {
		return fmt.Errorf("a proposal may live at most 365 days")
	}
	if delay > expiry || expiry-delay < 7*daySeconds {
		return fmt.Errorf("a proposal must stay open for at least 7 days after the waiting period")
	}
	return nil
}

// Schedule reads the release terms and the amount released so far.
func (g VestingGrant) Schedule() (terms VestingTerms, released uint64, err error) {
	total, err := shared.ParseAmount(g.Total)
	if err != nil {
		return VestingTerms{}, 0, fmt.Errorf("total: %w", err)
	}
	released, err = shared.ParseAmount(g.Released)
	if err != nil {
		return VestingTerms{}, 0, fmt.Errorf("released: %w", err)
	}
	if released > total {
		return VestingTerms{}, 0, fmt.Errorf("released %d exceeds the total %d", released, total)
	}
	if g.StartTime > uint64(maxVestingUnix) {
		return VestingTerms{}, 0, fmt.Errorf("start_time %d is outside the vesting calendar", g.StartTime)
	}
	return VestingTerms{
		Total: total, StartUnix: int64(g.StartTime), CliffMonths: g.CliffMonths, LinearMonths: g.LinearMonths,
	}, released, nil
}

// Validate checks one genesis grant. Its last release must lie inside the
// vesting calendar, or a part of it could never be paid.
func (g VestingGrant) Validate() error {
	if g.Id == 0 {
		return fmt.Errorf("id must be positive")
	}
	if g.Category != VestingCategory_VESTING_CATEGORY_TEAM && g.Category != VestingCategory_VESTING_CATEGORY_INVESTOR {
		return fmt.Errorf("category %s cannot hold a grant", g.Category)
	}
	if _, err := shared.CanonicalBech32Address("beneficiary_address", g.BeneficiaryAddress); err != nil {
		return err
	}
	if g.PendingBeneficiaryAddress == "" {
		if g.PendingEffectiveTime != 0 || g.PendingExpiryTime != 0 {
			return fmt.Errorf("pending times without a pending_beneficiary_address")
		}
	} else {
		if _, err := shared.CanonicalBech32Address("pending_beneficiary_address", g.PendingBeneficiaryAddress); err != nil {
			return err
		}
		if g.PendingBeneficiaryAddress == g.BeneficiaryAddress {
			return fmt.Errorf("pending_beneficiary_address is the current beneficiary")
		}
		if g.PendingEffectiveTime == 0 || g.PendingEffectiveTime >= g.PendingExpiryTime || g.PendingExpiryTime > uint64(maxVestingUnix) {
			return fmt.Errorf("pending_effective_time and pending_expiry_time are invalid")
		}
	}
	// A start time left out would release the whole grant at once.
	if g.StartTime == 0 {
		return fmt.Errorf("start_time is required")
	}
	terms, _, err := g.Schedule()
	if err != nil {
		return err
	}
	if terms.Total == 0 {
		return fmt.Errorf("total must be positive")
	}
	if terms.LinearMonths == 0 {
		return fmt.Errorf("linear_months must be positive")
	}
	start, end := time.Unix(terms.StartUnix, 0).UTC(), time.Unix(maxVestingUnix, 0).UTC()
	left := (end.Year()-start.Year())*12 + int(end.Month()) - int(start.Month())
	if uint64(terms.CliffMonths)+uint64(terms.LinearMonths) > uint64(left) {
		return fmt.Errorf("the last release is outside the vesting calendar")
	}
	return nil
}

// VestingOutstanding is the sum of what the grants have not paid yet, which is
// what the vesting account must hold.
func VestingOutstanding(grants []VestingGrant) (uint64, error) {
	var sum uint64
	for i, grant := range grants {
		terms, released, err := grant.Schedule()
		if err != nil {
			return 0, fmt.Errorf("vesting_grants[%d]: %w", i, err)
		}
		left := terms.Total - released
		if left > math.MaxUint64-sum {
			return 0, fmt.Errorf("the outstanding vesting total exceeds uint64")
		}
		sum += left
	}
	return sum, nil
}

// NextReleaseUnix is the time of the first release after nowUnix, zero when
// every release has passed.
func (v VestingTerms) NextReleaseUnix(nowUnix int64) int64 {
	passed := max(elapsedMonthsUTC(v.StartUnix, nowUnix), uint64(v.CliffMonths))
	if passed >= uint64(v.CliffMonths)+uint64(v.LinearMonths) {
		return 0
	}
	start := time.Unix(v.StartUnix, 0).UTC()
	month := start.Month() + time.Month(passed) + 1
	lastDay := time.Date(start.Year(), month+1, 0, 0, 0, 0, 0, time.UTC).Day()
	hour, minute, second := start.Clock()
	return time.Date(start.Year(), month, min(start.Day(), lastDay), hour, minute, second, 0, time.UTC).Unix()
}
