package types

import (
	"testing"

	"github.com/stretchr/testify/require"

	shared "github.com/TrueOpen/node/x/shared/types"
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

func TestClusterCap(t *testing.T) {
	for name, change := range map[string]func(*StakebookParamsV1){
		"of a gateway":              func(p *StakebookParamsV1) { p.BootstrapRoleCaps[2].PerClusterCap = shared.NewAmount(1) },
		"below one card":            func(p *StakebookParamsV1) { p.BootstrapRoleCaps[0].PerClusterCap = shared.NewAmount(1) },
		"without a per address cap": func(p *StakebookParamsV1) { p.BootstrapRoleCaps[0].PerAddressCap = shared.NewAmount(0) },
		"not a number":              func(p *StakebookParamsV1) { p.BootstrapRoleCaps[0].PerClusterCap = shared.Amount{AtomicUnits: "x"} },
	} {
		params := DefaultParams()
		params.BootstrapRoleCaps[0].PerClusterCap = params.BootstrapRoleCaps[0].PerAddressCap
		require.NoError(t, params.Validate())
		change(&params)
		require.ErrorContains(t, params.Validate(), "per_cluster_cap", name)
	}
}
