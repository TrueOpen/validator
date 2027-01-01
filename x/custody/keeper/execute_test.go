package keeper

import (
	"fmt"
	"strings"
	"testing"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/TrueOpen/node/x/custody/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// actionCase is an action and the call it makes on another module.
type actionCase struct {
	content types.CustodyAction
	call    string
}

var emergencyContent = types.CustodyProposeEmergency{
	Name: "fix", Binaries: []string{"linux/amd64:" + strings.Repeat("ab", 32)}, Reference: "TO-1",
	ReplacesName: "next", ReplacesHeight: 500, ReplacesInfo: "notes",
}

func actionCases(f *fixture) map[string]actionCase {
	settle := types.CustodyResolveSettlementReview{CaseId: 3, Decision: types.CustodySettlementDecision_CUSTODY_SETTLEMENT_DECISION_FORFEIT,
		TaskIds: []string{strings.Repeat("1", 64), strings.Repeat("2", 64)}, Reason: "no output"}
	convict := types.CustodyResolveConvictionReview{CaseId: 4, Decision: types.CustodyConvictionDecision_CUSTODY_CONVICTION_DECISION_CONVICT, Reason: "six probes"}
	dismiss := types.CustodyDismissFreezeCause{WorkerAddress: f.host.reviewed, FreezeId: 6, Cause: types.CustodyFreezeCause_CUSTODY_FREEZE_CAUSE_MATERIAL,
		TaskId: strings.Repeat("1", 64), Reason: "outage"}
	return map[string]actionCase{
		"settlement review": {types.CustodyAction{Content: &types.CustodyAction_ResolveSettlementReview{ResolveSettlementReview: &settle}}, fmt.Sprintf("settle %s %v", f.self, settle)},
		"conviction review": {types.CustodyAction{Content: &types.CustodyAction_ResolveConvictionReview{ResolveConvictionReview: &convict}}, fmt.Sprintf("convict %s %v", f.self, convict)},
		"dismiss cause":     {types.CustodyAction{Content: &types.CustodyAction_DismissFreezeCause{DismissFreezeCause: &dismiss}}, fmt.Sprintf("dismiss %s %v", f.self, dismiss)},
		"cancel timelocked": {types.CustodyAction{Content: &types.CustodyAction_CancelTimelocked{CancelTimelocked: &types.CustodyCancelTimelocked{
			OperationId: 7, Reason: "wrong"}}}, fmt.Sprintf("cancel %s 7 wrong", f.self)},
		"propose emergency": {types.CustodyAction{Content: &types.CustodyAction_ProposeEmergency{ProposeEmergency: &emergencyContent}},
			fmt.Sprintf("propose emergency %s %v", f.self, emergencyContent.Upgrade())},
		"withdraw emergency": {types.CustodyAction{Content: &types.CustodyAction_WithdrawEmergency{WithdrawEmergency: &types.CustodyWithdrawEmergency{
			EmergencyId: 7, Reason: "wrong digest"}}}, fmt.Sprintf("withdraw emergency %s 7 wrong digest", f.self)},
		"veto emergency": {types.CustodyAction{Content: &types.CustodyAction_VetoEmergency{VetoEmergency: &types.CustodyVetoEmergency{
			EmergencyId: 7, Reason: "not this"}}}, fmt.Sprintf("veto emergency %s 7 not this", f.self)},
		"accept canceller": {types.CustodyAction{Content: &types.CustodyAction_AcceptCanceller{AcceptCanceller: &types.CustodyAcceptCanceller{
			Reason: "takes over"}}}, fmt.Sprintf("accept canceller %s", f.self)},
		"review penalties": {types.CustodyAction{Content: &types.CustodyAction_ReviewPenalties{ReviewPenalties: &types.CustodyReviewPenalties{
			PenaltyKind: types.CustodyPenaltyKind_CUSTODY_PENALTY_KIND_VERIFIER, Decision: types.CustodyPenaltyDecision_CUSTODY_PENALTY_DECISION_CANCEL,
			PenaltyIds: []uint64{5, 8}, Reason: "faulty"}}}, fmt.Sprintf("review %s 2 1 [5 8] faulty", f.self)},
	}
}

// send submits the message of the action, not the action itself.
func (f *fixture) send(action types.CustodyAction) (types.CustodyProposal, error) {
	return f.sendAs(f.members[0], action)
}

func (f *fixture) sendAs(member string, action types.CustodyAction) (types.CustodyProposal, error) {
	before := uint64(0)
	if next, err := f.k.NextProposalID.Get(f.ctx); err == nil {
		before = next
	}
	var err error
	switch content := action.Content.(type) {
	case *types.CustodyAction_CancelTimelocked:
		c := content.CancelTimelocked
		_, err = f.msg.CustodyCancelTimelocked(f.ctx, &types.MsgCustodyCancelTimelocked{MemberAddress: member, CustodyId: 1, OperationId: c.OperationId, Reason: c.Reason})
	case *types.CustodyAction_ProposeEmergency:
		c := content.ProposeEmergency
		_, err = f.msg.CustodyProposeEmergency(f.ctx, &types.MsgCustodyProposeEmergency{
			MemberAddress: member, CustodyId: 1, Name: c.Name, Binaries: c.Binaries, Reference: c.Reference,
			ReplacesName: c.ReplacesName, ReplacesHeight: c.ReplacesHeight, ReplacesInfo: c.ReplacesInfo,
		})
	case *types.CustodyAction_WithdrawEmergency:
		c := content.WithdrawEmergency
		_, err = f.msg.CustodyWithdrawEmergency(f.ctx, &types.MsgCustodyWithdrawEmergency{MemberAddress: member, CustodyId: 1, EmergencyId: c.EmergencyId, Reason: c.Reason})
	case *types.CustodyAction_VetoEmergency:
		c := content.VetoEmergency
		_, err = f.msg.CustodyVetoEmergency(f.ctx, &types.MsgCustodyVetoEmergency{MemberAddress: member, CustodyId: 1, EmergencyId: c.EmergencyId, Reason: c.Reason})
	case *types.CustodyAction_AcceptCanceller:
		_, err = f.msg.CustodyAcceptCanceller(f.ctx, &types.MsgCustodyAcceptCanceller{MemberAddress: member, CustodyId: 1, Reason: content.AcceptCanceller.Reason})
	case *types.CustodyAction_ReviewPenalties:
		c := content.ReviewPenalties
		_, err = f.msg.CustodyReviewPenalties(f.ctx, &types.MsgCustodyReviewPenalties{MemberAddress: member, CustodyId: 1, PenaltyKind: c.PenaltyKind, Decision: c.Decision, PenaltyIds: c.PenaltyIds, Reason: c.Reason})
	case *types.CustodyAction_ResolveSettlementReview:
		c := content.ResolveSettlementReview
		_, err = f.msg.CustodyResolveSettlementReview(f.ctx, &types.MsgCustodyResolveSettlementReview{MemberAddress: member, CustodyId: 1, CaseId: c.CaseId, Decision: c.Decision, TaskIds: c.TaskIds, Reason: c.Reason})
	case *types.CustodyAction_ResolveConvictionReview:
		c := content.ResolveConvictionReview
		_, err = f.msg.CustodyResolveConvictionReview(f.ctx, &types.MsgCustodyResolveConvictionReview{MemberAddress: member, CustodyId: 1, CaseId: c.CaseId, Decision: c.Decision, Reason: c.Reason})
	case *types.CustodyAction_DismissFreezeCause:
		c := content.DismissFreezeCause
		_, err = f.msg.CustodyDismissFreezeCause(f.ctx, &types.MsgCustodyDismissFreezeCause{
			MemberAddress: member, CustodyId: 1, WorkerAddress: c.WorkerAddress, FreezeId: c.FreezeId, Cause: c.Cause, TaskId: c.TaskId, Reason: c.Reason,
		})
	default:
		f.t.Fatalf("no message for %T", content)
	}
	if err != nil {
		return types.CustodyProposal{}, err
	}
	return f.get(before), nil
}

func TestEveryActionReachesItsModule(t *testing.T) {
	for name := range actionCases(newFixture(t)) {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			tc := actionCases(f)[name]
			p, err := f.send(tc.content)
			require.NoError(t, err)
			require.Equal(t, tc.content, p.Action)
			require.Empty(t, f.host.calls)
			f.ctx = f.ctx.WithEventManager(sdk.NewEventManager())
			p = f.pass(p)
			require.Equal(t, executed, p.Status)
			require.Equal(t, []string{tc.call}, f.host.calls)
			require.Empty(t, f.executedEvent().DestinationAddress)
		})
	}
}

// executedEvent is the last EventCustodyExecuted.
func (f *fixture) executedEvent() (event *types.EventCustodyExecuted) {
	f.t.Helper()
	for _, raw := range f.ctx.EventManager().ABCIEvents() {
		if message, err := sdk.ParseTypedEvent(raw); err == nil {
			if found, ok := message.(*types.EventCustodyExecuted); ok {
				event = found
			}
		}
	}
	require.NotNil(f.t, event)
	return event
}

func TestActionsNeedToBeAllowedAndWired(t *testing.T) {
	bare := newFixture(t, func(c *types.Custody) {
		c.AllowedActions = nil
		c.Limits.HotOperatorAddress = ""
	})
	for name, tc := range actionCases(bare) {
		_, err := bare.send(tc.content)
		require.ErrorIs(t, err, types.ErrActionNotAllowed, name)
	}
	require.Equal(t, waiting, bare.pass(bare.setMembers(0, 1, bare.members...)).Status, "always allowed")

	f := newFixture(t)
	f.k.deps.Timelock = nil
	require.NoError(t, f.k.CheckReviewWiring())
	f.k.SetPenaltyReviewer(nil)
	require.ErrorContains(t, f.k.CheckReviewWiring(), "SetPenaltyReviewer")
	f.k.SetPenaltyReviewer(f.host)
	f.k.SetWorkerReviewer(nil)
	require.ErrorContains(t, f.k.CheckReviewWiring(), "SetWorkerReviewer")
	f.k.SetPenaltyReviewer(nil)
	f.msg = NewMsgServerImpl(f.k)
	before := dump(f.ctx, f.key)
	for _, name := range []string{"cancel timelocked", "accept canceller", "propose emergency", "withdraw emergency", "veto emergency", "review penalties", "settlement review", "conviction review", "dismiss cause"} {
		_, err := f.send(actionCases(f)[name].content)
		require.ErrorIs(t, err, types.ErrNotImplemented, name)
	}
	require.Equal(t, before, dump(f.ctx, f.key))
}

func TestARefusedActionFailsAlone(t *testing.T) {
	f := newFixture(t)
	p := f.transfer(0, 1)
	f.host.set(f.ctx, f.self, 0)
	p = f.pass(p)
	require.Equal(t, failed, p.Status)
	require.Equal(t, "sdk/5: insufficient funds", p.FailureReason)
	f.host.set(f.ctx, f.self, startBalance)
	require.NoError(t, f.k.CheckTotals(f.ctx), "the booking of a failed transfer is dropped")
	usage, err := f.k.today(f.ctx, 1)
	require.NoError(t, err)
	require.Equal(t, shared.NewAmount(0), usage.NormalUsed)

	tooMuch := f.pass(f.transfer(0, startBalance+1))
	good := f.pass(f.transfer(0, dailyLimit+1))
	f.at(delaySeconds)
	f.endBlock()
	require.Equal(t, failed, f.get(tooMuch.Id).Status)
	require.Equal(t, executed, f.get(good.Id).Status)
	require.Equal(t, dailyLimit+1, f.balance(f.to))
	require.NoError(t, f.k.CheckTotals(f.ctx))

	f.host.refuse = errRefused
	p, err = f.send(actionCases(f)["cancel timelocked"].content)
	require.NoError(t, err)
	p = f.pass(p)
	require.Equal(t, failed, p.Status)
	require.Equal(t, "internal error", p.FailureReason, "an unregistered text does not reach the state")
	f.host.refuse = status.Error(codes.PermissionDenied, "not the authority")
	p, err = f.send(actionCases(f)["settlement review"].content)
	require.NoError(t, err)
	require.Equal(t, "refused: PermissionDenied", f.pass(p).FailureReason)
}

func TestAPanicInABlockFailsOnlyItsProposal(t *testing.T) {
	f := newFixture(t)
	recipient := addressOf(0x73)
	response, err := f.msg.CustodyTransfer(f.ctx, &types.MsgCustodyTransfer{MemberAddress: f.members[0], CustodyId: 1, RecipientAddress: recipient, Amount: shared.NewAmount(dailyLimit + 1)})
	require.NoError(t, err)
	p := f.pass(f.get(response.ProposalId))
	good := f.pass(f.transfer(0, dailyLimit+1))
	f.host.panicking, f.host.panicsFor = true, recipient
	f.at(delaySeconds)
	f.endBlock()
	require.Equal(t, failed, f.get(p.Id).Status)
	require.Equal(t, "internal failure", f.get(p.Id).FailureReason)
	require.Equal(t, executed, f.get(good.Id).Status)

	// In a transaction the panic belongs to the transaction, out of gas included.
	p, err = f.send(actionCases(f)["cancel timelocked"].content)
	require.NoError(t, err)
	require.Panics(t, func() { f.pass(p) })
}

func TestABrokenRowLeavesTheQueue(t *testing.T) {
	f := newFixture(t)
	now := uint64(startTime.Unix())
	require.NoError(t, f.k.ExecutionQueue.Set(f.ctx, collections.Join(now, uint64(999))))
	good := f.pass(f.transfer(0, dailyLimit+1))
	f.at(delaySeconds)
	f.endBlock()
	require.Equal(t, executed, f.get(good.Id).Status)
	has, err := f.k.ExecutionQueue.Has(f.ctx, collections.Join(now, uint64(999)))
	require.NoError(t, err)
	require.False(t, has)
}

func TestBlockWorkIsBounded(t *testing.T) {
	f := newFixture(t, func(c *types.Custody) {
		c.Threshold = 1
		members := make([]string, types.MaxMembers)
		for i := range members {
			members[i] = addressOf(byte(i + 1))
		}
		c.MemberAddresses = sorted(members...)
	})
	f.members = f.custody().MemberAddresses
	count := maxExecutionsPerBlock + 5
	for i := range count {
		require.Equal(t, waiting, f.transfer(i%types.MaxMembers, dailyLimit+1).Status)
	}
	f.at(delaySeconds)
	f.endBlock()
	require.Equal(t, uint64(maxExecutionsPerBlock)*(dailyLimit+1), f.balance(f.to))
	f.endBlock()
	require.Equal(t, uint64(count)*(dailyLimit+1), f.balance(f.to))

	// Approved ones wait in both queues, so a block closes both bounds' worth.
	expiring := maxExecutionsPerBlock + maxExpiriesPerBlock + 5
	first := uint64(count + 1)
	for i := range expiring {
		f.transfer(i%types.MaxMembers, dailyLimit+1)
	}
	f.at(delaySeconds + lifetimeSeconds)
	statuses := func() (done int) {
		for id := first; id < first+uint64(expiring); id++ {
			if f.get(id).Status == expired {
				done++
			}
		}
		return done
	}
	f.endBlock()
	require.Equal(t, expiring-5, statuses())
	f.endBlock()
	require.Equal(t, expiring, statuses())
	require.Equal(t, uint64(count)*(dailyLimit+1), f.balance(f.to))
}

// A new member or hot operator gets an account when it becomes one, and counts as a
// signer from then on. The one it replaces no longer does.
func TestNewSignersGetAnAccount(t *testing.T) {
	f := newFixture(t)
	signs := func(address string) bool {
		found, err := f.k.IsCustodySigner(f.ctx, address)
		require.NoError(t, err)
		return found
	}
	member, operator := addressOf(6), addressOf(0x72)
	require.True(t, signs(f.members[4]))
	require.True(t, signs(f.hot))
	for _, address := range []string{member, operator, ""} {
		require.False(t, signs(address))
	}
	change := f.setMembers(0, 3, sorted(append([]string{member}, f.members[:4]...)...)...)
	limits, err := f.msg.CustodySetLimits(f.ctx, &types.MsgCustodySetLimits{
		MemberAddress: f.members[0], CustodyId: 1, DailyLimit: shared.NewAmount(dailyLimit), DelaySeconds: delaySeconds, ProposalLifetimeSeconds: lifetimeSeconds,
		HotOperatorAddress: operator, HotDailyLimit: shared.NewAmount(hotLimit), HotDestinationAddresses: []string{f.to},
	})
	require.NoError(t, err)
	require.Equal(t, waiting, f.pass(f.get(limits.ProposalId)).Status)
	f.at(1)
	require.Equal(t, waiting, f.pass(change).Status)
	require.Empty(t, f.host.accounts)
	f.at(delaySeconds)
	f.endBlock()
	require.Equal(t, map[string]bool{operator: true}, f.host.accounts)
	f.at(delaySeconds + 1)
	f.endBlock()
	for _, address := range append([]string{member}, f.members[:4]...) {
		require.True(t, f.host.accounts[address])
	}
	require.True(t, signs(member))
	require.True(t, signs(operator))
	require.False(t, signs(f.members[4]))
	require.False(t, signs(f.hot))
}

// custody.v1 also has messages for modules this chain does not have. None opens a
// proposal, and one that is open from elsewhere has no effect.
func TestOtherActionsAreRefused(t *testing.T) {
	f := newFixture(t)
	before := dump(f.ctx, f.key)
	member := f.members[0]
	for name, call := range map[string]func() error{
		"allocate": func() error {
			_, err := f.msg.CustodyAllocateBootstrap(f.ctx, &types.MsgCustodyAllocateBootstrap{MemberAddress: member, CustodyId: 1})
			return err
		},
		"recall": func() error {
			_, err := f.msg.CustodyRecallBootstrap(f.ctx, &types.MsgCustodyRecallBootstrap{MemberAddress: member, CustodyId: 1})
			return err
		},
		"claim": func() error {
			_, err := f.msg.CustodyClaimVested(f.ctx, &types.MsgCustodyClaimVested{MemberAddress: member, CustodyId: 1})
			return err
		},
		"beneficiary": func() error {
			_, err := f.msg.CustodyBeneficiary(f.ctx, &types.MsgCustodyBeneficiary{MemberAddress: member, CustodyId: 1})
			return err
		},
		"payee": func() error {
			_, err := f.msg.CustodyBuilderPayee(f.ctx, &types.MsgCustodyBuilderPayee{MemberAddress: member, CustodyId: 1})
			return err
		},
		"expedite": func() error {
			_, err := f.msg.CustodyExpediteUpgrade(f.ctx, &types.MsgCustodyExpediteUpgrade{MemberAddress: member, CustodyId: 1})
			return err
		},
	} {
		require.Equal(t, codes.Unimplemented, status.Code(call()), name)
	}
	require.Equal(t, before, dump(f.ctx, f.key))

	p := f.transfer(0, 1)
	p.Kind = types.CustodyActionKind_CUSTODY_ACTION_KIND_EXPEDITE_UPGRADE
	p.Action = types.CustodyAction{Content: &types.CustodyAction_ExpediteUpgrade{ExpediteUpgrade: &types.CustodyExpediteUpgrade{OperationId: 7, Reason: "fault"}}}
	var err error
	p.ActionHash, err = types.ActionHash(f.ctx.ChainID(), 1, p.Id, p.MemberVersion, p.Action)
	require.NoError(t, err)
	require.NoError(t, f.k.Proposals.Set(f.ctx, p.Id, p))
	for _, member := range f.members[1:3] {
		_, _ = f.approve(member, p)
	}
	require.NotEqual(t, executed, f.get(p.Id).Status)
	require.Empty(t, f.host.calls)
}

// x/task sees only the account, so x/custody keeps a member out of the decisions about
// the Worker it runs, under its operator or its service address.
func TestAMemberTakesNoPartInADecisionAboutItsOwnWorker(t *testing.T) {
	reviews := []string{"settlement review", "conviction review", "dismiss cause"}
	for name, own := range map[string]func(*fixture, string){
		"operator":        func(f *fixture, member string) { f.host.reviewed = member },
		"service address": func(f *fixture, member string) { f.host.service = member },
	} {
		for _, review := range reviews {
			t.Run(name+" "+review, func(t *testing.T) {
				f := newFixture(t)
				own(f, f.members[1])
				before := dump(f.ctx, f.key)
				_, err := f.sendAs(f.members[1], actionCases(f)[review].content)
				require.ErrorIs(t, err, types.ErrOwnWorker)
				require.Equal(t, before, dump(f.ctx, f.key))

				p, err := f.send(actionCases(f)[review].content)
				require.NoError(t, err)
				_, err = f.approve(f.members[1], p)
				require.ErrorIs(t, err, types.ErrOwnWorker)
				_, err = f.cancel(f.members[1], p.Id)
				require.ErrorIs(t, err, types.ErrOwnWorker)
				require.Equal(t, p, f.get(p.Id))
				for _, member := range f.members[2:4] {
					_, err = f.approve(member, p)
					require.NoError(t, err)
				}
				require.Equal(t, executed, f.get(p.Id).Status, "the others are enough")
			})
		}
	}
	f := newFixture(t)
	f.host.reviewed = f.members[1]
	require.Equal(t, executed, f.pass(f.transfer(1, 1)).Status, "other actions of the member")
}

func TestReviewsNeedACase(t *testing.T) {
	f := newFixture(t)
	settle, convict := actionCases(f)["settlement review"].content, actionCases(f)["conviction review"].content
	settle.GetResolveSettlementReview().CaseId = 4
	convict.GetResolveConvictionReview().CaseId = 3
	for _, action := range []types.CustodyAction{settle, convict} {
		_, err := f.send(action)
		require.ErrorIs(t, err, types.ErrNotFound)
	}
}

// One member never stops a decision about a Worker.
func TestADecisionAboutAWorkerIsCancelledByTheThreshold(t *testing.T) {
	f := newFixture(t)
	for _, name := range []string{"settlement review", "conviction review", "dismiss cause"} {
		p, err := f.send(actionCases(f)[name].content)
		require.NoError(t, err)
		for i, member := range f.members[:3] {
			got, err := f.cancel(member, p.Id)
			require.NoError(t, err)
			require.Equal(t, i == 2, got == cancelled, name)
		}
	}
	require.Empty(t, f.host.calls)
}

// A case can be closed and pruned while a proposal about it is open. The members can
// still cancel the proposal, and nobody can make a new one.
func TestAProposalAboutAPrunedCaseCanBeCancelled(t *testing.T) {
	for _, review := range []string{"settlement review", "conviction review"} {
		t.Run(review, func(t *testing.T) {
			f := newFixture(t)
			p, err := f.send(actionCases(f)[review].content)
			require.NoError(t, err)
			f.host.pruned = true
			for _, member := range f.members[1:4] {
				_, err = f.cancel(member, p.Id)
				require.NoError(t, err)
			}
			require.Equal(t, types.CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_CANCELLED, f.get(p.Id).Status)
			_, err = f.send(actionCases(f)[review].content)
			require.ErrorIs(t, err, types.ErrNotFound)
		})
	}
}
