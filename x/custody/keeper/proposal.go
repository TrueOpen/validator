package keeper

import (
	"context"
	"errors"
	"slices"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/custody/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// propose stores one action and counts the proposer's approval.
func (k Keeper) propose(ctx context.Context, member string, custodyID uint64, action types.CustodyAction) (types.CustodyProposal, error) {
	var none types.CustodyProposal
	custody, err := k.memberCustody(ctx, member, custodyID)
	if err != nil {
		return none, err
	}
	kind := action.Kind()
	if !types.AlwaysAllowed(kind) && !slices.Contains(custody.AllowedActions, kind) {
		return none, types.ErrActionNotAllowed.Wrap(kind.String())
	}
	if err := action.Validate(custody); err != nil {
		return none, types.ErrInvalidAction.Wrap(err.Error())
	}
	if err := k.checkAction(ctx, custody, action); err != nil {
		return none, err
	}
	if err := k.checkOwnWorker(ctx, member, action); err != nil {
		return none, err
	}
	if err := k.checkOpenProposals(ctx, custodyID, member, action); err != nil {
		return none, err
	}
	now, err := unixTime(ctx)
	if err != nil {
		return none, err
	}
	id, err := k.NextProposalID.Get(ctx)
	if err != nil {
		return none, err
	}
	if err := k.NextProposalID.Set(ctx, id+1); err != nil {
		return none, err
	}
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	hash, err := types.ActionHash(sdkCtx.ChainID(), custodyID, id, custody.MemberVersion, action)
	if err != nil {
		return none, types.ErrInvalidAction.Wrap(err.Error())
	}
	proposal := types.CustodyProposal{
		Id: id, CustodyId: custodyID, Kind: kind, Action: action,
		Status:          types.CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_OPEN,
		ProposerAddress: member,
		MemberVersion:   custody.MemberVersion,
		CreatedTime:     now,
		ExpiresTime:     now + custody.Limits.ProposalLifetimeSeconds,
		ActionHash:      hash,
	}
	if err := sdkCtx.EventManager().EmitTypedEvent(&types.EventCustodyProposed{
		CustodyId: custodyID, ProposalId: id, Kind: kind, ProposerAddress: member, ActionHash: hash,
	}); err != nil {
		return none, err
	}
	return k.addApproval(ctx, custody, proposal, member)
}

// checkAction holds the checks of an action that need other state. They run
// again, or are repeated by the module called, when the action executes.
func (k Keeper) checkAction(ctx context.Context, custody types.Custody, action types.CustodyAction) error {
	payable := func(value string) error {
		address, err := types.ParseAddress("address", value)
		if err != nil {
			return types.ErrInvalidAction.Wrap(err.Error())
		}
		if k.deps.Bank.BlockedAddr(address) {
			return types.ErrRecipientForbidden.Wrap(value)
		}
		return nil
	}
	// A custody account has no key, so as a member or hot operator it would only
	// look like a signer.
	signer := func(value string) error {
		if err := payable(value); err != nil {
			return err
		}
		address, err := types.ParseAddress("address", value)
		if err != nil {
			return err
		}
		isCustody, err := k.CustodyByAddress.Has(ctx, address)
		if err != nil {
			return err
		}
		if isCustody {
			return types.ErrInvalidAction.Wrapf("%s is a custody account, which cannot sign", value)
		}
		return nil
	}

	switch action.Kind() {
	case types.CustodyActionKind_CUSTODY_ACTION_KIND_TRANSFER:
		return payable(action.GetTransfer().RecipientAddress)
	case types.CustodyActionKind_CUSTODY_ACTION_KIND_CANCEL_TIMELOCKED, types.CustodyActionKind_CUSTODY_ACTION_KIND_ACCEPT_CANCELLER,
		types.CustodyActionKind_CUSTODY_ACTION_KIND_PROPOSE_EMERGENCY, types.CustodyActionKind_CUSTODY_ACTION_KIND_WITHDRAW_EMERGENCY,
		types.CustodyActionKind_CUSTODY_ACTION_KIND_VETO_EMERGENCY:
		if k.deps.Timelock == nil {
			return types.ErrNotImplemented.Wrap("the timelock")
		}
		// Refused now, before others approve something that has no effect.
		if withdraw := action.GetWithdrawEmergency(); withdraw != nil {
			return k.deps.Timelock.CheckEmergencyOpen(ctx, withdraw.EmergencyId)
		}
		if veto := action.GetVetoEmergency(); veto != nil {
			return k.deps.Timelock.CheckEmergencyOpen(ctx, veto.EmergencyId)
		}
	case types.CustodyActionKind_CUSTODY_ACTION_KIND_REVIEW_PENALTIES:
		if k.late.penalties == nil {
			return types.ErrNotImplemented.Wrap("penalty review")
		}
	case types.CustodyActionKind_CUSTODY_ACTION_KIND_MINT, types.CustodyActionKind_CUSTODY_ACTION_KIND_REMINT,
		types.CustodyActionKind_CUSTODY_ACTION_KIND_RESUME_ISSUANCE, types.CustodyActionKind_CUSTODY_ACTION_KIND_SET_ISSUANCE_PARAMS:
		return k.checkIssuance(ctx, custody, action)
	case types.CustodyActionKind_CUSTODY_ACTION_KIND_RESOLVE_SETTLEMENT_REVIEW,
		types.CustodyActionKind_CUSTODY_ACTION_KIND_RESOLVE_CONVICTION_REVIEW,
		types.CustodyActionKind_CUSTODY_ACTION_KIND_DISMISS_FREEZE_CAUSE:
		_, err := k.reviewedWorker(ctx, action)
		return err
	case types.CustodyActionKind_CUSTODY_ACTION_KIND_SET_MEMBERS:
		content := action.GetSetMembers()
		if content.Threshold == custody.Threshold && slices.Equal(content.MemberAddresses, custody.MemberAddresses) {
			return types.ErrInvalidAction.Wrap("the members and the threshold are already these")
		}
		if err := k.rules.ValidateThreshold(sdk.UnwrapSDKContext(ctx).ChainID(), len(content.MemberAddresses), content.Threshold); err != nil {
			return types.ErrInvalidAction.Wrap(err.Error())
		}
		for _, member := range content.MemberAddresses {
			if err := signer(member); err != nil {
				return err
			}
		}
	case types.CustodyActionKind_CUSTODY_ACTION_KIND_SET_LIMITS:
		limits := action.GetSetLimits()
		if err := k.rules.ValidateHotKey(sdk.UnwrapSDKContext(ctx).ChainID(), custody.Id, *limits); err != nil {
			return types.ErrInvalidAction.Wrap(err.Error())
		}
		if limits.HotOperatorAddress != "" {
			if err := signer(limits.HotOperatorAddress); err != nil {
				return err
			}
		}
		for _, destination := range limits.HotDestinationAddresses {
			if err := payable(destination); err != nil {
				return err
			}
		}
	}
	return nil
}

// reviewedWorker returns the Worker an action decides about, or nothing for another action.
func (k Keeper) reviewedWorker(ctx context.Context, action types.CustodyAction) (string, error) {
	if !types.WorkerReviewActionKind(action.Kind()) {
		return "", nil
	}
	if k.late.workers == nil {
		return "", types.ErrNotImplemented.Wrap("reviews of a Worker")
	}
	if review := action.GetResolveSettlementReview(); review != nil {
		return k.late.workers.SettlementCaseWorker(ctx, review.CaseId)
	}
	if review := action.GetResolveConvictionReview(); review != nil {
		return k.late.workers.ConvictionCaseWorker(ctx, review.CaseId)
	}
	return action.GetDismissFreezeCause().WorkerAddress, nil
}

// checkOwnWorker keeps a member out of a decision about the Worker it runs. x/task sees
// only the account. A case that is closed and pruned while a proposal is open names no
// Worker any more and nothing can be decided about it: the proposal can still be cancelled,
// or fail at its last approval, and need not hold its place until it expires.
func (k Keeper) checkOwnWorker(ctx context.Context, member string, action types.CustodyAction) error {
	worker, err := k.reviewedWorker(ctx, action)
	if errors.Is(err, types.ErrNotFound) {
		return nil
	}
	if err != nil || worker == "" {
		return err
	}
	own, err := k.late.workers.IsWorkerSigner(ctx, worker, member)
	if err != nil {
		return err
	}
	if own {
		return types.ErrOwnWorker.Wrap(worker)
	}
	return nil
}

// checkIssuance refuses, before others approve it, what x/issuance would refuse now.
func (k Keeper) checkIssuance(ctx context.Context, custody types.Custody, action types.CustodyAction) error {
	if k.deps.Issuance == nil {
		return types.ErrNotImplemented.Wrap("issuance")
	}
	if custody.Id != types.IssuerCustodyID {
		return types.ErrActionNotAllowed.Wrap(action.Kind().String())
	}
	if resume := action.GetResumeIssuance(); resume != nil {
		return k.deps.Issuance.CheckResume(ctx)
	}
	if params := action.GetSetIssuanceParams(); params != nil {
		return k.deps.Issuance.CheckParams(ctx, params.ExpectedVersion, params.Params())
	}
	_, err := k.createdAmount(ctx, action)
	return err
}

// createdAmount checks a mint or a remint and returns what it creates.
func (k Keeper) createdAmount(ctx context.Context, action types.CustodyAction) (uint64, error) {
	if remint := action.GetRemint(); remint != nil {
		return k.deps.Issuance.CheckRemint(ctx, remint.BurnSequence)
	}
	mint := action.GetMint()
	amount, err := shared.ParseAmount(mint.Amount)
	if err != nil {
		return 0, err
	}
	return amount, k.deps.Issuance.CheckMint(ctx, mint.RecipientAddress, amount, mint.DepositReference)
}

// checkOpenProposals refuses one more proposal of a member who has too many open.
// Those that a tightening of the limits closed do not count and are cleared away. The
// refusal of an emergency upgrade has a place of its own, one per member and upgrade,
// so that nothing else can take it.
func (k Keeper) checkOpenProposals(ctx context.Context, custodyID uint64, member string, action types.CustodyAction) error {
	var open []uint64
	if err := k.ActiveProposals.Walk(ctx, collections.NewSuperPrefixedTripleRange[uint64, string, uint64](custodyID, member),
		func(key activeKey) (bool, error) {
			open = append(open, key.K3())
			return false, nil
		}); err != nil {
		return err
	}
	veto := action.GetVetoEmergency()
	if veto == nil && len(open) < types.MaxOpenProposalsPerMember {
		return nil
	}
	count := 0
	for _, id := range open {
		p, err := k.proposal(ctx, id)
		if err != nil {
			return err
		}
		other := p.Action.GetVetoEmergency()
		switch {
		case !p.Active():
			if err := k.closeSuperseded(ctx, p); err != nil {
				return err
			}
		case other == nil:
			count++
		case veto != nil && other.EmergencyId == veto.EmergencyId:
			return types.ErrTooManyProposals.Wrapf("proposal %d refuses emergency upgrade %d already", p.Id, veto.EmergencyId)
		}
	}
	if veto == nil && count >= types.MaxOpenProposalsPerMember {
		return types.ErrTooManyProposals.Wrapf("at most %d", types.MaxOpenProposalsPerMember)
	}
	return nil
}

// addApproval counts one approval. The one that reaches the threshold executes
// the action or starts its delay.
func (k Keeper) addApproval(ctx context.Context, custody types.Custody, p types.CustodyProposal, member string) (types.CustodyProposal, error) {
	p.ApprovalAddresses = append(p.ApprovalAddresses, member)
	reached := uint64(len(p.ApprovalAddresses)) >= uint64(custody.Threshold)
	event := &types.EventCustodyApproved{
		CustodyId: p.CustodyId, ProposalId: p.Id, MemberAddress: member,
		ApprovalCount: uint32(len(p.ApprovalAddresses)), Threshold: custody.Threshold,
	}
	if reached {
		now, err := unixTime(ctx)
		if err != nil {
			return p, err
		}
		delay, err := k.delay(ctx, custody, p.Action)
		if err != nil {
			return p, err
		}
		p.ExecutableTime = now + delay
		if delay != 0 {
			// Refused rather than left to expire, so that the members notice.
			if p.ExecutableTime >= p.ExpiresTime {
				return p, types.ErrApprovalTooLate.Wrapf("executable at %d, expires at %d", p.ExecutableTime, p.ExpiresTime)
			}
			p.Status = types.CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_WAITING
			event.ExecutableTime = p.ExecutableTime
		}
	}
	if err := k.Proposals.Set(ctx, p.Id, p); err != nil {
		return p, err
	}
	if err := k.indexProposal(ctx, p); err != nil {
		return p, err
	}
	if err := sdk.UnwrapSDKContext(ctx).EventManager().EmitTypedEvent(event); err != nil {
		return p, err
	}
	if !reached || p.Status == types.CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_WAITING {
		return p, nil
	}
	return k.execute(ctx, custody, p)
}

// delay is how long an approved action waits. An action not named here waits.
func (k Keeper) delay(ctx context.Context, custody types.Custody, action types.CustodyAction) (uint64, error) {
	switch action.Kind() {
	case types.CustodyActionKind_CUSTODY_ACTION_KIND_CANCEL_TIMELOCKED,
		types.CustodyActionKind_CUSTODY_ACTION_KIND_ACCEPT_CANCELLER,
		types.CustodyActionKind_CUSTODY_ACTION_KIND_PROPOSE_EMERGENCY,
		types.CustodyActionKind_CUSTODY_ACTION_KIND_WITHDRAW_EMERGENCY,
		types.CustodyActionKind_CUSTODY_ACTION_KIND_VETO_EMERGENCY,
		types.CustodyActionKind_CUSTODY_ACTION_KIND_REVIEW_PENALTIES,
		types.CustodyActionKind_CUSTODY_ACTION_KIND_RESOLVE_SETTLEMENT_REVIEW,
		types.CustodyActionKind_CUSTODY_ACTION_KIND_RESOLVE_CONVICTION_REVIEW,
		types.CustodyActionKind_CUSTODY_ACTION_KIND_DISMISS_FREEZE_CAUSE,
		types.CustodyActionKind_CUSTODY_ACTION_KIND_RESUME_ISSUANCE:
		return 0, nil
	case types.CustodyActionKind_CUSTODY_ACTION_KIND_MINT, types.CustodyActionKind_CUSTODY_ACTION_KIND_REMINT:
		// The last approval is refused, and the proposal stays open, when the mint could
		// not run now, for example while mints are stopped or above the limit of the day.
		if _, err := k.createdAmount(ctx, action); err != nil || action.GetMint() != nil {
			return 0, err
		}
		// A remint waits whatever its amount. The chain cannot see whether the bank paid the
		// burn after all, so every member gets the time to find out and cancel it.
	case types.CustodyActionKind_CUSTODY_ACTION_KIND_SET_LIMITS:
		if k.rules.TighteningIsImmediate {
			if tightens, err := custody.Limits.Tightens(*action.GetSetLimits()); err != nil || tightens {
				return 0, err
			}
		}
	case types.CustodyActionKind_CUSTODY_ACTION_KIND_SET_ISSUANCE_PARAMS:
		if k.rules.TighteningIsImmediate {
			// One written for other limits than those in force must not get this far.
			if err := k.checkIssuance(ctx, custody, action); err != nil {
				return 0, err
			}
			if tightens, err := k.deps.Issuance.TightensParams(ctx, action.GetSetIssuanceParams().Params()); err != nil || tightens {
				return 0, err
			}
		}
	case types.CustodyActionKind_CUSTODY_ACTION_KIND_TRANSFER:
		if custody.Limits.UnlimitedDaily {
			return 0, nil
		}
		amount, err := shared.ParseAmount(action.GetTransfer().Amount)
		if err != nil {
			return 0, err
		}
		usage, err := k.today(ctx, custody.Id)
		if err != nil {
			return 0, err
		}
		if _, ok, err := fits(custody.Limits.DailyLimit, usage.NormalUsed, amount); err != nil || ok {
			return 0, err
		}
	}
	return custody.Limits.DelaySeconds, nil
}

// approve is a repeat of propose's approval by another member. A second
// approval of the same member changes nothing.
func (k Keeper) approve(ctx context.Context, msg *types.MsgCustodyApprove) (types.CustodyProposal, error) {
	p, custody, err := k.votable(ctx, msg.MemberAddress, msg.ProposalId)
	if err != nil {
		return p, err
	}
	if p.CustodyId != msg.CustodyId || p.ActionHash != msg.ActionHash {
		return p, types.ErrActionMismatch
	}
	if slices.Contains(p.ApprovalAddresses, msg.MemberAddress) {
		return p, nil
	}
	if p.Status != types.CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_OPEN {
		return p, types.ErrProposalClosed.Wrap("already approved")
	}
	if err := k.checkOwnWorker(ctx, msg.MemberAddress, p.Action); err != nil {
		return p, err
	}
	return k.addApproval(ctx, custody, p, msg.MemberAddress)
}

func (k Keeper) cancel(ctx context.Context, msg *types.MsgCustodyCancel) (types.CustodyProposalStatus, error) {
	p, custody, err := k.votable(ctx, msg.MemberAddress, msg.ProposalId)
	if err != nil {
		return p.Status, err
	}
	if slices.Contains(p.CancelAddresses, msg.MemberAddress) {
		return p.Status, nil
	}
	if err := k.checkOwnWorker(ctx, msg.MemberAddress, p.Action); err != nil {
		return p.Status, err
	}
	needsThreshold := types.CancelNeedsThreshold(p.Kind)
	if limits := p.Action.GetSetLimits(); limits != nil && k.rules.TighteningCancelNeedsThreshold {
		if needsThreshold, err = custody.Limits.Tightens(*limits); err != nil {
			return p.Status, err
		}
	}
	if params := p.Action.GetSetIssuanceParams(); params != nil && k.deps.Issuance != nil && k.rules.TighteningCancelNeedsThreshold {
		// One written for other limits can never run, so any member may clear it away.
		if k.deps.Issuance.CheckParams(ctx, params.ExpectedVersion, params.Params()) == nil {
			if needsThreshold, err = k.deps.Issuance.TightensParams(ctx, params.Params()); err != nil {
				return p.Status, err
			}
		}
	}
	p.CancelAddresses = append(p.CancelAddresses, msg.MemberAddress)
	if needsThreshold && uint64(len(p.CancelAddresses)) < uint64(custody.Threshold) {
		return p.Status, k.Proposals.Set(ctx, p.Id, p)
	}
	cancelled := types.CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_CANCELLED
	return cancelled, k.closeProposal(ctx, p, cancelled, "cancelled by members")
}

// votable loads a proposal the member may still approve or cancel.
func (k Keeper) votable(ctx context.Context, member string, proposalID uint64) (types.CustodyProposal, types.Custody, error) {
	p, err := k.proposal(ctx, proposalID)
	if err != nil {
		return p, types.Custody{}, err
	}
	custody, err := k.memberCustody(ctx, member, p.CustodyId)
	if err != nil {
		return p, custody, err
	}
	if !p.Active() || p.MemberVersion != custody.MemberVersion {
		return p, custody, types.ErrProposalClosed.Wrap(p.Status.String())
	}
	now, err := unixTime(ctx)
	if err != nil {
		return p, custody, err
	}
	if now >= p.ExpiresTime {
		return p, custody, types.ErrProposalExpired
	}
	return p, custody, nil
}

func (k Keeper) memberCustody(ctx context.Context, member string, custodyID uint64) (types.Custody, error) {
	custody, err := k.custody(ctx, custodyID)
	if err != nil {
		return custody, err
	}
	if !slices.Contains(custody.MemberAddresses, member) {
		return custody, types.ErrNotMember
	}
	return custody, nil
}
