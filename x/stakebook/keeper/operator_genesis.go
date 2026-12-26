package keeper

import (
	"math/big"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/stakebook/types"
)

// checkOperatorBook refuses gateway, validator and delegation rows that do not
// add up. Duplicate keys and addresses are checked when the rows are stored.
func checkOperatorBook(gs types.GenesisState) error {
	bad := types.ErrOperatorBook.Wrapf
	ids := map[uint64]bool{}
	claimID := func(id uint64) error {
		if id == 0 || id >= gs.NextUnbondingId || ids[id] {
			return bad("entry id %d is used twice or outside [1, next_unbonding_id)", id)
		}
		ids[id] = true
		return nil
	}
	checkEntries := func(owner string, entries []types.UnbondingEntry) error {
		last := uint64(0)
		for _, entry := range entries {
			if err := claimID(entry.Id); err != nil {
				return err
			}
			amount, err := shared.ParseAmount(entry.Amount)
			if err != nil {
				return bad("unbonding of %s: %v", owner, err)
			}
			if entry.Id <= last || amount == 0 || entry.MatureTime < entry.StartTime {
				return bad("unbonding entry %d of %s is invalid", entry.Id, owner)
			}
			last = entry.Id
		}
		return nil
	}

	for _, row := range gs.GatewayStakes {
		if err := checkEntries(row.GatewayAddress, row.Unbonding); err != nil {
			return err
		}
	}
	delegated := map[string]*big.Int{}
	for _, row := range gs.ValidatorStakes {
		if _, err := parseValidator(row); err != nil {
			return err
		}
		if uint64(row.CommissionBps) > operatorBasisPoints || uint64(row.PendingCommissionBps) > operatorBasisPoints ||
			(row.PendingCommissionTime == 0 && row.PendingCommissionBps != 0) {
			return bad("commission of %s is invalid", row.ValidatorAddress)
		}
		if err := checkEntries(row.ValidatorAddress, row.Unbonding); err != nil {
			return err
		}
		delegated[row.ValidatorAddress] = new(big.Int)
	}
	for i, row := range gs.Delegations {
		shares, err := parseShares(row.Shares)
		if err != nil {
			return bad("delegations[%d]: %v", i, err)
		}
		sum, found := delegated[row.ValidatorAddress]
		if !found || shares.Sign() == 0 {
			return bad("delegations[%d] has no shares or no validator row", i)
		}
		sum.Add(sum, shares)
	}
	for _, row := range gs.ValidatorStakes {
		if sum := delegated[row.ValidatorAddress].String(); sum != row.TotalShares {
			return bad("the delegations to %s have %s shares, its row says %s", row.ValidatorAddress, sum, row.TotalShares)
		}
	}
	for i, row := range gs.DelegationUnbondings {
		if len(row.Entries) == 0 {
			return bad("delegation_unbondings[%d] is empty", i)
		}
		if err := checkEntries(row.DelegatorAddress, row.Entries); err != nil {
			return err
		}
	}
	for i, entry := range gs.Redelegations {
		if err := claimID(entry.Id); err != nil {
			return err
		}
		if _, err := shared.ParseAmount(entry.Amount); err != nil {
			return bad("redelegations[%d]: %v", i, err)
		}
		// The shares are not compared with the delegation: an entry that matured and
		// waits for removal no longer follows it.
		if _, err := parseShares(entry.DestinationShares); err != nil {
			return bad("redelegations[%d]: %v", i, err)
		}
		if entry.SourceValidatorAddress == entry.DestinationValidatorAddress || entry.MatureTime < entry.StartTime {
			return bad("redelegations[%d] is invalid", i)
		}
	}
	for i, row := range gs.DelegationCheckpoints {
		if _, err := parseShares(row.Shares); err != nil {
			return bad("delegation_checkpoints[%d]: %v", i, err)
		}
	}
	for i, row := range gs.AutoCompoundSettings {
		if !earnsRewards(row.Role) || row.AutoCompoundBps == 0 || uint64(row.AutoCompoundBps) > operatorBasisPoints {
			return bad("auto_compound_settings[%d] is invalid", i)
		}
	}
	return nil
}
