package keeper

import (
	"fmt"
	"strings"
	"testing"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/custody/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// actionCase is an action, the call it makes on another module and whether it
// waits.
type actionCase struct {
	content types.CustodyAction
	call    string
	waits   bool
	amount  uint64
}

var emergencyContent = types.CustodyProposeEmergency{
	Name: "fix", Binaries: []string{"linux/amd64:" + strings.Repeat("ab", 32)}, Reference: "TO-1",
	ReplacesName: "next", ReplacesHeight: 500, ReplacesInfo: "notes",
}

func actionCases(f *fixture) map[string]actionCase {
	const (
		gpu     = types.CustodyStakeRole_CUSTODY_STAKE_ROLE_GPU
		propose = types.CustodyBeneficiaryStep_CUSTODY_BENEFICIARY_STEP_PROPOSE
		accept  = types.CustodyBeneficiaryStep_CUSTODY_BENEFICIARY_STEP_ACCEPT
		invest  = types.CustodyBuilderCategory_CUSTODY_BUILDER_CATEGORY_INVESTOR
	)
	return map[string]actionCase{
		"allocate": {types.CustodyAction{Content: &types.CustodyAction_AllocateBootstrap{AllocateBootstrap: &types.CustodyAllocateBootstrap{
			Address: f.to, Role: gpu, Amount: shared.NewAmount(30), ExpiryDay: 21_000, VerifiedCards: 4}}}, fmt.Sprintf("allocate %s %s 1 30 21000 4", f.self, f.to), false, 30},
		"recall": {types.CustodyAction{Content: &types.CustodyAction_RecallBootstrap{RecallBootstrap: &types.CustodyRecallBootstrap{
			Address: f.to, Role: gpu, Amount: shared.NewAmount(30)}}}, fmt.Sprintf("recall %s %s 1 30", f.self, f.to), false, 30},
		"claim": {types.CustodyAction{Content: &types.CustodyAction_ClaimVested{ClaimVested: &types.CustodyClaimVested{GrantId: 4}}},
			fmt.Sprintf("claim %s 4", f.self), false, 77},
		"propose beneficiary": {types.CustodyAction{Content: &types.CustodyAction_Beneficiary{Beneficiary: &types.CustodyBeneficiary{
			GrantId: 4, Step: propose, NewBeneficiaryAddress: f.to}}}, fmt.Sprintf("propose beneficiary %s 4 %s", f.self, f.to), true, 0},
		"accept beneficiary": {types.CustodyAction{Content: &types.CustodyAction_Beneficiary{Beneficiary: &types.CustodyBeneficiary{
			GrantId: 4, Step: accept}}}, fmt.Sprintf("accept beneficiary %s 4", f.self), false, 0},
		"propose payee": {types.CustodyAction{Content: &types.CustodyAction_BuilderPayee{BuilderPayee: &types.CustodyBuilderPayee{
			Category: invest, Step: propose, NewPayeeAddress: f.to}}}, fmt.Sprintf("propose payee %s 2 %s", f.self, f.to), true, 0},
		"accept payee": {types.CustodyAction{Content: &types.CustodyAction_BuilderPayee{BuilderPayee: &types.CustodyBuilderPayee{
			Category: invest, Step: accept}}}, fmt.Sprintf("accept payee %s 2", f.self), false, 0},
		"cancel timelocked": {types.CustodyAction{Content: &types.CustodyAction_CancelTimelocked{CancelTimelocked: &types.CustodyCancelTimelocked{
			OperationId: 7, Reason: "wrong"}}}, fmt.Sprintf("cancel %s 7 wrong", f.self), false, 0},
		"propose emergency": {types.CustodyAction{Content: &types.CustodyAction_ProposeEmergency{ProposeEmergency: &emergencyContent}},
			fmt.Sprintf("propose emergency %s %v", f.self, emergencyContent.Upgrade()), false, 0},
		"withdraw emergency": {types.CustodyAction{Content: &types.CustodyAction_WithdrawEmergency{WithdrawEmergency: &types.CustodyWithdrawEmergency{
			EmergencyId: 7, Reason: "wrong digest"}}}, fmt.Sprintf("withdraw emergency %s 7 wrong digest", f.self), false, 0},
		"veto emergency": {types.CustodyAction{Content: &types.CustodyAction_VetoEmergency{VetoEmergency: &types.CustodyVetoEmergency{
			EmergencyId: 7, Reason: "not this"}}}, fmt.Sprintf("veto emergency %s 7 not this", f.self), false, 0},
		"accept canceller": {types.CustodyAction{Content: &types.CustodyAction_AcceptCanceller{AcceptCanceller: &types.CustodyAcceptCanceller{
			Reason: "takes over"}}}, fmt.Sprintf("accept canceller %s", f.self), false, 0},
		"review penalties": {types.CustodyAction{Content: &types.CustodyAction_ReviewPenalties{ReviewPenalties: &types.CustodyReviewPenalties{
			PenaltyKind: types.CustodyPenaltyKind_CUSTODY_PENALTY_KIND_VERIFIER, Decision: types.CustodyPenaltyDecision_CUSTODY_PENALTY_DECISION_CANCEL,
			PenaltyIds: []uint64{5, 8}, Reason: "faulty"}}}, fmt.Sprintf("review %s 2 1 [5 8] faulty", f.self), false, 0},
	}
}

// send submits the message of the action, not the action itself.
func (f *fixture) send(action types.CustodyAction) (types.CustodyProposal, error) {
	member, before := f.members[0], uint64(0)
	if next, err := f.k.NextProposalID.Get(f.ctx); err == nil {
		before = next
	}
	var err error
	switch content := action.Content.(type) {
	case *types.CustodyAction_AllocateBootstrap:
		c := content.AllocateBootstrap
		_, err = f.msg.CustodyAllocateBootstrap(f.ctx, &types.MsgCustodyAllocateBootstrap{MemberAddress: member, CustodyId: 1, Address: c.Address, Role: c.Role, Amount: c.Amount, ExpiryDay: c.ExpiryDay, VerifiedCards: c.VerifiedCards})
	case *types.CustodyAction_RecallBootstrap:
		c := content.RecallBootstrap
		_, err = f.msg.CustodyRecallBootstrap(f.ctx, &types.MsgCustodyRecallBootstrap{MemberAddress: member, CustodyId: 1, Address: c.Address, Role: c.Role, Amount: c.Amount})
	case *types.CustodyAction_ClaimVested:
		_, err = f.msg.CustodyClaimVested(f.ctx, &types.MsgCustodyClaimVested{MemberAddress: member, CustodyId: 1, GrantId: content.ClaimVested.GrantId})
	case *types.CustodyAction_Beneficiary:
		c := content.Beneficiary
		_, err = f.msg.CustodyBeneficiary(f.ctx, &types.MsgCustodyBeneficiary{MemberAddress: member, CustodyId: 1, GrantId: c.GrantId, Step: c.Step, NewBeneficiaryAddress: c.NewBeneficiaryAddress})
	case *types.CustodyAction_BuilderPayee:
		c := content.BuilderPayee
		_, err = f.msg.CustodyBuilderPayee(f.ctx, &types.MsgCustodyBuilderPayee{MemberAddress: member, CustodyId: 1, Category: c.Category, Step: c.Step, NewPayeeAddress: c.NewPayeeAddress})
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
			// Even an account without a transfer limit waits before giving a stream away.
			f := newFixture(t, func(c *types.Custody) {
				c.Limits.DailyLimit, c.Limits.UnlimitedDaily = shared.NewAmount(0), true
			})
			f.host.vested = 77
			tc := actionCases(f)[name]
			p, err := f.send(tc.content)
			require.NoError(t, err)
			require.Equal(t, tc.content, p.Action)
			require.Empty(t, f.host.calls)
			f.ctx = f.ctx.WithEventManager(sdk.NewEventManager())
			p = f.pass(p)
			if tc.waits {
				require.Equal(t, waiting, p.Status)
				require.Empty(t, f.host.calls)
				f.at(delaySeconds)
				f.endBlock()
				p = f.get(p.Id)
			}
			require.Equal(t, executed, p.Status)
			require.Equal(t, []string{tc.call}, f.host.calls)
			event := f.executedEvent()
			require.Equal(t, shared.NewAmount(tc.amount), event.Amount)
			require.Equal(t, tc.amount != 0, event.DestinationAddress != "")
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

func TestARecallReportsOnlyWhatCameBack(t *testing.T) {
	for _, tc := range []struct{ inUse, returned uint64 }{{0, 30}, {1_000, 0}, {980, 20}} {
		f := newFixture(t)
		f.host.inUse = tc.inUse
		p, err := f.send(actionCases(f)["recall"].content)
		require.NoError(t, err)
		require.Equal(t, executed, f.pass(p).Status)
		event := f.executedEvent()
		require.Equal(t, shared.NewAmount(tc.returned), event.Amount)
		if tc.returned == 0 {
			require.Equal(t, f.self.String(), event.SourceAddress)
			require.Empty(t, event.DestinationAddress)
		} else {
			require.Equal(t, f.to, event.SourceAddress)
			require.NotEmpty(t, event.DestinationAddress)
		}
	}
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
	f.k.deps.BuilderPayee, f.k.deps.Timelock = nil, nil
	require.NoError(t, f.k.CheckPenaltyWiring())
	f.k.SetPenaltyReviewer(nil)
	require.Error(t, f.k.CheckPenaltyWiring())
	f.msg = NewMsgServerImpl(f.k)
	before := dump(f.ctx, f.key)
	for _, name := range []string{"propose payee", "accept payee", "cancel timelocked", "accept canceller", "propose emergency", "withdraw emergency", "veto emergency", "review penalties"} {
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
	p, err = f.send(actionCases(f)["claim"].content)
	require.NoError(t, err)
	p = f.pass(p)
	require.Equal(t, failed, p.Status)
	require.Equal(t, "internal error", p.FailureReason, "an unregistered text does not reach the state")
}

func TestAPanicInABlockFailsOnlyItsProposal(t *testing.T) {
	f := newFixture(t)
	p, err := f.send(actionCases(f)["propose beneficiary"].content)
	require.NoError(t, err)
	p = f.pass(p)
	good := f.pass(f.transfer(0, dailyLimit+1))
	f.host.panicking = true
	f.at(delaySeconds)
	f.endBlock()
	require.Equal(t, failed, f.get(p.Id).Status)
	require.Equal(t, "internal failure", f.get(p.Id).FailureReason)
	require.Equal(t, executed, f.get(good.Id).Status)

	// In a transaction the panic belongs to the transaction, out of gas included.
	p, err = f.send(actionCases(f)["claim"].content)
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
