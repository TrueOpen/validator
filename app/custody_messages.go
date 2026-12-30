package app

import (
	"context"
	"fmt"

	appbridge "github.com/TrueOpen/node/app/bridge"
)

// closedCustodyTypeURLs are the messages of custody.v1 that belong to modules this chain
// does not have, and the retired one. The service of a module registers as a whole, so
// they cannot be left out of it.
var closedCustodyTypeURLs = map[string]bool{
	"/custody.v1.MsgCustodyAllocateBootstrap": true,
	"/custody.v1.MsgCustodyRecallBootstrap":   true,
	"/custody.v1.MsgCustodyClaimVested":       true,
	"/custody.v1.MsgCustodyBeneficiary":       true,
	"/custody.v1.MsgCustodyBuilderPayee":      true,
	"/custody.v1.MsgCustodyExpediteUpgrade":   true,
	// x/issuance comes later.
	"/custody.v1.MsgCustodyMint":              true,
	"/custody.v1.MsgCustodyRemint":            true,
	"/custody.v1.MsgCustodyResumeIssuance":    true,
	"/custody.v1.MsgCustodySetIssuanceParams": true,
	"/custody.v1.MsgCustodyPauseIssuance":     true,
}

// closedCustodyMessages keeps them from being routed.
type closedCustodyMessages struct{ inner appbridge.CircuitBreaker }

func (c closedCustodyMessages) IsAllowed(ctx context.Context, typeURL string) (bool, error) {
	if closedCustodyTypeURLs[typeURL] {
		return false, fmt.Errorf("%s is disabled", typeURL)
	}
	return c.inner.IsAllowed(ctx, typeURL)
}
