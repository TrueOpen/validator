package keeper

import (
	"context"
	"slices"

	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/custody/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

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

func (m *msgServer) CustodyAllocateBootstrap(ctx context.Context, msg *types.MsgCustodyAllocateBootstrap) (*types.MsgCustodyAllocateBootstrapResponse, error) {
	p, err := m.k.propose(ctx, msg.MemberAddress, msg.CustodyId, types.CustodyAction{Content: &types.CustodyAction_AllocateBootstrap{
		AllocateBootstrap: &types.CustodyAllocateBootstrap{Address: msg.Address, Role: msg.Role, Amount: msg.Amount, ExpiryDay: msg.ExpiryDay, VerifiedCards: msg.VerifiedCards},
	}})
	if err != nil {
		return nil, err
	}
	return &types.MsgCustodyAllocateBootstrapResponse{ProposalId: p.Id, Status: p.Status}, nil
}

func (m *msgServer) CustodyRecallBootstrap(ctx context.Context, msg *types.MsgCustodyRecallBootstrap) (*types.MsgCustodyRecallBootstrapResponse, error) {
	p, err := m.k.propose(ctx, msg.MemberAddress, msg.CustodyId, types.CustodyAction{Content: &types.CustodyAction_RecallBootstrap{
		RecallBootstrap: &types.CustodyRecallBootstrap{Address: msg.Address, Role: msg.Role, Amount: msg.Amount},
	}})
	if err != nil {
		return nil, err
	}
	return &types.MsgCustodyRecallBootstrapResponse{ProposalId: p.Id, Status: p.Status}, nil
}

func (m *msgServer) CustodyClaimVested(ctx context.Context, msg *types.MsgCustodyClaimVested) (*types.MsgCustodyClaimVestedResponse, error) {
	p, err := m.k.propose(ctx, msg.MemberAddress, msg.CustodyId, types.CustodyAction{Content: &types.CustodyAction_ClaimVested{
		ClaimVested: &types.CustodyClaimVested{GrantId: msg.GrantId},
	}})
	if err != nil {
		return nil, err
	}
	return &types.MsgCustodyClaimVestedResponse{ProposalId: p.Id, Status: p.Status}, nil
}

func (m *msgServer) CustodyBeneficiary(ctx context.Context, msg *types.MsgCustodyBeneficiary) (*types.MsgCustodyBeneficiaryResponse, error) {
	p, err := m.k.propose(ctx, msg.MemberAddress, msg.CustodyId, types.CustodyAction{Content: &types.CustodyAction_Beneficiary{
		Beneficiary: &types.CustodyBeneficiary{GrantId: msg.GrantId, Step: msg.Step, NewBeneficiaryAddress: msg.NewBeneficiaryAddress},
	}})
	if err != nil {
		return nil, err
	}
	return &types.MsgCustodyBeneficiaryResponse{ProposalId: p.Id, Status: p.Status}, nil
}

func (m *msgServer) CustodyBuilderPayee(ctx context.Context, msg *types.MsgCustodyBuilderPayee) (*types.MsgCustodyBuilderPayeeResponse, error) {
	p, err := m.k.propose(ctx, msg.MemberAddress, msg.CustodyId, types.CustodyAction{Content: &types.CustodyAction_BuilderPayee{
		BuilderPayee: &types.CustodyBuilderPayee{Category: msg.Category, Step: msg.Step, NewPayeeAddress: msg.NewPayeeAddress},
	}})
	if err != nil {
		return nil, err
	}
	return &types.MsgCustodyBuilderPayeeResponse{ProposalId: p.Id, Status: p.Status}, nil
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

// CustodyExpediteUpgrade is always refused: an emergency upgrade replaced it.
func (m *msgServer) CustodyExpediteUpgrade(ctx context.Context, msg *types.MsgCustodyExpediteUpgrade) (*types.MsgCustodyExpediteUpgradeResponse, error) {
	p, err := m.k.propose(ctx, msg.MemberAddress, msg.CustodyId, types.CustodyAction{Content: &types.CustodyAction_ExpediteUpgrade{
		ExpediteUpgrade: &types.CustodyExpediteUpgrade{OperationId: msg.OperationId, Reason: msg.Reason},
	}})
	if err != nil {
		return nil, err
	}
	return &types.MsgCustodyExpediteUpgradeResponse{ProposalId: p.Id, Status: p.Status}, nil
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

func (m *msgServer) CustodyReviewPenalties(ctx context.Context, msg *types.MsgCustodyReviewPenalties) (*types.MsgCustodyReviewPenaltiesResponse, error) {
	p, err := m.k.propose(ctx, msg.MemberAddress, msg.CustodyId, types.CustodyAction{Content: &types.CustodyAction_ReviewPenalties{
		ReviewPenalties: &types.CustodyReviewPenalties{PenaltyKind: msg.PenaltyKind, Decision: msg.Decision, PenaltyIds: msg.PenaltyIds, Reason: msg.Reason},
	}})
	if err != nil {
		return nil, err
	}
	return &types.MsgCustodyReviewPenaltiesResponse{ProposalId: p.Id, Status: p.Status}, nil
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
	if !m.k.Enabled(ctx) {
		return nil, types.ErrDisabled
	}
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
