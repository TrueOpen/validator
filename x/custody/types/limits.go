package types

import (
	"fmt"
	"slices"

	sdk "github.com/cosmos/cosmos-sdk/types"

	shared "github.com/TrueOpen/node/x/shared/types"
)

// Chain constants of the custody rules.
const (
	// MinDelaySeconds is the shortest delay a custody account may have.
	MinDelaySeconds = uint64(48 * 60 * 60)
	// MinApprovalWindowSeconds is what the proposal lifetime must exceed the
	// delay by at least. With less, the members could not collect the approvals
	// of a delayed action in time, and because loosening the limits is itself a
	// delayed action, the account could never be repaired.
	MinApprovalWindowSeconds = uint64(24 * 60 * 60)
	// MaxDelaySeconds and MaxProposalLifetimeSeconds keep a mistyped limit from
	// freezing an account for years.
	MaxDelaySeconds            = uint64(30 * 24 * 60 * 60)
	MaxProposalLifetimeSeconds = uint64(180 * 24 * 60 * 60)

	// MaxMembers and MaxOpenProposalsPerMember bound the proposals a member
	// change has to void in one block. The second is per member, so one member
	// cannot use up the places of the others.
	MaxMembers                = 32
	MaxOpenProposalsPerMember = 10
	MaxHotDestinations        = 32

	maxReasonBytes = 256
	maxPenaltyIDs  = 64
	// maxReviewedOrders is what one decision of x/task takes.
	maxReviewedOrders = 64
)

// Validate checks the limits of the account at self. allowed are its actions.
func (l CustodyLimits) Validate(self sdk.AccAddress, allowed []CustodyActionKind) error {
	daily, err := shared.ParseAmount(l.DailyLimit)
	if err != nil {
		return fmt.Errorf("daily_limit: %w", err)
	}
	if l.UnlimitedDaily && daily != 0 {
		return fmt.Errorf("daily_limit must be zero when unlimited_daily is set")
	}
	if _, err := shared.ParseAmount(l.HotDailyLimit); err != nil {
		return fmt.Errorf("hot_daily_limit: %w", err)
	}
	if l.DelaySeconds < MinDelaySeconds || l.DelaySeconds > MaxDelaySeconds {
		return fmt.Errorf("delay_seconds must be at least %d and at most %d", MinDelaySeconds, MaxDelaySeconds)
	}
	if l.ProposalLifetimeSeconds < l.DelaySeconds+MinApprovalWindowSeconds || l.ProposalLifetimeSeconds > MaxProposalLifetimeSeconds {
		return fmt.Errorf("proposal_lifetime_seconds must be greater than delay_seconds by at least %d, and at most %d",
			MinApprovalWindowSeconds, MaxProposalLifetimeSeconds)
	}
	if l.HotOperatorAddress != "" {
		operator, err := ParseAddress("hot_operator_address", l.HotOperatorAddress)
		if err != nil {
			return err
		}
		if operator.Equals(self) {
			return fmt.Errorf("hot_operator_address must not be the custody account")
		}
		// A hot withdrawal is a transfer. Without this an account that may not
		// transfer could give itself a way out through SET_LIMITS.
		if !slices.Contains(allowed, CustodyActionKind_CUSTODY_ACTION_KIND_TRANSFER) {
			return fmt.Errorf("hot withdrawals need an account that may TRANSFER")
		}
	}
	if len(l.HotDestinationAddresses) > MaxHotDestinations {
		return fmt.Errorf("at most %d hot_destination_addresses", MaxHotDestinations)
	}
	if err := validateAddressList("hot_destination_addresses", l.HotDestinationAddresses); err != nil {
		return err
	}
	if slices.Contains(l.HotDestinationAddresses, self.String()) {
		return fmt.Errorf("hot_destination_addresses must not hold the custody account")
	}
	return nil
}

// ValidateMembers checks a member list and its threshold.
func ValidateMembers(members []string, threshold uint32) error {
	if len(members) > MaxMembers {
		return fmt.Errorf("at most %d member_addresses", MaxMembers)
	}
	if threshold == 0 || uint64(threshold) > uint64(len(members)) {
		return fmt.Errorf("threshold must be in [1, %d]", len(members))
	}
	return validateAddressList("member_addresses", members)
}

// validateAddressList requires ascending address strings, the order of the Wire
// wallet vectors.
func validateAddressList(field string, addresses []string) error {
	for i, value := range addresses {
		if _, err := ParseAddress(field, value); err != nil {
			return err
		}
		if i > 0 && value <= addresses[i-1] {
			return fmt.Errorf("%s must be ascending without duplicates", field)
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
