package types

import (
	"fmt"

	shared "github.com/TrueOpen/node/x/shared/types"
)

// HeldStake is what the stakebook account owes: every real stake, the delegated
// totals and everything on its way out. Bootstrap funds are in an account of
// their own.
func (gs GenesisState) HeldStake() (uint64, error) {
	total := uint64(0)
	var err error
	add := func(amounts ...shared.Amount) {
		for _, amount := range amounts {
			units, parseErr := shared.ParseAmount(amount)
			sum, overflow := shared.CheckedAddUint64(total, units)
			switch {
			case err != nil:
			case parseErr != nil:
				err = parseErr
			case overflow:
				err = fmt.Errorf("the stakes add up to more than uint64")
			}
			total = sum
		}
	}
	leaving := func(entries []UnbondingEntry) {
		for _, entry := range entries {
			add(entry.Amount)
		}
	}
	for _, stake := range gs.ChannelStakes {
		add(stake.Real)
		leaving(stake.Unbonding)
	}
	for _, stake := range gs.GatewayStakes {
		add(stake.Real)
		leaving(stake.Unbonding)
	}
	for _, stake := range gs.ValidatorStakes {
		add(stake.SelfReal, stake.DelegatedTotal)
		leaving(stake.Unbonding)
	}
	for _, unbonding := range gs.DelegationUnbondings {
		leaving(unbonding.Entries)
	}
	return total, err
}
