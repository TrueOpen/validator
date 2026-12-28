package keeper

import (
	"testing"

	"cosmossdk.io/collections"
	storetypes "cosmossdk.io/store/types"
	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/custody/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

func TestTransferWithinTheLimitNeedsExactlyTheThreshold(t *testing.T) {
	f := newFixture(t)
	p := f.transfer(0, 400)
	require.Equal(t, open, p.Status)
	require.Equal(t, f.members[:1], p.ApprovalAddresses)

	response, err := f.approve(f.members[1], p)
	require.NoError(t, err)
	require.Equal(t, open, response.Status, "one vote short")
	require.Zero(t, f.balance(f.to))

	response, err = f.approve(f.members[4], p)
	require.NoError(t, err)
	require.Equal(t, &types.MsgCustodyApproveResponse{Status: executed}, response)
	require.Equal(t, uint64(400), f.balance(f.to))
	require.Equal(t, uint64(10), f.get(p.Id).FinishedHeight)
	require.NoError(t, f.k.CheckTotals(f.ctx))

	_, err = f.approve(f.members[2], p)
	require.ErrorIs(t, err, types.ErrProposalClosed)
	f.at(delaySeconds * 2)
	f.endBlock()
	require.Equal(t, uint64(400), f.balance(f.to), "paid once")
}

func TestThresholdOfOneAndOfAll(t *testing.T) {
	one := newFixture(t, func(c *types.Custody) { c.Threshold = 1 })
	require.Equal(t, executed, one.transfer(3, 1).Status)

	all := newFixture(t, func(c *types.Custody) { c.Threshold = 5 })
	p := all.transfer(0, 1)
	for _, member := range all.members[1:4] {
		_, err := all.approve(member, p)
		require.NoError(t, err)
	}
	require.Equal(t, open, all.get(p.Id).Status)
	_, err := all.approve(all.members[4], p)
	require.NoError(t, err)
	require.Equal(t, executed, all.get(p.Id).Status)
}

func TestARepeatedApprovalCountsOnce(t *testing.T) {
	f := newFixture(t)
	p := f.transfer(0, 1)
	before := dump(f.ctx, f.key)
	for range 5 {
		response, err := f.approve(f.members[0], p)
		require.NoError(t, err)
		require.Equal(t, open, response.Status)
	}
	require.Equal(t, before, dump(f.ctx, f.key), "nothing is written")

	big := f.pass(f.transfer(0, dailyLimit+1))
	response, err := f.approve(f.members[0], big)
	require.NoError(t, err)
	require.Equal(t, &types.MsgCustodyApproveResponse{Status: waiting, ExecutableTime: big.ExecutableTime}, response)
	_, err = f.approve(f.members[4], big)
	require.ErrorIs(t, err, types.ErrProposalClosed, "a waiting proposal has its approvals")
}

func TestApprovalMustNameTheAction(t *testing.T) {
	f := newFixture(t)
	p, other := f.transfer(0, 1), f.transfer(0, 2)
	hash, err := types.ActionHash("trueopen-test-1", 1, p.Id, 1, p.Action)
	require.NoError(t, err)
	require.Equal(t, hash, p.ActionHash)
	for name, mutate := range map[string]func(*types.MsgCustodyApprove){
		"no hash":               func(m *types.MsgCustodyApprove) { m.ActionHash = "" },
		"hash of another":       func(m *types.MsgCustodyApprove) { m.ActionHash = other.ActionHash },
		"another custody":       func(m *types.MsgCustodyApprove) { m.CustodyId = 2 },
		"hash of the wrong one": func(m *types.MsgCustodyApprove) { m.ProposalId = other.Id },
	} {
		msg := &types.MsgCustodyApprove{MemberAddress: f.members[1], ProposalId: p.Id, CustodyId: 1, ActionHash: p.ActionHash}
		mutate(msg)
		_, err := f.msg.CustodyApprove(f.ctx, msg)
		require.ErrorIs(t, err, types.ErrActionMismatch, name)
	}
	require.Len(t, f.get(p.Id).ApprovalAddresses, 1)
}

func TestOnlyMembersTakePart(t *testing.T) {
	f := newFixture(t)
	p := f.transfer(0, 1)
	for _, stranger := range []string{f.hot, f.to, f.self.String(), ""} {
		_, err := f.approve(stranger, p)
		require.ErrorIs(t, err, types.ErrNotMember)
		_, err = f.cancel(stranger, p.Id)
		require.ErrorIs(t, err, types.ErrNotMember)
		_, err = f.msg.CustodyTransfer(f.ctx, &types.MsgCustodyTransfer{MemberAddress: stranger, CustodyId: 1, RecipientAddress: f.to, Amount: shared.NewAmount(1)})
		require.ErrorIs(t, err, types.ErrNotMember)
	}
	_, err := f.msg.CustodyTransfer(f.ctx, &types.MsgCustodyTransfer{MemberAddress: f.members[0], CustodyId: 2, RecipientAddress: f.to, Amount: shared.NewAmount(1)})
	require.ErrorIs(t, err, types.ErrNotFound)
	_, err = f.approve(f.members[1], types.CustodyProposal{Id: 99, CustodyId: 1})
	require.ErrorIs(t, err, types.ErrNotFound)
}

func TestDelayedTransferRunsOnlyInItsWindow(t *testing.T) {
	f := newFixture(t)
	p := f.pass(f.transfer(0, dailyLimit+1))
	require.Equal(t, waiting, p.Status)
	require.Equal(t, uint64(startTime.Unix())+delaySeconds, p.ExecutableTime)

	f.at(delaySeconds - 1)
	f.endBlock()
	require.Equal(t, waiting, f.get(p.Id).Status)
	require.Zero(t, f.balance(f.to))

	f.at(delaySeconds)
	f.endBlock()
	require.Equal(t, executed, f.get(p.Id).Status)
	require.Equal(t, dailyLimit+1, f.balance(f.to))
	require.NoError(t, f.k.CheckTotals(f.ctx))
}

func TestAnExpiredProposalIsNeverExecuted(t *testing.T) {
	f := newFixture(t)
	untouched, approved := f.transfer(0, 1), f.pass(f.transfer(1, dailyLimit+1))

	// The chain stood still over the whole window of the approved one.
	f.at(lifetimeSeconds)
	_, err := f.approve(f.members[1], untouched)
	require.ErrorIs(t, err, types.ErrProposalExpired)
	_, err = f.cancel(f.members[1], untouched.Id)
	require.ErrorIs(t, err, types.ErrProposalExpired)
	f.endBlock()
	require.Equal(t, expired, f.get(untouched.Id).Status)
	require.Equal(t, expired, f.get(approved.Id).Status)
	require.Zero(t, f.balance(f.to))

	// One second earlier it still runs.
	f = newFixture(t)
	approved = f.pass(f.transfer(1, dailyLimit+1))
	f.at(lifetimeSeconds - 1)
	f.endBlock()
	require.Equal(t, executed, f.get(approved.Id).Status)
}

func TestAnApprovalTooLateForTheDelayIsRefused(t *testing.T) {
	f := newFixture(t)
	p := f.transfer(0, dailyLimit+1)
	_, err := f.approve(f.members[1], p)
	require.NoError(t, err)
	f.at(lifetimeSeconds - delaySeconds)
	_, err = f.approve(f.members[2], p)
	require.ErrorIs(t, err, types.ErrApprovalTooLate)
	f.at(lifetimeSeconds - delaySeconds - 1)
	response, err := f.approve(f.members[2], p)
	require.NoError(t, err)
	require.Equal(t, waiting, response.Status)
	f.at(lifetimeSeconds - 1)
	f.endBlock()
	require.Equal(t, executed, f.get(p.Id).Status)
}

func TestDailyLimitStartsAgainEachUTCDay(t *testing.T) {
	f := newFixture(t)
	f.at(secondsPerDay - 1)
	require.Equal(t, executed, f.pass(f.transfer(0, dailyLimit-10)).Status)
	require.Equal(t, executed, f.pass(f.transfer(0, 10)).Status, "exactly the limit")
	over := f.pass(f.transfer(0, 1))
	require.Equal(t, waiting, over.Status)

	pending := f.transfer(0, dailyLimit)
	f.at(secondsPerDay)
	require.Equal(t, executed, f.pass(pending).Status, "counted on the day it is executed")
	require.Equal(t, waiting, f.pass(f.transfer(0, 1)).Status)

	f.at(secondsPerDay - 1 + delaySeconds)
	f.endBlock()
	require.Equal(t, executed, f.get(over.Id).Status)
	usage, err := f.k.today(f.ctx, 1)
	require.NoError(t, err)
	require.Equal(t, shared.NewAmount(1), usage.NormalUsed, "a delayed transfer counts too")
	require.Equal(t, 2*dailyLimit+1, f.balance(f.to))
}

func TestLimitVariants(t *testing.T) {
	none := newFixture(t, func(c *types.Custody) { c.Limits.DailyLimit = shared.NewAmount(0) })
	require.Equal(t, waiting, none.pass(none.transfer(0, 1)).Status)

	unlimited := newFixture(t, func(c *types.Custody) {
		c.Limits.DailyLimit = shared.NewAmount(0)
		c.Limits.UnlimitedDaily = true
	})
	require.Equal(t, executed, unlimited.pass(unlimited.transfer(0, startBalance)).Status)
	require.Zero(t, unlimited.balance(unlimited.self.String()))
}

func TestChangingMembersVoidsOlderProposals(t *testing.T) {
	f := newFixture(t)
	collecting, delayed := f.transfer(0, 1), f.pass(f.transfer(1, dailyLimit+1))
	_, err := f.approve(f.members[1], collecting)
	require.NoError(t, err)

	newcomer := addressOf(6)
	change := f.pass(f.setMembers(0, 2, f.members[0], f.members[1], newcomer))
	require.Equal(t, waiting, change.Status, "a settings change waits")
	f.at(delaySeconds)
	f.endBlock()

	require.Equal(t, executed, f.get(change.Id).Status)
	custody := f.custody()
	require.Equal(t, uint64(2), custody.MemberVersion)
	require.Equal(t, uint32(2), custody.Threshold)
	require.Equal(t, sorted(f.members[0], f.members[1], newcomer), custody.MemberAddresses)
	require.Equal(t, voided, f.get(collecting.Id).Status)
	// Due in the same second with a lower id, so it ran before the change.
	require.Equal(t, executed, f.get(delayed.Id).Status)

	_, err = f.approve(f.members[0], collecting)
	require.ErrorIs(t, err, types.ErrProposalClosed)
	_, err = f.msg.CustodyTransfer(f.ctx, &types.MsgCustodyTransfer{MemberAddress: f.members[4], CustodyId: 1, RecipientAddress: f.to, Amount: shared.NewAmount(1)})
	require.ErrorIs(t, err, types.ErrNotMember)

	f.at(delaySeconds + secondsPerDay) // the delayed transfer used up this day
	p := f.transfer(0, 5)
	require.Equal(t, uint64(2), p.MemberVersion)
	_, err = f.approve(newcomer, p)
	require.NoError(t, err)
	require.Equal(t, executed, f.get(p.Id).Status)
}

func TestAWaitingProposalIsVoidedByAnEarlierMemberChange(t *testing.T) {
	f := newFixture(t)
	change := f.pass(f.setMembers(0, 3, f.members[:4]...))
	delayed := f.pass(f.transfer(1, dailyLimit+1))
	other := f.pass(f.setMembers(0, 1, f.members[:3]...))
	f.at(delaySeconds)
	f.endBlock()
	require.Equal(t, executed, f.get(change.Id).Status)
	require.Equal(t, voided, f.get(delayed.Id).Status, "due in the same block, but approved by the old members")
	require.Equal(t, voided, f.get(other.Id).Status)
	require.Zero(t, f.balance(f.to))
	require.Equal(t, uint32(3), f.custody().Threshold)
}

func TestMemberChangesAreChecked(t *testing.T) {
	f := newFixture(t)
	f.host.blocked = addressOf(0x55)
	for name, tc := range map[string]struct {
		members   []string
		threshold uint32
	}{
		"unsorted":          {[]string{f.members[1], f.members[0]}, 1},
		"duplicate":         {[]string{f.members[0], f.members[0]}, 1},
		"nobody":            {nil, 0},
		"no threshold":      {f.members, 0},
		"threshold too big": {f.members, 6},
		"the same":          {f.members, 3},
		"custody account":   {[]string{f.self.String()}, 1},
		"module account":    {[]string{f.host.blocked}, 1},
	} {
		_, err := f.msg.CustodySetMembers(f.ctx, &types.MsgCustodySetMembers{
			MemberAddress: f.members[0], CustodyId: 1, MemberAddresses: tc.members, Threshold: tc.threshold,
		})
		require.Error(t, err, name)
	}
}

func TestCancelling(t *testing.T) {
	f := newFixture(t)
	p := f.transfer(0, 1)
	status, err := f.cancel(f.members[3], p.Id)
	require.NoError(t, err)
	require.Equal(t, cancelled, status, "one member is enough")
	_, err = f.approve(f.members[1], p)
	require.ErrorIs(t, err, types.ErrProposalClosed)

	delayed := f.pass(f.transfer(0, dailyLimit+1))
	status, err = f.cancel(f.members[0], delayed.Id)
	require.NoError(t, err)
	require.Equal(t, cancelled, status)
	f.at(delaySeconds)
	f.endBlock()
	require.Zero(t, f.balance(f.to))

	removal := f.pass(f.setMembers(0, 3, f.members[:4]...))
	for range 4 {
		status, err = f.cancel(f.members[4], removal.Id)
		require.NoError(t, err)
		require.Equal(t, waiting, status, "a member cannot protect its own seat, however often it votes")
	}
	_, err = f.cancel(f.members[3], removal.Id)
	require.NoError(t, err)
	status, err = f.cancel(f.members[2], removal.Id)
	require.NoError(t, err)
	require.Equal(t, cancelled, status, "the threshold cancels")

	brake, err := f.msg.CustodyCancelTimelocked(f.ctx, &types.MsgCustodyCancelTimelocked{MemberAddress: f.members[0], CustodyId: 1, OperationId: 7, Reason: "wrong"})
	require.NoError(t, err)
	status, err = f.cancel(f.members[4], brake.ProposalId)
	require.NoError(t, err)
	require.Equal(t, open, status, "one member cannot disable the brake")
	require.Equal(t, executed, f.pass(f.get(brake.ProposalId)).Status)

	for _, name := range []string{"review penalties", "accept canceller", "propose emergency", "withdraw emergency", "veto emergency"} {
		p, err := f.send(actionCases(f)[name].content)
		require.NoError(t, err)
		status, err = f.cancel(f.members[4], p.Id)
		require.NoError(t, err)
		require.Equal(t, open, status, "one member cannot stop it: %s", name)
		require.Equal(t, executed, f.pass(f.get(p.Id)).Status)
	}
}

func TestOneMemberCannotCrowdOutTheOthers(t *testing.T) {
	f := newFixture(t)
	for range types.MaxOpenProposalsPerMember {
		f.transfer(4, 1)
	}
	_, err := f.msg.CustodyTransfer(f.ctx, &types.MsgCustodyTransfer{MemberAddress: f.members[4], CustodyId: 1, RecipientAddress: f.to, Amount: shared.NewAmount(1)})
	require.ErrorIs(t, err, types.ErrTooManyProposals)
	require.Equal(t, waiting, f.pass(f.setMembers(0, 3, f.members[:4]...)).Status)
	_, err = f.cancel(f.members[4], 1)
	require.NoError(t, err)
	f.transfer(4, 1)
}

// Nothing else a member proposed can keep it from refusing an emergency upgrade.
func TestARefusalHasAPlaceOfItsOwn(t *testing.T) {
	f := newFixture(t)
	veto := func(member int, id uint64) (types.CustodyProposal, error) {
		response, err := f.msg.CustodyVetoEmergency(f.ctx, &types.MsgCustodyVetoEmergency{MemberAddress: f.members[member], CustodyId: 1, EmergencyId: id, Reason: "no"})
		if err != nil {
			return types.CustodyProposal{}, err
		}
		return f.get(response.ProposalId), nil
	}
	for range types.MaxOpenProposalsPerMember {
		f.transfer(4, 1)
	}
	first, err := veto(4, 7)
	require.NoError(t, err)
	_, err = veto(4, 7)
	require.ErrorIs(t, err, types.ErrTooManyProposals, "one per member and upgrade")
	_, err = veto(4, 8)
	require.ErrorIs(t, err, errRefused, "only the one that is open")
	f.host.emergency = 8
	_, err = veto(4, 8)
	require.NoError(t, err, "an old refusal takes no place from the next one")
	require.Equal(t, failed, f.pass(first).Status)

	// Nor does it take a place from the others.
	f = newFixture(t)
	_, err = veto(4, 7)
	require.NoError(t, err)
	for range types.MaxOpenProposalsPerMember {
		f.transfer(4, 1)
	}
	_, err = f.msg.CustodyTransfer(f.ctx, &types.MsgCustodyTransfer{MemberAddress: f.members[4], CustodyId: 1, RecipientAddress: f.to, Amount: shared.NewAmount(1)})
	require.ErrorIs(t, err, types.ErrTooManyProposals)
}

// An account whose genesis still lists the retired action cannot take it, and a
// proposal of it that is open from before has no effect.
func TestExpeditingAnUpgradeIsRetired(t *testing.T) {
	f := newFixture(t)
	before := dump(f.ctx, f.key)
	_, err := f.msg.CustodyExpediteUpgrade(f.ctx, &types.MsgCustodyExpediteUpgrade{MemberAddress: f.members[0], CustodyId: 1, OperationId: 7, Reason: "fault"})
	require.ErrorIs(t, err, types.ErrActionRetired)
	require.Equal(t, before, dump(f.ctx, f.key))

	p := f.transfer(0, 1)
	p.Kind = types.CustodyActionKind_CUSTODY_ACTION_KIND_EXPEDITE_UPGRADE
	p.Action = types.CustodyAction{Content: &types.CustodyAction_ExpediteUpgrade{ExpediteUpgrade: &types.CustodyExpediteUpgrade{OperationId: 7, Reason: "fault"}}}
	p.ActionHash, err = types.ActionHash(f.ctx.ChainID(), 1, p.Id, p.MemberVersion, p.Action)
	require.NoError(t, err)
	require.NoError(t, f.k.Proposals.Set(f.ctx, p.Id, p))
	for _, member := range f.members[1:3] {
		_, err = f.approve(member, p)
		require.NoError(t, err)
	}
	require.NotEqual(t, executed, f.get(p.Id).Status)
	require.Empty(t, f.host.calls)
}

func TestSettingLimits(t *testing.T) {
	f := newFixture(t)
	valid := types.MsgCustodySetLimits{
		MemberAddress: f.members[0], CustodyId: 1, DailyLimit: shared.NewAmount(5),
		DelaySeconds: delaySeconds * 2, ProposalLifetimeSeconds: lifetimeSeconds,
	}
	for name, mutate := range map[string]func(*types.MsgCustodySetLimits){
		"omitted delay":    func(m *types.MsgCustodySetLimits) { m.DelaySeconds = 0 },
		"omitted lifetime": func(m *types.MsgCustodySetLimits) { m.ProposalLifetimeSeconds = 0 },
		"lifetime = delay": func(m *types.MsgCustodySetLimits) { m.ProposalLifetimeSeconds = m.DelaySeconds },
	} {
		msg := valid
		mutate(&msg)
		_, err := f.msg.CustodySetLimits(f.ctx, &msg)
		require.ErrorIs(t, err, types.ErrInvalidAction, name)
	}
	response, err := f.msg.CustodySetLimits(f.ctx, &valid)
	require.NoError(t, err)
	p := f.pass(f.get(response.ProposalId))
	require.Equal(t, uint64(startTime.Unix())+delaySeconds, p.ExecutableTime, "the delay in force")
	require.Equal(t, executed, f.pass(f.transfer(0, 6)).Status, "the old limit still applies")
	f.at(delaySeconds)
	f.endBlock()
	limits := f.custody().Limits
	require.Equal(t, shared.NewAmount(5), limits.DailyLimit)
	require.Equal(t, shared.NewAmount(0), limits.HotDailyLimit, "an omitted amount is zero")
	require.Empty(t, limits.HotOperatorAddress)
	require.Equal(t, uint64(1), f.custody().MemberVersion)
	later := f.pass(f.transfer(0, 6))
	require.Equal(t, uint64(f.ctx.BlockTime().Unix())+2*delaySeconds, later.ExecutableTime)

	bound := newFixture(t, func(c *types.Custody) {
		c.AllowedActions = []types.CustodyActionKind{types.CustodyActionKind_CUSTODY_ACTION_KIND_ALLOCATE_BOOTSTRAP}
		c.Limits.HotOperatorAddress, c.Limits.HotDestinationAddresses = "", nil
	})
	valid.HotOperatorAddress = bound.hot
	valid.HotDestinationAddresses = []string{bound.to}
	_, err = bound.msg.CustodySetLimits(bound.ctx, &valid)
	require.ErrorContains(t, err, "may TRANSFER", "an account that may not transfer gets no hot key either")
	_, err = bound.msg.CustodyTransfer(bound.ctx, &types.MsgCustodyTransfer{MemberAddress: bound.members[0], CustodyId: 1, RecipientAddress: bound.to, Amount: shared.NewAmount(1)})
	require.ErrorIs(t, err, types.ErrActionNotAllowed)
}

func TestHotWithdrawal(t *testing.T) {
	f := newFixture(t)
	withdraw := func(signer, to string, amount shared.Amount) (*types.MsgCustodyHotWithdrawResponse, error) {
		return f.msg.CustodyHotWithdraw(f.ctx, &types.MsgCustodyHotWithdraw{HotOperatorAddress: signer, CustodyId: 1, RecipientAddress: to, Amount: amount})
	}
	response, err := withdraw(f.hot, f.to, shared.NewAmount(60))
	require.NoError(t, err)
	require.Equal(t, shared.NewAmount(40), response.HotRemaining)
	require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, response.Status)

	before := dump(f.ctx, f.key)
	for name, tc := range map[string]struct {
		signer, to string
		amount     shared.Amount
		want       error
	}{
		"above the rest":     {f.hot, f.to, shared.NewAmount(41), types.ErrHotLimit},
		"overflowing amount": {f.hot, f.to, shared.NewAmount(^uint64(0)), types.ErrHotLimit},
		"another signer":     {f.members[0], f.to, shared.NewAmount(1), types.ErrNotHotOperator},
		"no signer":          {"", f.to, shared.NewAmount(1), types.ErrNotHotOperator},
		"another address":    {f.hot, f.members[0], shared.NewAmount(1), types.ErrHotDestination},
		"nothing":            {f.hot, f.to, shared.NewAmount(0), types.ErrInvalidAction},
		"no amount":          {f.hot, f.to, shared.Amount{}, types.ErrInvalidAction},
	} {
		_, err := withdraw(tc.signer, tc.to, tc.amount)
		require.ErrorIs(t, err, tc.want, name)
	}
	require.Equal(t, before, dump(f.ctx, f.key))

	response, err = withdraw(f.hot, f.to, shared.NewAmount(40))
	require.NoError(t, err)
	require.Equal(t, shared.NewAmount(0), response.HotRemaining)
	require.Equal(t, executed, f.pass(f.transfer(0, dailyLimit)).Status, "the two limits are separate")
	_, err = withdraw(f.hot, f.to, shared.NewAmount(1))
	require.ErrorIs(t, err, types.ErrHotLimit)
	f.at(secondsPerDay)
	_, err = withdraw(f.hot, f.to, shared.NewAmount(hotLimit))
	require.NoError(t, err)
	require.Equal(t, 2*hotLimit+dailyLimit, f.balance(f.to))
	require.NoError(t, f.k.CheckTotals(f.ctx))

	off := newFixture(t, func(c *types.Custody) { c.Limits.HotOperatorAddress = "" })
	_, err = off.msg.CustodyHotWithdraw(off.ctx, &types.MsgCustodyHotWithdraw{CustodyId: 1, RecipientAddress: off.to, Amount: shared.NewAmount(1)})
	require.ErrorIs(t, err, types.ErrNotHotOperator, "an empty operator turns it off")
}

func TestBlockedAddressesGetNothing(t *testing.T) {
	f := newFixture(t)
	p := f.pass(f.transfer(0, dailyLimit+1))
	f.host.blocked = f.to
	_, err := f.msg.CustodyTransfer(f.ctx, &types.MsgCustodyTransfer{MemberAddress: f.members[0], CustodyId: 1, RecipientAddress: f.to, Amount: shared.NewAmount(1)})
	require.ErrorIs(t, err, types.ErrRecipientForbidden)
	_, err = f.msg.CustodyHotWithdraw(f.ctx, &types.MsgCustodyHotWithdraw{HotOperatorAddress: f.hot, CustodyId: 1, RecipientAddress: f.to, Amount: shared.NewAmount(1)})
	require.ErrorIs(t, err, types.ErrRecipientForbidden)
	f.at(delaySeconds)
	f.endBlock()
	require.Equal(t, failed, f.get(p.Id).Status)
	require.Zero(t, f.balance(f.to))
}

// setLimits proposes the limits in force with one change.
func (f *fixture) setLimits(member int, change func(*types.CustodyLimits)) types.CustodyProposal {
	f.t.Helper()
	limits := f.custody().Limits
	change(&limits)
	response, err := f.msg.CustodySetLimits(f.ctx, &types.MsgCustodySetLimits{
		MemberAddress: f.members[member], CustodyId: 1,
		DailyLimit: limits.DailyLimit, UnlimitedDaily: limits.UnlimitedDaily,
		DelaySeconds: limits.DelaySeconds, ProposalLifetimeSeconds: limits.ProposalLifetimeSeconds,
		HotOperatorAddress: limits.HotOperatorAddress, HotDailyLimit: limits.HotDailyLimit,
		HotDestinationAddresses: limits.HotDestinationAddresses,
	})
	require.NoError(f.t, err)
	return f.get(response.ProposalId)
}

func stopHotKey(l *types.CustodyLimits) { l.HotOperatorAddress = "" }

func TestOnlyTighteningTheLimitsSkipsTheDelay(t *testing.T) {
	for name, tc := range map[string]struct {
		change    func(*types.CustodyLimits)
		immediate bool
	}{
		"hot key off":        {stopHotKey, true},
		"lower daily limit":  {func(l *types.CustodyLimits) { l.DailyLimit = shared.NewAmount(dailyLimit - 1) }, true},
		"lower hot limit":    {func(l *types.CustodyLimits) { l.HotDailyLimit = shared.NewAmount(hotLimit - 1) }, true},
		"destination away":   {func(l *types.CustodyLimits) { l.HotDestinationAddresses = nil }, true},
		"higher daily limit": {func(l *types.CustodyLimits) { l.DailyLimit = shared.NewAmount(dailyLimit + 1) }, false},
		"higher hot limit":   {func(l *types.CustodyLimits) { l.HotDailyLimit = shared.NewAmount(hotLimit + 1) }, false},
		"no daily limit": {func(l *types.CustodyLimits) {
			l.DailyLimit, l.UnlimitedDaily = shared.NewAmount(0), true
		}, false},
		"another hot key": {func(l *types.CustodyLimits) { l.HotOperatorAddress = addressOf(0x72) }, false},
		"new destination": {func(l *types.CustodyLimits) {
			l.HotDestinationAddresses = sorted(l.HotDestinationAddresses[0], addressOf(0x73))
		}, false},
		"longer delay":    {func(l *types.CustodyLimits) { l.DelaySeconds++ }, false},
		"longer lifetime": {func(l *types.CustodyLimits) { l.ProposalLifetimeSeconds++ }, false},
		"hot key off and a higher daily limit": {func(l *types.CustodyLimits) {
			stopHotKey(l)
			l.DailyLimit = shared.NewAmount(dailyLimit + 1)
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			before := f.custody().Limits
			p := f.setLimits(0, tc.change)
			_, err := f.approve(f.members[1], p)
			require.NoError(t, err)
			require.Equal(t, before, f.custody().Limits, "one approval short")
			p = f.pass(p)
			if tc.immediate {
				require.Equal(t, executed, p.Status)
				require.Equal(t, *p.Action.GetSetLimits(), f.custody().Limits)
				return
			}
			require.Equal(t, waiting, p.Status)
			require.Equal(t, before, f.custody().Limits)
			// Loosening keeps its brake: one member stops it.
			status, err := f.cancel(f.members[4], p.Id)
			require.NoError(t, err)
			require.Equal(t, cancelled, status)
		})
	}

	fromUnlimited := newFixture(t, func(c *types.Custody) {
		c.Limits.DailyLimit, c.Limits.UnlimitedDaily = shared.NewAmount(0), true
	})
	require.Equal(t, executed, fromUnlimited.pass(fromUnlimited.setLimits(0, func(l *types.CustodyLimits) {
		l.DailyLimit, l.UnlimitedDaily = shared.NewAmount(startBalance), false
	})).Status)
}

func TestAStolenHotKeyIsStoppedAtOnce(t *testing.T) {
	f := newFixture(t)
	withdraw := func() error {
		_, err := f.msg.CustodyHotWithdraw(f.ctx, &types.MsgCustodyHotWithdraw{HotOperatorAddress: f.hot, CustodyId: 1, RecipientAddress: f.to, Amount: shared.NewAmount(1)})
		return err
	}
	require.NoError(t, withdraw())
	// Both keep the hot key, so either would bring it back.
	raise := func(l *types.CustodyLimits) { l.DailyLimit = shared.NewAmount(dailyLimit * 2) }
	delayed, collecting := f.pass(f.setLimits(1, raise)), f.setLimits(2, raise)
	transfer := f.transfer(3, 1)

	stop := f.setLimits(0, stopHotKey)
	status, err := f.cancel(f.members[4], stop.Id)
	require.NoError(t, err)
	require.Equal(t, open, status, "one member cannot keep the hot key alive")
	require.Equal(t, executed, f.pass(stop).Status)
	require.ErrorIs(t, withdraw(), types.ErrNotHotOperator)

	require.Equal(t, cancelled, f.get(delayed.Id).Status)
	require.Equal(t, cancelled, f.get(collecting.Id).Status)
	require.Equal(t, open, f.get(transfer.Id).Status, "other actions go on")
	f.at(delaySeconds)
	f.endBlock()
	require.Empty(t, f.custody().Limits.HotOperatorAddress)

	restore := f.pass(f.setLimits(0, func(l *types.CustodyLimits) { l.HotOperatorAddress = f.hot }))
	require.Equal(t, waiting, restore.Status, "turning it on again waits")
}

func TestTheThresholdCancelsATightening(t *testing.T) {
	f := newFixture(t)
	p := f.setLimits(0, stopHotKey)
	for i, want := range []types.CustodyProposalStatus{open, open, cancelled} {
		status, err := f.cancel(f.members[i+2], p.Id)
		require.NoError(t, err)
		require.Equal(t, want, status)
	}
	require.Equal(t, f.hot, f.custody().Limits.HotOperatorAddress)
}

func TestTheRulesCanBeTurnedOff(t *testing.T) {
	f := newFixture(t)
	f.k.rules = types.Rules{}
	f.msg = NewMsgServerImpl(f.k)
	p := f.pass(f.setLimits(0, stopHotKey))
	require.Equal(t, waiting, p.Status)
	status, err := f.cancel(f.members[4], p.Id)
	require.NoError(t, err)
	require.Equal(t, cancelled, status)
}

func TestAMainnetBoundsTheThreshold(t *testing.T) {
	set := func(f *fixture, members int, threshold uint32) error {
		_, err := f.msg.CustodySetMembers(f.ctx, &types.MsgCustodySetMembers{
			MemberAddress: f.members[0], CustodyId: 1, MemberAddresses: f.members[:members], Threshold: threshold,
		})
		return err
	}
	f := newFixture(t)
	require.NoError(t, set(f, 5, 1), "a test chain is free to choose")
	f.ctx = f.ctx.WithChainID("trueopen-1")
	for _, tc := range []struct {
		members   int
		threshold uint32
		ok        bool
	}{{5, 1, false}, {5, 2, false}, {5, 4, true}, {4, 2, false}, {4, 3, false}, {4, 4, false}, {3, 2, false}, {3, 3, false}, {2, 2, false}, {1, 1, false}, {3, 4, false}} {
		if err := set(f, tc.members, tc.threshold); tc.ok {
			require.NoError(t, err, "%d of %d", tc.threshold, tc.members)
		} else {
			require.ErrorIs(t, err, types.ErrInvalidAction, "%d of %d", tc.threshold, tc.members)
		}
	}

	// The account of the team has a bound of its own, two of three.
	team := f.custody()
	team.Id = types.TeamCustodyID
	for members, ok := range map[int]bool{2: false, 3: true, 4: false} {
		err := f.k.checkAction(f.ctx, team, types.CustodyAction{Content: &types.CustodyAction_SetMembers{
			SetMembers: &types.CustodySetMembers{MemberAddresses: f.members[:members], Threshold: 2},
		}})
		require.Equal(t, ok, err == nil, "2 of %d: %v", members, err)
	}

	for chainID, refused := range map[string]bool{"trueopen-1": true, "": true, "trueopen-testnet-1": false, "trueopen-devnet-1": false} {
		source := newFixture(t, func(c *types.Custody) { c.Threshold = 1 })
		gs, err := source.k.ExportGenesis(source.ctx)
		require.NoError(t, err)
		target := emptyFixture(t)
		err = target.k.InitGenesis(target.ctx.WithChainID(chainID), *gs)
		if refused {
			require.ErrorContains(t, err, "threshold must be at least 3 for 5 members", chainID)
		} else {
			require.NoError(t, err, chainID)
		}
	}

	// The import takes the bound of the account itself, too.
	source := newFixture(t, func(c *types.Custody) { c.MemberAddresses, c.Threshold = c.MemberAddresses[:3], 2 })
	gs, err := source.k.ExportGenesis(source.ctx)
	require.NoError(t, err)
	target := emptyFixture(t)
	require.ErrorContains(t, target.k.InitGenesis(target.ctx.WithChainID("trueopen-1"), *gs), "at least 5 members")
}

func TestOnlyTheExchangeGetsAHotKeyOnAMainnet(t *testing.T) {
	const most = uint64(50_000_000_000_000)
	limits := func(chainID string, id uint64, operator string, daily uint64) error {
		f := newFixture(t)
		custody := f.custody()
		custody.Id = id
		return f.k.checkAction(f.ctx.WithChainID(chainID), custody, types.CustodyAction{Content: &types.CustodyAction_SetLimits{
			SetLimits: &types.CustodyLimits{HotOperatorAddress: operator, HotDailyLimit: shared.NewAmount(daily), UnlimitedDaily: true},
		}})
	}
	hot := addressOf(0x72)
	for _, id := range []uint64{types.LiquidityCustodyID, types.FoundationCustodyID, types.InvestorCustodyID, 5} {
		require.ErrorContains(t, limits("trueopen-1", id, hot, 1), "must have no hot operator")
		require.NoError(t, limits("trueopen-1", id, "", 0))
		require.NoError(t, limits("trueopen-testnet-1", id, hot, most+1))
	}
	require.NoError(t, limits("trueopen-1", types.ExchangeCustodyID, hot, most))
	require.NoError(t, limits("trueopen-1", types.ExchangeCustodyID, "", 0))
	for _, daily := range []uint64{0, most + 1} {
		require.ErrorContains(t, limits("trueopen-1", types.ExchangeCustodyID, hot, daily), "hot_daily_limit must be in [1, 50000000000000]")
	}
}

// A tightening has to go through whatever else is open: with the most members, each
// with as many large proposals as allowed, it costs what it costs with none.
func TestATighteningCostsTheSameWhateverIsOpen(t *testing.T) {
	var members, destinations []string
	for i := range byte(types.MaxMembers) {
		members, destinations = append(members, addressOf(0x80+i)), append(destinations, addressOf(0xb0+i))
	}
	members, destinations = sorted(members...), sorted(destinations...)
	raise := func(l *types.CustodyLimits) { l.DailyLimit = shared.NewAmount(dailyLimit * 2) }
	tighten := func(others int) (*fixture, uint64) {
		f := newFixture(t, func(c *types.Custody) {
			c.MemberAddresses, c.Threshold, c.Limits.HotDestinationAddresses = members, 17, destinations
		})
		f.members = members
		for i := range others {
			f.setLimits(len(members)-1-i/types.MaxOpenProposalsPerMember, raise)
		}
		stop := f.setLimits(0, stopHotKey)
		outer, used := f.ctx, uint64(0)
		for _, member := range members[1:17] {
			f.ctx = outer.WithGasMeter(storetypes.NewInfiniteGasMeter())
			_, err := f.approve(member, stop)
			require.NoError(t, err)
			used = f.ctx.GasMeter().GasConsumed()
		}
		f.ctx = outer
		require.Equal(t, executed, f.get(stop.Id).Status)
		require.Empty(t, f.custody().Limits.HotOperatorAddress)
		return f, used
	}
	_, alone := tighten(0)
	most := types.MaxMembers*types.MaxOpenProposalsPerMember - 1
	f, crowded := tighten(most)
	require.InDelta(t, alone, crowded, 1_000, "only the ids are longer")
	require.Less(t, crowded, uint64(1_000_000))

	// Every one of them is cancelled, in the queries and after an import too.
	listed, err := f.query.CustodyProposals(f.ctx, &types.QueryCustodyProposalsRequest{CustodyId: 1, Status: cancelled, Limit: maxProposalPage})
	require.NoError(t, err)
	require.Len(t, listed.Proposals, maxProposalPage)
	gs, err := f.k.ExportGenesis(f.ctx)
	require.NoError(t, err)
	target := emptyFixture(t)
	require.NoError(t, target.k.InitGenesis(target.ctx, *gs))
	_, err = target.k.LimitsFloor.Get(target.ctx, 1)
	require.ErrorIs(t, err, collections.ErrNotFound)
	for id := uint64(1); id <= uint64(most); id++ {
		require.Equal(t, cancelled, f.get(id).Status)
		require.Equal(t, cancelled, target.get(id).Status)
	}

	// They no longer count for a member, nobody can approve or cancel them, and the
	// queue closes the rest when they expire.
	last := f.get(1)
	_, err = f.approve(members[3], last)
	require.ErrorIs(t, err, types.ErrProposalClosed)
	_, err = f.cancel(members[3], last.Id)
	require.ErrorIs(t, err, types.ErrProposalClosed)
	fresh := f.setLimits(len(members)-1, raise)
	require.Equal(t, open, fresh.Status, "one written after the tightening is not affected")
	stored, err := f.k.Proposals.Get(f.ctx, 1)
	require.NoError(t, err)
	require.Equal(t, uint64(10), stored.FinishedHeight)
	f.at(lifetimeSeconds)
	f.endBlock()
	f.endBlock()
	stored, err = f.k.Proposals.Get(f.ctx, uint64(most))
	require.NoError(t, err)
	require.Equal(t, cancelled, stored.Status)
	active := 0
	require.NoError(t, f.k.ActiveProposals.Walk(f.ctx, nil, func(activeKey) (bool, error) { active++; return false, nil }))
	require.Zero(t, active)
}
