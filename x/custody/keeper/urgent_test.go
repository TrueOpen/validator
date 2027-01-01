package keeper

import (
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	shared "github.com/TrueOpen/node/x/shared/types"

	"github.com/TrueOpen/node/x/custody/types"
)

func TestUrgentFor(t *testing.T) {
	f := newFixture(t)
	urgent := func(msg sdk.Msg) bool {
		t.Helper()
		id, threshold, yes := f.k.UrgentFor(f.ctx, msg)
		if yes {
			require.Equal(t, uint64(1), id)
			require.Equal(t, f.custody().Threshold, threshold)
		}
		return yes
	}
	set := func(member string, change func(*types.CustodyLimits)) *types.MsgCustodySetLimits {
		l := f.custody().Limits
		change(&l)
		return &types.MsgCustodySetLimits{
			MemberAddress: member, CustodyId: 1, DailyLimit: l.DailyLimit, UnlimitedDaily: l.UnlimitedDaily, DelaySeconds: l.DelaySeconds,
			ProposalLifetimeSeconds: l.ProposalLifetimeSeconds, HotOperatorAddress: l.HotOperatorAddress, HotDailyLimit: l.HotDailyLimit,
			HotDestinationAddresses: l.HotDestinationAddresses,
		}
	}
	raise := func(l *types.CustodyLimits) { l.DailyLimit = shared.NewAmount(dailyLimit * 2) }
	require.True(t, urgent(set(f.members[0], stopHotKey)))
	require.False(t, urgent(set(f.members[0], raise)))
	require.False(t, urgent(set(f.members[0], func(*types.CustodyLimits) {})), "no change")
	require.False(t, urgent(set(f.members[0], func(l *types.CustodyLimits) { stopHotKey(l); raise(l) })), "loosens one limit")
	require.False(t, urgent(set(addressOf(0x99), stopHotKey)), "not a member")

	review := &types.MsgCustodyReviewPenalties{MemberAddress: f.members[0], CustodyId: 1}
	require.True(t, urgent(review))
	veto := &types.MsgCustodyCancelTimelocked{MemberAddress: f.members[0], CustodyId: 1}
	require.True(t, urgent(veto))
	emergency := []sdk.Msg{
		&types.MsgCustodyProposeEmergency{MemberAddress: f.members[0], CustodyId: 1},
		&types.MsgCustodyWithdrawEmergency{MemberAddress: f.members[0], CustodyId: 1},
		&types.MsgCustodyVetoEmergency{MemberAddress: f.members[0], CustodyId: 1},
	}
	for _, msg := range emergency {
		require.True(t, urgent(msg), sdk.MsgTypeURL(msg))
	}
	reviews := []sdk.Msg{
		&types.MsgCustodyResolveSettlementReview{MemberAddress: f.members[0], CustodyId: 1},
		&types.MsgCustodyResolveConvictionReview{MemberAddress: f.members[0], CustodyId: 1},
		&types.MsgCustodyDismissFreezeCause{MemberAddress: f.members[0], CustodyId: 1},
	}
	for _, msg := range reviews {
		require.True(t, urgent(msg), sdk.MsgTypeURL(msg))
	}
	for _, name := range []string{"settlement review", "conviction review", "dismiss cause"} {
		p, err := f.send(actionCases(f)[name].content)
		require.NoError(t, err)
		require.True(t, urgent(&types.MsgCustodyApprove{MemberAddress: f.members[1], CustodyId: 1, ProposalId: p.Id, ActionHash: p.ActionHash}), name)
	}
	require.False(t, urgent(&types.MsgCustodyExpediteUpgrade{MemberAddress: f.members[0], CustodyId: 1}), "retired")
	require.False(t, urgent(&types.MsgCustodyReviewPenalties{MemberAddress: addressOf(0x99), CustodyId: 1}), "not a member")
	require.False(t, urgent(&types.MsgCustodyReviewPenalties{MemberAddress: f.members[0], CustodyId: 2}), "no such account")
	require.False(t, urgent(&types.MsgCustodyTransfer{MemberAddress: f.members[0], CustodyId: 1}))

	approve := func(p types.CustodyProposal) *types.MsgCustodyApprove {
		return &types.MsgCustodyApprove{MemberAddress: f.members[1], CustodyId: 1, ProposalId: p.Id, ActionHash: p.ActionHash}
	}
	raising, stopping := f.setLimits(0, raise), f.setLimits(0, stopHotKey)
	require.False(t, urgent(approve(raising)))
	require.True(t, urgent(approve(stopping)))
	other := approve(stopping)
	other.CustodyId = 2
	second := f.custody()
	second.Id = 2
	require.NoError(t, f.k.Custodies.Set(f.ctx, second.Id, second))
	id, _, yes := f.k.UrgentFor(f.ctx, other)
	require.False(t, yes, "a proposal of another account")
	require.Zero(t, id)
	require.False(t, urgent(&types.MsgCustodyApprove{MemberAddress: f.members[1], CustodyId: 1, ProposalId: 99}))
	withdrawn := f.setLimits(0, stopHotKey)
	for _, member := range f.members[:f.custody().Threshold] {
		_, err := f.cancel(member, withdrawn.Id)
		require.NoError(t, err)
	}
	require.False(t, urgent(approve(withdrawn)), "cancelled")
	require.Equal(t, executed, f.pass(stopping).Status)
	require.False(t, urgent(approve(stopping)), "executed")

	pause := &types.MsgCustodyPauseIssuance{MemberAddress: f.members[0], CustodyId: 1}
	resume := &types.MsgCustodyResumeIssuance{MemberAddress: f.members[0], CustodyId: 1}
	require.True(t, urgent(pause))
	require.True(t, urgent(resume))
	require.False(t, urgent(&types.MsgCustodyPauseIssuance{MemberAddress: addressOf(0x99), CustodyId: 1}), "not a member")
	require.False(t, urgent(&types.MsgCustodyPauseIssuance{MemberAddress: f.members[0], CustodyId: 2}), "not the issuer")
	require.False(t, urgent(&types.MsgCustodyMint{MemberAddress: f.members[0], CustodyId: 1}))

	custody := f.custody()
	custody.AllowedActions = nil
	require.NoError(t, f.k.Custodies.Set(f.ctx, 1, custody))
	require.False(t, urgent(review), "an account that may not review")
	require.False(t, urgent(veto), "an account that may not cancel")
	require.False(t, urgent(pause), "an account that may not mint")
	require.False(t, urgent(resume), "an account that may not resume")
	for _, msg := range append(emergency, reviews...) {
		require.False(t, urgent(msg), "an account that has no part in it: %s", sdk.MsgTypeURL(msg))
	}
}
