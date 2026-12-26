package keeper

import (
	"testing"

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
	hash, err := types.ActionHash("custody-test-1", 1, p.Id, 1, p.Action)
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
