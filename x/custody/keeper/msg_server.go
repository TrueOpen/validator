package keeper

import (
	"context"
	"slices"

	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/custody/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// msgServer answers Unimplemented for the messages of modules this chain does not have.
// The application also closes them before they are routed.
type msgServer struct {
	types.UnimplementedMsgServer
	k Keeper
}

func NewMsgServerImpl(k Keeper) types.MsgServer { return &msgServer{k: k} }

func (m *msgServer) CustodyTransfer(ctx context.Context, msg *types.MsgCustodyTransfer) (*types.MsgCustodyTransferResponse, error) {
	p, err := m.k.propose(ctx, msg.MemberAddress, msg.CustodyId, types.CustodyAction{Content: &types.CustodyAction_Transfer{
		Transfer: &types.CustodyTransfer{RecipientAddress: msg.RecipientAddress, Amount: msg.Amount},
	}})
	if err != nil {
		return nil, err
	}
	return &types.MsgCustodyTransferResponse{ProposalId: p.Id, Status: p.Status}, nil
}

func (m *msgServer) CustodyCancelTimelocked(ctx context.Context, msg *types.MsgCustodyCancelTimelocked) (*types.MsgCustodyCancelTimelockedResponse, error) {
	p, err := m.k.propose(ctx, msg.MemberAddress, msg.CustodyId, types.CustodyAction{Content: &types.CustodyAction_CancelTimelocked{
		CancelTimelocked: &types.CustodyCancelTimelocked{OperationId: msg.OperationId, Reason: msg.Reason},
	}})
	if err != nil {
		return nil, err
	}
	return &types.MsgCustodyCancelTimelockedResponse{ProposalId: p.Id, Status: p.Status}, nil
}

func (m *msgServer) CustodyAcceptCanceller(ctx context.Context, msg *types.MsgCustodyAcceptCanceller) (*types.MsgCustodyAcceptCancellerResponse, error) {
	p, err := m.k.propose(ctx, msg.MemberAddress, msg.CustodyId, types.CustodyAction{Content: &types.CustodyAction_AcceptCanceller{
		AcceptCanceller: &types.CustodyAcceptCanceller{Reason: msg.Reason},
	}})
	if err != nil {
		return nil, err
	}
	return &types.MsgCustodyAcceptCancellerResponse{ProposalId: p.Id, Status: p.Status}, nil
}

func (m *msgServer) CustodyProposeEmergency(ctx context.Context, msg *types.MsgCustodyProposeEmergency) (*types.MsgCustodyProposeEmergencyResponse, error) {
	p, err := m.k.propose(ctx, msg.MemberAddress, msg.CustodyId, types.CustodyAction{Content: &types.CustodyAction_ProposeEmergency{
		ProposeEmergency: &types.CustodyProposeEmergency{
			Name: msg.Name, Binaries: msg.Binaries, Reference: msg.Reference,
			ReplacesName: msg.ReplacesName, ReplacesHeight: msg.ReplacesHeight, ReplacesInfo: msg.ReplacesInfo,
		},
	}})
	if err != nil {
		return nil, err
	}
	return &types.MsgCustodyProposeEmergencyResponse{ProposalId: p.Id, Status: p.Status}, nil
}

func (m *msgServer) CustodyWithdrawEmergency(ctx context.Context, msg *types.MsgCustodyWithdrawEmergency) (*types.MsgCustodyWithdrawEmergencyResponse, error) {
	p, err := m.k.propose(ctx, msg.MemberAddress, msg.CustodyId, types.CustodyAction{Content: &types.CustodyAction_WithdrawEmergency{
		WithdrawEmergency: &types.CustodyWithdrawEmergency{EmergencyId: msg.EmergencyId, Reason: msg.Reason},
	}})
	if err != nil {
		return nil, err
	}
	return &types.MsgCustodyWithdrawEmergencyResponse{ProposalId: p.Id, Status: p.Status}, nil
}

func (m *msgServer) CustodyVetoEmergency(ctx context.Context, msg *types.MsgCustodyVetoEmergency) (*types.MsgCustodyVetoEmergencyResponse, error) {
	p, err := m.k.propose(ctx, msg.MemberAddress, msg.CustodyId, types.CustodyAction{Content: &types.CustodyAction_VetoEmergency{
		VetoEmergency: &types.CustodyVetoEmergency{EmergencyId: msg.EmergencyId, Reason: msg.Reason},
	}})
	if err != nil {
		return nil, err
	}
	return &types.MsgCustodyVetoEmergencyResponse{ProposalId: p.Id, Status: p.Status}, nil
}

func (m *msgServer) CustodyMint(ctx context.Context, msg *types.MsgCustodyMint) (*types.MsgCustodyMintResponse, error) {
	p, err := m.k.propose(ctx, msg.MemberAddress, msg.CustodyId, types.CustodyAction{Content: &types.CustodyAction_Mint{
		Mint: &types.CustodyMint{RecipientAddress: msg.RecipientAddress, Amount: msg.Amount, DepositReference: msg.DepositReference},
	}})
	if err != nil {
		return nil, err
	}
	return &types.MsgCustodyMintResponse{ProposalId: p.Id, Status: p.Status}, nil
}

func (m *msgServer) CustodyRemint(ctx context.Context, msg *types.MsgCustodyRemint) (*types.MsgCustodyRemintResponse, error) {
	p, err := m.k.propose(ctx, msg.MemberAddress, msg.CustodyId, types.CustodyAction{Content: &types.CustodyAction_Remint{
		Remint: &types.CustodyRemint{BurnSequence: msg.BurnSequence, Reason: msg.Reason},
	}})
	if err != nil {
		return nil, err
	}
	return &types.MsgCustodyRemintResponse{ProposalId: p.Id, Status: p.Status}, nil
}

func (m *msgServer) CustodyResumeIssuance(ctx context.Context, msg *types.MsgCustodyResumeIssuance) (*types.MsgCustodyResumeIssuanceResponse, error) {
	p, err := m.k.propose(ctx, msg.MemberAddress, msg.CustodyId, types.CustodyAction{Content: &types.CustodyAction_ResumeIssuance{
		ResumeIssuance: &types.CustodyResumeIssuance{Reason: msg.Reason},
	}})
	if err != nil {
		return nil, err
	}
	return &types.MsgCustodyResumeIssuanceResponse{ProposalId: p.Id, Status: p.Status}, nil
}

func (m *msgServer) CustodySetIssuanceParams(ctx context.Context, msg *types.MsgCustodySetIssuanceParams) (*types.MsgCustodySetIssuanceParamsResponse, error) {
	p, err := m.k.propose(ctx, msg.MemberAddress, msg.CustodyId, types.CustodyAction{Content: &types.CustodyAction_SetIssuanceParams{
		SetIssuanceParams: &types.CustodySetIssuanceParams{
			ExpectedVersion: msg.ExpectedVersion, MintLimit: msg.MintLimit, DailyMintLimit: msg.DailyMintLimit, MinBurnAmount: msg.MinBurnAmount,
		},
	}})
	if err != nil {
		return nil, err
	}
	return &types.MsgCustodySetIssuanceParamsResponse{ProposalId: p.Id, Status: p.Status}, nil
}

// CustodyPauseIssuance is no proposal: whoever sees something wrong stops the mints alone.
func (m *msgServer) CustodyPauseIssuance(ctx context.Context, msg *types.MsgCustodyPauseIssuance) (*types.MsgCustodyPauseIssuanceResponse, error) {
	custody, err := m.k.memberCustody(ctx, msg.MemberAddress, msg.CustodyId)
	if err != nil {
		return nil, err
	}
	if m.k.deps.Issuance == nil {
		return nil, types.ErrNotImplemented.Wrap("issuance")
	}
	if !mayPause(custody) {
		return nil, types.ErrActionNotAllowed.Wrap("stop the mints")
	}
	if err := types.ValidateReason(msg.Reason); err != nil {
		return nil, types.ErrInvalidAction.Wrap(err.Error())
	}
	changed, err := m.k.deps.Issuance.PauseFor(ctx, msg.MemberAddress, msg.Reason)
	if err != nil {
		return nil, err
	}
	status := shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED
	if !changed {
		// A stop that changes nothing keeps the proposals to end it. Otherwise one member
		// could hold off the resume for ever.
		status = shared.MutationStatusV1_MUTATION_STATUS_V1_NOOP
		return &types.MsgCustodyPauseIssuanceResponse{Status: status}, nil
	}
	// A proposal written for an earlier stop must not end this one.
	floor, err := m.k.NextProposalID.Get(ctx)
	if err != nil {
		return nil, err
	}
	if err := m.k.ResumeFloor.Set(ctx, custody.Id, floor); err != nil {
		return nil, err
	}
	return &types.MsgCustodyPauseIssuanceResponse{Status: status}, nil
}

// mayPause asks for the account that mints.
func mayPause(custody types.Custody) bool {
	return custody.Id == types.IssuerCustodyID && slices.Contains(custody.AllowedActions, types.CustodyActionKind_CUSTODY_ACTION_KIND_MINT)
}

func (m *msgServer) CustodyReviewPenalties(ctx context.Context, msg *types.MsgCustodyReviewPenalties) (*types.MsgCustodyReviewPenaltiesResponse, error) {
	p, err := m.k.propose(ctx, msg.MemberAddress, msg.CustodyId, types.CustodyAction{Content: &types.CustodyAction_ReviewPenalties{
		ReviewPenalties: &types.CustodyReviewPenalties{PenaltyKind: msg.PenaltyKind, Decision: msg.Decision, PenaltyIds: msg.PenaltyIds, Reason: msg.Reason},
	}})
	if err != nil {
		return nil, err
	}
	return &types.MsgCustodyReviewPenaltiesResponse{ProposalId: p.Id, Status: p.Status}, nil
}

func (m *msgServer) CustodyResolveSettlementReview(ctx context.Context, msg *types.MsgCustodyResolveSettlementReview) (*types.MsgCustodyResolveSettlementReviewResponse, error) {
	p, err := m.k.propose(ctx, msg.MemberAddress, msg.CustodyId, types.CustodyAction{Content: &types.CustodyAction_ResolveSettlementReview{
		ResolveSettlementReview: &types.CustodyResolveSettlementReview{CaseId: msg.CaseId, Decision: msg.Decision, TaskIds: msg.TaskIds, Reason: msg.Reason},
	}})
	if err != nil {
		return nil, err
	}
	return &types.MsgCustodyResolveSettlementReviewResponse{ProposalId: p.Id, Status: p.Status}, nil
}

func (m *msgServer) CustodyResolveConvictionReview(ctx context.Context, msg *types.MsgCustodyResolveConvictionReview) (*types.MsgCustodyResolveConvictionReviewResponse, error) {
	p, err := m.k.propose(ctx, msg.MemberAddress, msg.CustodyId, types.CustodyAction{Content: &types.CustodyAction_ResolveConvictionReview{
		ResolveConvictionReview: &types.CustodyResolveConvictionReview{CaseId: msg.CaseId, Decision: msg.Decision, Reason: msg.Reason},
	}})
	if err != nil {
		return nil, err
	}
	return &types.MsgCustodyResolveConvictionReviewResponse{ProposalId: p.Id, Status: p.Status}, nil
}

func (m *msgServer) CustodyDismissFreezeCause(ctx context.Context, msg *types.MsgCustodyDismissFreezeCause) (*types.MsgCustodyDismissFreezeCauseResponse, error) {
	p, err := m.k.propose(ctx, msg.MemberAddress, msg.CustodyId, types.CustodyAction{Content: &types.CustodyAction_DismissFreezeCause{
		DismissFreezeCause: &types.CustodyDismissFreezeCause{
			WorkerAddress: msg.WorkerAddress, FreezeId: msg.FreezeId, Cause: msg.Cause, TaskId: msg.TaskId, Reason: msg.Reason,
		},
	}})
	if err != nil {
		return nil, err
	}
	return &types.MsgCustodyDismissFreezeCauseResponse{ProposalId: p.Id, Status: p.Status}, nil
}

func (m *msgServer) CustodySetMembers(ctx context.Context, msg *types.MsgCustodySetMembers) (*types.MsgCustodySetMembersResponse, error) {
	p, err := m.k.propose(ctx, msg.MemberAddress, msg.CustodyId, types.CustodyAction{Content: &types.CustodyAction_SetMembers{
		SetMembers: &types.CustodySetMembers{MemberAddresses: msg.MemberAddresses, Threshold: msg.Threshold},
	}})
	if err != nil {
		return nil, err
	}
	return &types.MsgCustodySetMembersResponse{ProposalId: p.Id, Status: p.Status}, nil
}

func (m *msgServer) CustodySetLimits(ctx context.Context, msg *types.MsgCustodySetLimits) (*types.MsgCustodySetLimitsResponse, error) {
	p, err := m.k.propose(ctx, msg.MemberAddress, msg.CustodyId, limitsAction(msg))
	if err != nil {
		return nil, err
	}
	return &types.MsgCustodySetLimitsResponse{ProposalId: p.Id, Status: p.Status}, nil
}

func limitsAction(msg *types.MsgCustodySetLimits) types.CustodyAction {
	return types.CustodyAction{Content: &types.CustodyAction_SetLimits{
		SetLimits: &types.CustodyLimits{
			DailyLimit: zeroIfOmitted(msg.DailyLimit), UnlimitedDaily: msg.UnlimitedDaily,
			DelaySeconds: msg.DelaySeconds, ProposalLifetimeSeconds: msg.ProposalLifetimeSeconds,
			HotOperatorAddress: msg.HotOperatorAddress, HotDailyLimit: zeroIfOmitted(msg.HotDailyLimit),
			HotDestinationAddresses: msg.HotDestinationAddresses,
		},
	}}
}

// zeroIfOmitted stores the canonical zero, because MsgCustodySetLimits sets an
// omitted field to zero.
func zeroIfOmitted(amount shared.Amount) shared.Amount {
	if amount.AtomicUnits == "" {
		return shared.NewAmount(0)
	}
	return amount
}

func (m *msgServer) CustodyApprove(ctx context.Context, msg *types.MsgCustodyApprove) (*types.MsgCustodyApproveResponse, error) {
	p, err := m.k.approve(ctx, msg)
	if err != nil {
		return nil, err
	}
	response := &types.MsgCustodyApproveResponse{Status: p.Status}
	if p.Status == types.CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_WAITING {
		response.ExecutableTime = p.ExecutableTime
	}
	return response, nil
}

func (m *msgServer) CustodyCancel(ctx context.Context, msg *types.MsgCustodyCancel) (*types.MsgCustodyCancelResponse, error) {
	status, err := m.k.cancel(ctx, msg)
	if err != nil {
		return nil, err
	}
	return &types.MsgCustodyCancelResponse{Status: status}, nil
}

func (m *msgServer) CustodyHotWithdraw(ctx context.Context, msg *types.MsgCustodyHotWithdraw) (*types.MsgCustodyHotWithdrawResponse, error) {
	custody, err := m.k.custody(ctx, msg.CustodyId)
	if err != nil {
		return nil, err
	}
	limits := custody.Limits
	if limits.HotOperatorAddress == "" || limits.HotOperatorAddress != msg.HotOperatorAddress {
		return nil, types.ErrNotHotOperator
	}
	if !slices.Contains(limits.HotDestinationAddresses, msg.RecipientAddress) {
		return nil, types.ErrHotDestination.Wrap(msg.RecipientAddress)
	}
	amount, err := shared.ParseAmount(msg.Amount)
	if err != nil {
		return nil, types.ErrInvalidAction.Wrap(err.Error())
	}
	if amount == 0 {
		return nil, types.ErrInvalidAction.Wrap("amount must be positive")
	}
	usage, err := m.k.today(ctx, custody.Id)
	if err != nil {
		return nil, err
	}
	remaining, ok, err := fits(limits.HotDailyLimit, usage.HotUsed, amount)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, types.ErrHotLimit.Wrapf("used %s of %s", usage.HotUsed.AtomicUnits, limits.HotDailyLimit.AtomicUnits)
	}
	if err := m.k.pay(ctx, custody.Id, msg.RecipientAddress, amount, true); err != nil {
		return nil, err
	}
	if err := sdk.UnwrapSDKContext(ctx).EventManager().EmitTypedEvent(&types.EventCustodyHotWithdrawn{
		CustodyId: custody.Id, Amount: msg.Amount, SourceAddress: custody.Address, DestinationAddress: msg.RecipientAddress,
	}); err != nil {
		return nil, err
	}
	return &types.MsgCustodyHotWithdrawResponse{
		HotRemaining: shared.NewAmount(remaining), Status: shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED,
	}, nil
}
