package types

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	shared "github.com/TrueOpen/node/x/shared/types"
)

func testAddress(b byte) string { return sdk.AccAddress(bytes.Repeat([]byte{b}, 20)).String() }

func sortedAddresses(seeds ...byte) []string {
	out := make([]string, len(seeds))
	for i, seed := range seeds {
		out[i] = testAddress(seed)
	}
	slices.Sort(out)
	return out
}

func validCustody() Custody {
	return Custody{
		Id: 1, Address: CustodyAddress(1).String(), MemberAddresses: sortedAddresses(1, 2, 3), Threshold: 2, MemberVersion: 1,
		Limits: CustodyLimits{
			DailyLimit: shared.NewAmount(0), HotDailyLimit: shared.NewAmount(0),
			DelaySeconds: MinDelaySeconds, ProposalLifetimeSeconds: MinDelaySeconds + MinApprovalWindowSeconds,
		},
		AllowedActions: []CustodyActionKind{CustodyActionKind_CUSTODY_ACTION_KIND_TRANSFER},
	}
}

func TestGenesisValidatesAccounts(t *testing.T) {
	for name, tc := range map[string]struct {
		mutate func(*Custody)
		want   string
	}{
		"valid":                     {func(*Custody) {}, ""},
		"no id":                     {func(c *Custody) { c.Id = 0 }, "id must be positive"},
		"foreign address":           {func(c *Custody) { c.Address = testAddress(1) }, "not the one derived"},
		"no threshold":              {func(c *Custody) { c.Threshold = 0 }, "threshold"},
		"threshold above members":   {func(c *Custody) { c.Threshold = 4 }, "threshold"},
		"duplicate member":          {func(c *Custody) { c.MemberAddresses[1] = c.MemberAddresses[0] }, "ascending"},
		"unsorted members":          {func(c *Custody) { slices.Reverse(c.MemberAddresses) }, "ascending"},
		"short member":              {func(c *Custody) { c.MemberAddresses = []string{sdk.AccAddress{1, 2}.String()}; c.Threshold = 1 }, "not an account address"},
		"upper case member":         {func(c *Custody) { c.MemberAddresses[2] = strings.ToUpper(c.MemberAddresses[2]) }, "canonical"},
		"custody account as member": {func(c *Custody) { c.MemberAddresses = []string{c.Address}; c.Threshold = 1 }, "cannot sign"},
		"no member version":         {func(c *Custody) { c.MemberVersion = 0 }, "member_version"},
		"unlisted action": {func(c *Custody) {
			c.AllowedActions = []CustodyActionKind{CustodyActionKind_CUSTODY_ACTION_KIND_SET_MEMBERS}
		}, "not an action to list"},
		"unknown action":     {func(c *Custody) { c.AllowedActions = []CustodyActionKind{99} }, "not an action to list"},
		"duplicate action":   {func(c *Custody) { c.AllowedActions = append(c.AllowedActions, c.AllowedActions[0]) }, "ascending"},
		"short delay":        {func(c *Custody) { c.Limits.DelaySeconds-- }, "delay_seconds must be at least"},
		"endless delay":      {func(c *Custody) { c.Limits.DelaySeconds = ^uint64(0) }, "delay_seconds must be at least"},
		"no approval window": {func(c *Custody) { c.Limits.ProposalLifetimeSeconds-- }, "greater than delay_seconds"},
		"endless lifetime":   {func(c *Custody) { c.Limits.ProposalLifetimeSeconds = MaxProposalLifetimeSeconds + 1 }, "at most"},
		"unlimited and a limit": {func(c *Custody) {
			c.Limits.UnlimitedDaily = true
			c.Limits.DailyLimit = shared.NewAmount(1)
		}, "daily_limit must be zero"},
		"hot without transfer": {func(c *Custody) {
			c.AllowedActions = nil
			c.Limits.HotOperatorAddress = testAddress(9)
		}, "may TRANSFER"},
		"hot operator is the account":    {func(c *Custody) { c.Limits.HotOperatorAddress = c.Address }, "must not be the custody account"},
		"hot destination is the account": {func(c *Custody) { c.Limits.HotDestinationAddresses = []string{c.Address} }, "must not hold the custody account"},
		"unsorted destinations": {func(c *Custody) {
			c.Limits.HotDestinationAddresses = sortedAddresses(4, 5)
			slices.Reverse(c.Limits.HotDestinationAddresses)
		}, "ascending"},
		"empty amount": {func(c *Custody) { c.Limits.DailyLimit = shared.Amount{} }, "DailyLimit"},
	} {
		t.Run(name, func(t *testing.T) {
			custody := validCustody()
			tc.mutate(&custody)
			err := GenesisState{NextProposalId: 1, Custodies: []Custody{custody}}.Validate()
			if tc.want == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.want)
		})
	}
	custody := validCustody()
	require.ErrorContains(t, GenesisState{NextProposalId: 1, Custodies: []Custody{custody, custody}}.Validate(), "duplicate id")
	require.ErrorContains(t, GenesisState{}.Validate(), "next_proposal_id")
}

func TestGenesisValidatesProposals(t *testing.T) {
	custody := validCustody()
	valid := func() CustodyProposal {
		return CustodyProposal{
			Id: 1, CustodyId: 1, Kind: CustodyActionKind_CUSTODY_ACTION_KIND_TRANSFER,
			Action:          CustodyAction{Content: &CustodyAction_Transfer{Transfer: &CustodyTransfer{RecipientAddress: testAddress(7), Amount: shared.NewAmount(1)}}},
			Status:          CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_OPEN,
			ProposerAddress: custody.MemberAddresses[0], ApprovalAddresses: custody.MemberAddresses[:1],
			MemberVersion: 1, CreatedTime: 5, ExpiresTime: 10, ActionHash: strings.Repeat("ab", 32),
		}
	}
	for name, tc := range map[string]struct {
		mutate func(*CustodyProposal)
		want   string
	}{
		"valid": {func(*CustodyProposal) {}, ""},
		"waiting": {func(p *CustodyProposal) {
			p.Status = CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_WAITING
			p.ApprovalAddresses = custody.MemberAddresses[:2]
			p.ExecutableTime = 9
		}, ""},
		"closed under older members": {func(p *CustodyProposal) {
			p.Status = CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_VOIDED
			p.MemberVersion = 0
		}, ""},
		"id not issued":        {func(p *CustodyProposal) { p.Id = 2 }, "next_proposal_id"},
		"unknown account":      {func(p *CustodyProposal) { p.CustodyId = 2 }, "does not exist"},
		"wrong kind":           {func(p *CustodyProposal) { p.Kind++ }, "kind"},
		"no status":            {func(p *CustodyProposal) { p.Status = 0 }, "status"},
		"upper case hash":      {func(p *CustodyProposal) { p.ActionHash = strings.Repeat("AB", 32) }, "action_hash"},
		"older member version": {func(p *CustodyProposal) { p.MemberVersion = 2 }, "member version"},
		"vote of a stranger":   {func(p *CustodyProposal) { p.CancelAddresses = []string{testAddress(8)} }, "different members"},
		"vote counted twice": {func(p *CustodyProposal) {
			p.ApprovalAddresses = []string{p.ProposerAddress, p.ProposerAddress}
		}, "different members"},
		"threshold reached while open": {func(p *CustodyProposal) { p.ApprovalAddresses = custody.MemberAddresses[:2] }, "disagree"},
		"invalid action":               {func(p *CustodyProposal) { p.Action.GetTransfer().RecipientAddress = custody.Address }, "must not be the custody account"},
		"expired at birth":             {func(p *CustodyProposal) { p.ExpiresTime = 5 }, "expires_time"},
	} {
		t.Run(name, func(t *testing.T) {
			proposal := valid()
			tc.mutate(&proposal)
			err := GenesisState{NextProposalId: 2, Custodies: []Custody{custody}, Proposals: []CustodyProposal{proposal}}.Validate()
			if tc.want == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.want)
		})
	}
}

// Three votes are the least even if the share of the members that has to agree is set
// so low that it would ask for fewer.
func TestTheLeastThresholdHoldsForAnyShare(t *testing.T) {
	rules := PresetRules()
	rules.MainnetMinThresholdBps = 1
	require.Error(t, rules.ValidateThreshold("trueopen-1", 5, 2))
	require.NoError(t, rules.ValidateThreshold("trueopen-1", 5, 3))
}

func TestTheLeastThresholdOfAnAccount(t *testing.T) {
	for _, tc := range []struct {
		members   int
		threshold uint32
		ok        bool
	}{{2, 2, false}, {3, 2, false}, {3, 3, false}, {4, 3, false}, {5, 2, false}, {5, 3, true}, {6, 3, false}, {6, 4, true}} {
		err := PresetRules().ValidateThreshold("trueopen-1", tc.members, tc.threshold)
		require.Equal(t, tc.ok, err == nil, "%d of %d: %v", tc.threshold, tc.members, err)
		require.NoError(t, PresetRules().ValidateThreshold("trueopen-testnet-1", tc.members, tc.threshold))
	}
}

// An account may not be given an action of a module this chain does not have.
func TestOnlyKnownActionsCanBeListed(t *testing.T) {
	var listable []CustodyActionKind
	for kind := range int32(len(CustodyActionKind_name)) + 2 {
		if ListableActionKind(CustodyActionKind(kind)) {
			listable = append(listable, CustodyActionKind(kind))
		}
	}
	require.Equal(t, []CustodyActionKind{1, 9, 10, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22}, listable)
}

func TestOnlyTheIssuerCanListTheIssuanceActions(t *testing.T) {
	for kind := range int32(len(CustodyActionKind_name)) {
		action := CustodyActionKind(kind)
		if !ListableActionKind(action) {
			continue
		}
		for id := uint64(1); id <= 3; id++ {
			custody := validCustody()
			custody.Id, custody.Address, custody.AllowedActions = id, CustodyAddress(id).String(), []CustodyActionKind{action}
			err := custody.validate()
			require.Equal(t, !IssuanceActionKind(action) || id == IssuerCustodyID, err == nil, "custody %d, %s: %v", id, action, err)
		}
	}
}
