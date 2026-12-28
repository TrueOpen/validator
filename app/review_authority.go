package app

import (
	"context"

	custodykeeper "github.com/TrueOpen/node/x/custody/keeper"
	custodytypes "github.com/TrueOpen/node/x/custody/types"
	tasktypes "github.com/TrueOpen/node/x/task/types"
)

// reviewAuthority keeps the review of penalties with several people on a chain with
// real value, also after governance changes who holds it.
type reviewAuthority struct{ custody custodykeeper.Keeper }

var _ tasktypes.ReviewAuthorityKeeper = reviewAuthority{}

func (r reviewAuthority) CheckReviewAuthority(ctx context.Context, address string) error {
	return r.custody.CheckSeat(ctx, address, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_REVIEW_PENALTIES)
}
