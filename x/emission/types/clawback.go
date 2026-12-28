package types

import (
	"fmt"

	shared "github.com/TrueOpen/node/x/shared/types"
)

// Left is what can still be taken back for the day: what was earned, less what was
// revoked before the mint and what is owed already.
func (c DayClawback) Left() (uint64, error) {
	left := uint64(0)
	for i, part := range []shared.Amount{c.Earned, c.RevokedBeforeMint, c.Owed} {
		value, err := shared.ParseAmount(part)
		if err != nil {
			return 0, err
		}
		switch {
		case i == 0:
			left = value
		case value > left:
			return 0, fmt.Errorf("more is taken back than was earned")
		default:
			left -= value
		}
	}
	return left, nil
}

// Validate checks one genesis row.
func (c DayClawback) Validate() error {
	switch c.Role {
	case RewardRole_REWARD_ROLE_INFERENCE, RewardRole_REWARD_ROLE_CHECKER, RewardRole_REWARD_ROLE_GATEWAY, RewardRole_REWARD_ROLE_VALIDATOR:
	default:
		return fmt.Errorf("role %s holds no reward of its own", c.Role)
	}
	if _, err := shared.CanonicalBech32Address("payee_address", c.PayeeAddress); err != nil {
		return err
	}
	_, err := c.Left()
	return err
}
