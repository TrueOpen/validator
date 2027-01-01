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
// penalties, a decision about a Worker and its unpaid orders, which has a time limit, the
// cancellation of a timelocked operation, what the lane for emergency upgrades needs, the
// stop of all mints and its end, and the approvals of these. Only a member can send them,
// and an approval only while the proposal is open. It reads at most the account, the
// proposal and one id.
func (k Keeper) UrgentFor(ctx context.Context, msg sdk.Msg) (custodyID uint64, threshold uint32, urgent bool) {
	var member string
	var action types.CustodyAction
	pause := false
	switch m := msg.(type) {
	case *types.MsgCustodySetLimits:
		member, custodyID, action = m.MemberAddress, m.CustodyId, limitsAction(m)
	case *types.MsgCustodyReviewPenalties:
		member, custodyID = m.MemberAddress, m.CustodyId
		action.Content = &types.CustodyAction_ReviewPenalties{ReviewPenalties: &types.CustodyReviewPenalties{}}
	case *types.MsgCustodyResolveSettlementReview:
		member, custodyID = m.MemberAddress, m.CustodyId
		action.Content = &types.CustodyAction_ResolveSettlementReview{ResolveSettlementReview: &types.CustodyResolveSettlementReview{}}
	case *types.MsgCustodyResolveConvictionReview:
		member, custodyID = m.MemberAddress, m.CustodyId
		action.Content = &types.CustodyAction_ResolveConvictionReview{ResolveConvictionReview: &types.CustodyResolveConvictionReview{}}
	case *types.MsgCustodyDismissFreezeCause:
		member, custodyID = m.MemberAddress, m.CustodyId
		action.Content = &types.CustodyAction_DismissFreezeCause{DismissFreezeCause: &types.CustodyDismissFreezeCause{}}
	case *types.MsgCustodyCancelTimelocked:
		member, custodyID = m.MemberAddress, m.CustodyId
		action.Content = &types.CustodyAction_CancelTimelocked{CancelTimelocked: &types.CustodyCancelTimelocked{}}
	case *types.MsgCustodyProposeEmergency:
		member, custodyID = m.MemberAddress, m.CustodyId
		action.Content = &types.CustodyAction_ProposeEmergency{ProposeEmergency: &types.CustodyProposeEmergency{}}
	case *types.MsgCustodyWithdrawEmergency:
		member, custodyID = m.MemberAddress, m.CustodyId
		action.Content = &types.CustodyAction_WithdrawEmergency{WithdrawEmergency: &types.CustodyWithdrawEmergency{}}
	case *types.MsgCustodyVetoEmergency:
		member, custodyID = m.MemberAddress, m.CustodyId
		action.Content = &types.CustodyAction_VetoEmergency{VetoEmergency: &types.CustodyVetoEmergency{}}
	case *types.MsgCustodyResumeIssuance:
		member, custodyID = m.MemberAddress, m.CustodyId
		action.Content = &types.CustodyAction_ResumeIssuance{ResumeIssuance: &types.CustodyResumeIssuance{}}
	case *types.MsgCustodyPauseIssuance:
		// It is no proposal and has no action kind.
		member, custodyID, pause = m.MemberAddress, m.CustodyId, true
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
	case types.CustodyActionKind_CUSTODY_ACTION_KIND_UNSPECIFIED:
		urgent = pause && mayPause(custody)
	case types.CustodyActionKind_CUSTODY_ACTION_KIND_SET_LIMITS:
		next := *action.GetSetLimits()
		tightens, err := custody.Limits.Tightens(next)
		if err != nil || !tightens {
			return 0, 0, false
		}
		// Limits equal to those in force tighten nothing.
		same, err := next.Tightens(custody.Limits)
		urgent = err == nil && !same
	case types.CustodyActionKind_CUSTODY_ACTION_KIND_REVIEW_PENALTIES,
		types.CustodyActionKind_CUSTODY_ACTION_KIND_RESOLVE_SETTLEMENT_REVIEW,
		types.CustodyActionKind_CUSTODY_ACTION_KIND_RESOLVE_CONVICTION_REVIEW,
		types.CustodyActionKind_CUSTODY_ACTION_KIND_DISMISS_FREEZE_CAUSE,
		types.CustodyActionKind_CUSTODY_ACTION_KIND_CANCEL_TIMELOCKED,
		types.CustodyActionKind_CUSTODY_ACTION_KIND_PROPOSE_EMERGENCY,
		types.CustodyActionKind_CUSTODY_ACTION_KIND_WITHDRAW_EMERGENCY,
		types.CustodyActionKind_CUSTODY_ACTION_KIND_VETO_EMERGENCY,
		types.CustodyActionKind_CUSTODY_ACTION_KIND_RESUME_ISSUANCE:
		urgent = slices.Contains(custody.AllowedActions, action.Kind())
	}
	if !urgent {
		return 0, 0, false
	}
	return custodyID, custody.Threshold, true
}
