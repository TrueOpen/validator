package keeper

import (
	"context"
	"errors"
	"fmt"

	"cosmossdk.io/collections"
	errorsmod "cosmossdk.io/errors"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"

	"github.com/TrueOpen/node/x/custody/types"
	emissiontypes "github.com/TrueOpen/node/x/emission/types"
	"github.com/TrueOpen/node/x/shared/modulekit"
	shared "github.com/TrueOpen/node/x/shared/types"
	stakebooktypes "github.com/TrueOpen/node/x/stakebook/types"
)

// Proposals settled per block; the rest wait for the next block.
const (
	maxExecutionsPerBlock = 50
	maxExpiriesPerBlock   = 200
)

// movement is what an action moved, for its event.
type movement struct {
	amount              uint64
	source, destination string
}

// execute applies an approved action. An action that is refused leaves nothing
// behind and closes the proposal as FAILED, so the error returned here is only
// ever one of the module's own store.
func (k Keeper) execute(ctx context.Context, custody types.Custody, p types.CustodyProposal) (types.CustodyProposal, error) {
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	cacheCtx, write := sdkCtx.CacheContext()
	moved, err := k.apply(cacheCtx, custody, p)
	if err != nil {
		sdkCtx.Logger().Info("custody action refused", "module", types.ModuleName, "proposal", p.Id, "err", err)
		p.Status = types.CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_FAILED
		return p, k.closeProposal(ctx, p, p.Status, failureReason(err))
	}
	write()
	p.Status = types.CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_EXECUTED
	if err := k.closeProposal(ctx, p, p.Status, ""); err != nil {
		return p, err
	}
	return p, sdkCtx.EventManager().EmitTypedEvent(&types.EventCustodyExecuted{
		CustodyId: p.CustodyId, ProposalId: p.Id, Kind: p.Kind,
		Amount: shared.NewAmount(moved.amount), SourceAddress: moved.source, DestinationAddress: moved.destination,
	})
}

func (k Keeper) apply(ctx context.Context, custody types.Custody, p types.CustodyProposal) (movement, error) {
	self := types.CustodyAddress(custody.Id)
	still := movement{source: custody.Address}
	if err := k.checkAction(ctx, custody, p.Action); err != nil {
		return still, err
	}
	switch p.Kind {
	case types.CustodyActionKind_CUSTODY_ACTION_KIND_TRANSFER:
		content := p.Action.GetTransfer()
		amount, err := shared.ParseAmount(content.Amount)
		if err != nil {
			return still, err
		}
		return movement{amount, custody.Address, content.RecipientAddress}, k.pay(ctx, custody.Id, content.RecipientAddress, amount, false)

	case types.CustodyActionKind_CUSTODY_ACTION_KIND_ALLOCATE_BOOTSTRAP:
		content := p.Action.GetAllocateBootstrap()
		holder, amount, err := holderAndAmount(content.Address, content.Amount)
		if err != nil {
			return still, err
		}
		if err := k.deps.Stakebook.AllocateBootstrapFor(ctx, self, holder, uint32(content.Role), amount, content.ExpiryDay, content.VerifiedCards); err != nil || amount == 0 {
			return still, err
		}
		return movement{amount, moduleAddress(stakebooktypes.BootstrapPoolModuleName), content.Address}, nil

	case types.CustodyActionKind_CUSTODY_ACTION_KIND_RECALL_BOOTSTRAP:
		content := p.Action.GetRecallBootstrap()
		holder, amount, err := holderAndAmount(content.Address, content.Amount)
		if err != nil {
			return still, err
		}
		returned, err := k.recall(ctx, self, holder, uint32(content.Role), amount)
		if err != nil || returned == 0 {
			return still, err
		}
		return movement{returned, content.Address, moduleAddress(stakebooktypes.BootstrapPoolModuleName)}, nil

	case types.CustodyActionKind_CUSTODY_ACTION_KIND_CLAIM_VESTED:
		amount, err := k.deps.Emission.ClaimVestedFor(ctx, self, p.Action.GetClaimVested().GrantId)
		if err != nil || amount == 0 {
			return still, err
		}
		return movement{amount, moduleAddress(emissiontypes.VestingModuleName), custody.Address}, nil

	case types.CustodyActionKind_CUSTODY_ACTION_KIND_BENEFICIARY:
		content := p.Action.GetBeneficiary()
		if content.Step == types.CustodyBeneficiaryStep_CUSTODY_BENEFICIARY_STEP_ACCEPT {
			return still, k.deps.Emission.AcceptBeneficiaryFor(ctx, self, content.GrantId)
		}
		next, err := types.ParseAddress("new_beneficiary_address", content.NewBeneficiaryAddress)
		if err != nil {
			return still, err
		}
		return still, k.deps.Emission.ProposeBeneficiaryFor(ctx, self, content.GrantId, next)

	case types.CustodyActionKind_CUSTODY_ACTION_KIND_BUILDER_PAYEE:
		content := p.Action.GetBuilderPayee()
		if content.Step == types.CustodyBeneficiaryStep_CUSTODY_BENEFICIARY_STEP_ACCEPT {
			return still, k.deps.BuilderPayee.AcceptBuilderPayeeFor(ctx, self, emissiontypes.BuilderCategory(content.Category))
		}
		next, err := types.ParseAddress("new_payee_address", content.NewPayeeAddress)
		if err != nil {
			return still, err
		}
		return still, k.deps.BuilderPayee.ProposeBuilderPayeeFor(ctx, self, emissiontypes.BuilderCategory(content.Category), next)

	case types.CustodyActionKind_CUSTODY_ACTION_KIND_CANCEL_TIMELOCKED:
		content := p.Action.GetCancelTimelocked()
		return still, k.deps.Timelock.CancelTimelockedFor(ctx, custody.Address, content.OperationId, content.Reason)

	case types.CustodyActionKind_CUSTODY_ACTION_KIND_ACCEPT_CANCELLER:
		return still, k.deps.Timelock.AcceptCancellerFor(ctx, custody.Address)

	case types.CustodyActionKind_CUSTODY_ACTION_KIND_PROPOSE_EMERGENCY:
		return still, k.deps.Timelock.ProposeEmergencyFor(ctx, custody.Address, p.Action.GetProposeEmergency().Upgrade())

	case types.CustodyActionKind_CUSTODY_ACTION_KIND_WITHDRAW_EMERGENCY:
		content := p.Action.GetWithdrawEmergency()
		return still, k.deps.Timelock.WithdrawEmergencyFor(ctx, custody.Address, content.EmergencyId, content.Reason)

	case types.CustodyActionKind_CUSTODY_ACTION_KIND_VETO_EMERGENCY:
		content := p.Action.GetVetoEmergency()
		return still, k.deps.Timelock.VetoEmergencyFor(ctx, custody.Address, content.EmergencyId, content.Reason)

	case types.CustodyActionKind_CUSTODY_ACTION_KIND_REVIEW_PENALTIES:
		return still, k.late.penalties.ReviewPenaltiesFor(ctx, custody.Address, *p.Action.GetReviewPenalties())

	case types.CustodyActionKind_CUSTODY_ACTION_KIND_SET_MEMBERS:
		content := p.Action.GetSetMembers()
		if err := k.openAccounts(ctx, content.MemberAddresses...); err != nil {
			return still, err
		}
		custody.MemberAddresses = content.MemberAddresses
		custody.Threshold = content.Threshold
		custody.MemberVersion++
		if err := k.Custodies.Set(ctx, custody.Id, custody); err != nil {
			return still, err
		}
		return still, k.voidOthers(ctx, custody.Id, p.Id)

	case types.CustodyActionKind_CUSTODY_ACTION_KIND_SET_LIMITS:
		next := *p.Action.GetSetLimits()
		if err := k.openAccounts(ctx, next.HotOperatorAddress); err != nil {
			return still, err
		}
		tightens, err := custody.Limits.Tightens(next)
		if err != nil {
			return still, err
		}
		custody.Limits = next
		if err := k.Custodies.Set(ctx, custody.Id, custody); err != nil || !tightens {
			return still, err
		}
		// A proposal replaces all limits, so one written before this change would
		// bring back what the members just turned off.
		floor, err := k.NextProposalID.Get(ctx)
		if err != nil {
			return still, err
		}
		return still, k.LimitsFloor.Set(ctx, custody.Id, floor)

	default:
		return still, types.ErrInvalidAction.Wrap(p.Kind.String())
	}
}

// recall returns what came back at once. The rest of amount returns when the
// holder's open work is done, and x/stakebook reports it then.
func (k Keeper) recall(ctx context.Context, self, holder sdk.AccAddress, role uint32, amount uint64) (uint64, error) {
	slots, ok := k.deps.Stakebook.(types.BootstrapReader)
	if !ok {
		return 0, types.ErrNotImplemented.Wrap("bootstrap slots")
	}
	before, err := slots.BootstrapOf(ctx, holder, role)
	if err != nil {
		return 0, err
	}
	if err := k.deps.Stakebook.RecallBootstrapFor(ctx, self, holder, role, amount); err != nil {
		return 0, err
	}
	after, err := slots.BootstrapOf(ctx, holder, role)
	if err != nil || after >= before {
		return 0, err
	}
	return before - after, nil
}

// voidOthers closes the other open proposals of an account whose members changed.
// Their number is bounded by MaxMembers and MaxOpenProposalsPerMember, plus one
// refusal per member and emergency upgrade, of which there are few. It runs at the end
// of a block, because a change of members always waits.
func (k Keeper) voidOthers(ctx context.Context, custodyID, except uint64) error {
	var ids []uint64
	if err := k.ActiveProposals.Walk(ctx, collections.NewPrefixedTripleRange[uint64, string, uint64](custodyID),
		func(key activeKey) (bool, error) {
			if key.K3() != except {
				ids = append(ids, key.K3())
			}
			return false, nil
		}); err != nil {
		return err
	}
	for _, id := range ids {
		p, err := k.proposal(ctx, id)
		if err != nil {
			return err
		}
		if !p.Active() {
			err = k.closeSuperseded(ctx, p)
		} else {
			err = k.closeProposal(ctx, p, types.CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_VOIDED, "the members changed")
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// EndBlocker executes the proposals whose delay is over and closes the expired
// ones. No failure in it stops the chain.
func (k Keeper) EndBlocker(ctx context.Context) error {
	if !k.Enabled(ctx) {
		return nil
	}
	modulekit.RunSteps(ctx, []modulekit.Step{
		{Name: "execute due proposals", Run: func(ctx context.Context) error {
			return k.settleQueue(ctx, k.ExecutionQueue, maxExecutionsPerBlock)
		}},
		{Name: "close expired proposals", Run: func(ctx context.Context) error {
			return k.settleQueue(ctx, k.ExpiryQueue, maxExpiriesPerBlock)
		}},
	}, logStepFailure)
	return nil
}

func logStepFailure(ctx context.Context, step string, err error) {
	sdk.UnwrapSDKContext(ctx).Logger().Error("block step failed", "module", types.ModuleName, "step", step, "err", err)
}

// settleQueue settles the oldest rows that are due. Each has its own cache, and
// each leaves the queue whatever happens, so one broken proposal cannot hold up
// the rest.
func (k Keeper) settleQueue(ctx context.Context, queue collections.KeySet[queueKey], limit int) error {
	now, err := unixTime(ctx)
	if err != nil {
		return err
	}
	var due []queueKey
	if err := queue.Walk(ctx, nil, func(key queueKey) (bool, error) {
		if key.K1() > now {
			return true, nil
		}
		due = append(due, key)
		return len(due) >= limit, nil
	}); err != nil {
		return err
	}
	for _, key := range due {
		id := key.K2()
		attempts := []modulekit.Step{
			{Name: fmt.Sprintf("settle proposal %d", id), Run: func(ctx context.Context) error { return k.settle(ctx, id, now) }},
			{Name: fmt.Sprintf("fail proposal %d", id), Run: func(ctx context.Context) error {
				p, err := k.proposal(ctx, id)
				if err != nil {
					return err
				}
				return k.closeProposal(ctx, p, types.CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_FAILED, "internal failure")
			}},
		}
		for _, attempt := range attempts {
			failed := false
			modulekit.RunSteps(ctx, []modulekit.Step{attempt}, func(ctx context.Context, step string, err error) {
				failed = true
				logStepFailure(ctx, step, err)
			})
			if !failed {
				break
			}
		}
		if err := queue.Remove(ctx, key); err != nil {
			return err
		}
	}
	return nil
}

// settle executes a proposal whose delay is over, or closes one past its time.
func (k Keeper) settle(ctx context.Context, id, now uint64) error {
	p, err := k.proposal(ctx, id)
	if err != nil {
		return err
	}
	if !p.Active() {
		if p.FinishedHeight == 0 {
			return k.closeSuperseded(ctx, p)
		}
		return nil // closed by a proposal settled before it in this block
	}
	if now >= p.ExpiresTime {
		return k.closeProposal(ctx, p, types.CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_EXPIRED, "not executed in time")
	}
	custody, err := k.custody(ctx, p.CustodyId)
	if err != nil {
		return err
	}
	if p.Status != types.CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_WAITING || p.ExecutableTime > now || p.MemberVersion != custody.MemberVersion {
		return types.ErrInvalidAction.Wrap("the proposal is not executable")
	}
	_, err = k.execute(ctx, custody, p)
	return err
}

// failureReason goes into the state, so it holds the registered error and not
// the wrapped text, which no module promises to keep identical between nodes.
func failureReason(err error) string {
	var registered *errorsmod.Error
	if !errors.As(err, &registered) {
		return "internal error"
	}
	return fmt.Sprintf("%s/%d: %s", registered.Codespace(), registered.ABCICode(), registered.Error())
}

func holderAndAmount(address string, amount shared.Amount) (sdk.AccAddress, uint64, error) {
	holder, err := types.ParseAddress("address", address)
	if err != nil {
		return nil, 0, err
	}
	value, err := shared.ParseAmount(amount)
	return holder, value, err
}

func moduleAddress(name string) string { return authtypes.NewModuleAddress(name).String() }
