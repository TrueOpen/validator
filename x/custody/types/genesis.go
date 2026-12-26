package types

import (
	"encoding/hex"
	"fmt"
	"slices"

	"github.com/TrueOpen/node/x/shared/modulekit"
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

// Validate checks every account, and that the open proposals are ones the
// module could have stored.
func (gs GenesisState) Validate() error {
	if err := modulekit.ValidateAmounts(gs); err != nil {
		return err
	}
	if gs.NextProposalId == 0 {
		return fmt.Errorf("next_proposal_id must be positive")
	}
	known := make(map[uint64]Custody, len(gs.Custodies))
	accounts := make(map[string]struct{}, len(gs.Custodies))
	for i, custody := range gs.Custodies {
		if err := custody.validate(); err != nil {
			return fmt.Errorf("custodies[%d]: %w", i, err)
		}
		if _, ok := known[custody.Id]; ok {
			return fmt.Errorf("custodies[%d]: duplicate id %d", i, custody.Id)
		}
		known[custody.Id] = custody
		accounts[custody.Address] = struct{}{}
	}
	for i, custody := range gs.Custodies {
		for _, signer := range append([]string{custody.Limits.HotOperatorAddress}, custody.MemberAddresses...) {
			if _, ok := accounts[signer]; ok {
				return fmt.Errorf("custodies[%d]: %s is a custody account, which cannot sign", i, signer)
			}
		}
	}
	for i, proposal := range gs.Proposals {
		if proposal.Id == 0 || proposal.Id >= gs.NextProposalId {
			return fmt.Errorf("proposals[%d]: id must be in [1, next_proposal_id)", i)
		}
		custody, ok := known[proposal.CustodyId]
		if !ok {
			return fmt.Errorf("proposals[%d]: custody %d does not exist", i, proposal.CustodyId)
		}
		if err := proposal.validate(custody); err != nil {
			return fmt.Errorf("proposals[%d]: %w", i, err)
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
	return nil
}

func (c Custody) validate() error {
	if c.Id == 0 {
		return fmt.Errorf("id must be positive")
	}
	address, err := ParseAddress("address", c.Address)
	if err != nil {
		return err
	}
	if !CustodyAddress(c.Id).Equals(address) {
		return fmt.Errorf("address is not the one derived from id %d", c.Id)
	}
	if err := ValidateMembers(c.MemberAddresses, c.Threshold); err != nil {
		return err
	}
	if c.MemberVersion == 0 {
		return fmt.Errorf("member_version must be positive")
	}
	for i, kind := range c.AllowedActions {
		if !ListableActionKind(kind) {
			return fmt.Errorf("allowed_actions[%d] is not an action to list", i)
		}
		if i > 0 && kind <= c.AllowedActions[i-1] {
			return fmt.Errorf("allowed_actions must be ascending without duplicates")
		}
	}
	return c.Limits.Validate(address, c.AllowedActions)
}

// Active reports whether the proposal can still be approved, cancelled or
// executed.
func (p CustodyProposal) Active() bool {
	return p.Status == CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_OPEN ||
		p.Status == CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_WAITING
}

func (p CustodyProposal) validate(custody Custody) error {
	if err := validateEnum("status", int32(p.Status), CustodyProposalStatus_name); err != nil {
		return err
	}
	if p.Kind != p.Action.Kind() || p.Kind == CustodyActionKind_CUSTODY_ACTION_KIND_UNSPECIFIED {
		return fmt.Errorf("kind is not that of the action")
	}
	if raw, err := hex.DecodeString(p.ActionHash); err != nil || len(raw) != 32 || hex.EncodeToString(raw) != p.ActionHash {
		return fmt.Errorf("action_hash must be 64 lowercase hex digits")
	}
	if !p.Active() {
		return nil
	}

	if err := p.Action.Validate(custody); err != nil {
		return err
	}
	if p.MemberVersion != custody.MemberVersion {
		return fmt.Errorf("an open proposal must have the member version of its account")
	}
	if len(p.ApprovalAddresses) == 0 || p.ApprovalAddresses[0] != p.ProposerAddress {
		return fmt.Errorf("the first approval must be the proposer's")
	}
	for _, votes := range [][]string{p.ApprovalAddresses, p.CancelAddresses} {
		for i, vote := range votes {
			if !slices.Contains(custody.MemberAddresses, vote) || slices.Contains(votes[:i], vote) {
				return fmt.Errorf("approval_addresses and cancel_addresses must each be different members")
			}
		}
	}
	reached := uint64(len(p.ApprovalAddresses)) >= uint64(custody.Threshold)
	waiting := p.Status == CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_WAITING
	if reached != waiting || waiting != (p.ExecutableTime != 0) {
		return fmt.Errorf("status, approvals and executable_time disagree")
	}
	if p.ExpiresTime <= p.CreatedTime || p.ExecutableTime >= p.ExpiresTime {
		return fmt.Errorf("expires_time must be after created_time and executable_time")
	}
	return nil
}
