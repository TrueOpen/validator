package app

// Governance domain classification — see docs/governance_dualmode_design.md.
//
// A proposal's domain is decided by WHAT IT EXECUTES (its message type URLs),
// not by anything the proposer declares. That is deliberate: if the domain were
// selected by a proposer-supplied flag, a builder-domain action could be
// labelled "standard" and thereby bypass the gate.
//
// The domain does NOT select an electorate or a tally. It keeps builder-domain
// actions in their own proposal (app/gov_proposal_ante.go) and does nothing else.
//
// The tally is Cosmos SDK x/gov's default, weighted by bonded `ubond`, with one
// permitted exception: once the real stake on the chain has reached 210 million TO1,
// proposals are decided by stake in TO1 instead, automatically and for good. Basis:
// item 11 of the owner's decisions of 2026-12-27, which replaced the earlier rule
// that no custom tally may exist. The exception is that wide and no wider: before the
// switch, and for every proposal made before it, the SDK's own function runs. See
// app/gov_stake_tally.go.
//
// An earlier revision re-implemented x/gov's unexported tally by hand. It was
// removed, because a hand copy drifts silently on an SDK upgrade. The present code
// calls the SDK instead of copying it, and app/gov_tally_test.go pins the boundaries
// of the SDK's tally.

import (
	"strings"

	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
)

// GovDomain identifies which class of operation a proposal performs.
type GovDomain string

const (
	// GovDomainStandard is everything that is not reserved to builders.
	GovDomainStandard GovDomain = "standard"
	// GovDomainBuilder marks operations reserved for the builder domain. In
	// Phase 0 builders hold no bond and no voting power (builder_bond = 0), so
	// these are decided by the same validator
	// electorate as everything else; the marking only keeps them in their own
	// proposal.
	GovDomainBuilder GovDomain = "builder"
)

// builderDomainMsgTypeURLs is the mapping of "operations reserved to the builder
// domain". Adding an entry changes which proposals must stand alone and is
// therefore a reviewed rule change, not a refactor.
//
// Initial set per docs/governance_dualmode_design.md §3: model / profile status
// governance.
var builderDomainMsgTypeURLs = map[string]bool{
	"/hub.v1.MsgSetModelStatus":   true,
	"/hub.v1.MsgSetProfileStatus": true,
}

// IsBuilderDomainMsgTypeURL reports whether a single message type URL belongs to
// the builder domain.
func IsBuilderDomainMsgTypeURL(typeURL string) bool {
	return builderDomainMsgTypeURLs[strings.TrimSpace(typeURL)]
}

// GovDomainOfTypeURLs classifies a proposal from its message type URLs.
//
// Strictest-wins: a proposal containing ANY builder-domain message is builder
// domain, even if it also carries standard-domain messages. That closes the
// bypass where a builder action is smuggled in beside a harmless standard one.
// An empty proposal is standard (gov rejects it elsewhere).
func GovDomainOfTypeURLs(typeURLs []string) GovDomain {
	for _, url := range typeURLs {
		if IsBuilderDomainMsgTypeURL(url) {
			return GovDomainBuilder
		}
	}
	return GovDomainStandard
}

// GovDomainOfProposal classifies a proposal by the messages it would execute.
func GovDomainOfProposal(messages []*codectypes.Any) GovDomain {
	urls := make([]string, 0, len(messages))
	for _, msg := range messages {
		if msg == nil {
			continue
		}
		urls = append(urls, msg.TypeUrl)
	}
	return GovDomainOfTypeURLs(urls)
}

// HasMixedGovDomains reports whether a proposal mixes builder-domain and
// standard-domain messages. Such a proposal is rejected at submission so that
// what a proposal does is obvious from what it contains.
func HasMixedGovDomains(messages []*codectypes.Any) bool {
	var sawBuilder, sawStandard bool
	for _, msg := range messages {
		if msg == nil {
			continue
		}
		if IsBuilderDomainMsgTypeURL(msg.TypeUrl) {
			sawBuilder = true
		} else {
			sawStandard = true
		}
	}
	return sawBuilder && sawStandard
}
