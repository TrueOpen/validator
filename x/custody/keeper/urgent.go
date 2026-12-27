package keeper

import (
	"context"
	"slices"

	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/custody/types"
)

// UrgentFor tells whether msg cannot wait behind the other messages of custody
// accounts, and for which account, whose threshold it returns. Urgent are a
// tightening of the limits, which is how members stop a stolen hot key, a review of
// penalties, and the approvals of both. Only a member can send them, and a proposal
// only if it is still open. It reads at most the account, the proposal and one id.
func (k Keeper) UrgentFor(ctx context.Context, msg sdk.Msg) (custodyID uint64, threshold uint32, urgent bool) {
	var member string
	var action types.CustodyAction
	switch m := msg.(type) {
	case *types.MsgCustodySetLimits:
		member, custodyID, action = m.MemberAddress, m.CustodyId, limitsAction(m)
	case *types.MsgCustodyReviewPenalties:
		member, custodyID = m.MemberAddress, m.CustodyId
		action.Content = &types.CustodyAction_ReviewPenalties{ReviewPenalties: &types.CustodyReviewPenalties{}}
	case *types.MsgCustodyApprove:
		proposal, err := k.proposal(ctx, m.ProposalId)
		if err != nil || proposal.CustodyId != m.CustodyId || proposal.Status != types.CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_OPEN {
			return 0, 0, false
		}
		member, custodyID, action = m.MemberAddress, m.CustodyId, proposal.Action
	default:
		return 0, 0, false
	}
	custody, err := k.memberCustody(ctx, member, custodyID)
	if err != nil {
		return 0, 0, false
	}
	switch action.Kind() {
	case types.CustodyActionKind_CUSTODY_ACTION_KIND_SET_LIMITS:
		urgent, err = custody.Limits.Tightens(*action.GetSetLimits())
		urgent = urgent && err == nil
	case types.CustodyActionKind_CUSTODY_ACTION_KIND_REVIEW_PENALTIES:
		urgent = slices.Contains(custody.AllowedActions, action.Kind())
	}
	if !urgent {
		return 0, 0, false
	}
	return custodyID, custody.Threshold, true
}
