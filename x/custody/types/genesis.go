package types

import (
	"fmt"

	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/shared/modulekit"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// DefaultGenesis has no custody accounts.
func DefaultGenesis() *GenesisState {
	return &GenesisState{NextProposalId: 1}
}

// Issued reports whether the state holds any account, which a chain without
// the native token must not have.
func (gs GenesisState) Issued() bool {
	return len(gs.Custodies)+len(gs.Proposals)+len(gs.DayUsages)+len(gs.Totals) != 0
}

// Validate checks the ids and that every account sits at its derived address.
func (gs GenesisState) Validate() error {
	if gs.NextProposalId == 0 {
		return fmt.Errorf("next_proposal_id must be positive")
	}
	known := make(map[uint64]struct{}, len(gs.Custodies))
	for i, custody := range gs.Custodies {
		if custody.Id == 0 {
			return fmt.Errorf("custodies[%d]: id must be positive", i)
		}
		raw, err := shared.CanonicalBech32Address("address", custody.Address)
		if err != nil {
			return fmt.Errorf("custodies[%d]: %w", i, err)
		}
		if !CustodyAddress(custody.Id).Equals(sdk.AccAddress(raw)) {
			return fmt.Errorf("custodies[%d]: address is not the one derived from id %d", i, custody.Id)
		}
		if err := validateMembers(custody.MemberAddresses, custody.Threshold); err != nil {
			return fmt.Errorf("custodies[%d]: %w", i, err)
		}
		if err := custody.Limits.validateTimes(); err != nil {
			return fmt.Errorf("custodies[%d]: %w", i, err)
		}
		known[custody.Id] = struct{}{}
	}
	for i, proposal := range gs.Proposals {
		if proposal.Id == 0 || proposal.Id >= gs.NextProposalId {
			return fmt.Errorf("proposals[%d]: id must be in [1, next_proposal_id)", i)
		}
		if _, ok := known[proposal.CustodyId]; !ok {
			return fmt.Errorf("proposals[%d]: custody %d does not exist", i, proposal.CustodyId)
		}
	}
	for i, usage := range gs.DayUsages {
		if _, ok := known[usage.CustodyId]; !ok {
			return fmt.Errorf("day_usages[%d]: custody %d does not exist", i, usage.CustodyId)
		}
	}
	for i, totals := range gs.Totals {
		if _, ok := known[totals.CustodyId]; !ok {
			return fmt.Errorf("totals[%d]: custody %d does not exist", i, totals.CustodyId)
		}
	}
	return modulekit.ValidateAmounts(gs)
}

// MinDelaySeconds is the shortest delay a custody account may have. It is a
// chain constant.
const MinDelaySeconds = uint64(48 * 60 * 60)

func (l CustodyLimits) validateTimes() error {
	if l.DelaySeconds < MinDelaySeconds {
		return fmt.Errorf("delay_seconds must be at least %d", MinDelaySeconds)
	}
	if l.ProposalLifetimeSeconds <= l.DelaySeconds {
		return fmt.Errorf("proposal_lifetime_seconds must be greater than delay_seconds")
	}
	return nil
}

func validateMembers(members []string, threshold uint32) error {
	if threshold == 0 || uint64(threshold) > uint64(len(members)) {
		return fmt.Errorf("threshold must be in [1, %d]", len(members))
	}
	for i, member := range members {
		if _, err := shared.CanonicalBech32Address("member_addresses", member); err != nil {
			return err
		}
		if i > 0 && member <= members[i-1] {
			return fmt.Errorf("member_addresses must be ascending without duplicates")
		}
	}
	return nil
}
