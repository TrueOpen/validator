package types

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNoRoleLeavesInLessThanFourteenDays(t *testing.T) {
	require.NoError(t, DefaultParams().Validate())
	for name, days := range map[string]func(*StakebookParamsV1) *uint32{
		"channel_unbond_days":   func(p *StakebookParamsV1) *uint32 { return &p.ChannelUnbondDays },
		"gateway_unbond_days":   func(p *StakebookParamsV1) *uint32 { return &p.GatewayUnbondDays },
		"validator_unbond_days": func(p *StakebookParamsV1) *uint32 { return &p.ValidatorUnbondDays },
	} {
		params := DefaultParams()
		*days(&params) = 13
		require.ErrorContains(t, params.Validate(), name+" must be in [14, 365]")
		*days(&params) = 14
		require.NoError(t, params.Validate())
	}
}
