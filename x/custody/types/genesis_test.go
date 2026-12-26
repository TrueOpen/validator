package types

import (
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	shared "github.com/TrueOpen/node/x/shared/types"
)

func TestGenesisValidate(t *testing.T) {
	member := sdk.AccAddress(make([]byte, 20)).String()
	build := func(mutate func(*Custody)) error {
		custody := Custody{
			Id: 1, Address: CustodyAddress(1).String(), MemberAddresses: []string{member}, Threshold: 1,
			Limits: CustodyLimits{
				DailyLimit: shared.NewAmount(0), HotDailyLimit: shared.NewAmount(0),
				DelaySeconds: MinDelaySeconds, ProposalLifetimeSeconds: MinDelaySeconds + 1,
			},
		}
		mutate(&custody)
		return GenesisState{NextProposalId: 1, Custodies: []Custody{custody}}.Validate()
	}
	require.NoError(t, build(func(*Custody) {}))
	require.ErrorContains(t, build(func(c *Custody) { c.Limits.DelaySeconds-- }), "delay_seconds must be at least")
	require.ErrorContains(t, build(func(c *Custody) { c.Limits.ProposalLifetimeSeconds-- }), "greater than delay_seconds")
	require.ErrorContains(t, build(func(c *Custody) { c.Address = member }), "not the one derived")
	require.ErrorContains(t, build(func(c *Custody) { c.Threshold = 2 }), "threshold")
	require.ErrorContains(t, build(func(c *Custody) { c.MemberAddresses = []string{member, member} }), "ascending")
}
