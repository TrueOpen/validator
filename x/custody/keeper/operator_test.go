package keeper

import (
	"testing"

	"github.com/stretchr/testify/require"

	shared "github.com/TrueOpen/node/x/shared/types"

	"github.com/TrueOpen/node/x/custody/types"
)

func TestSentByOperator(t *testing.T) {
	f := newFixture(t)
	p := f.transfer(0, 1)
	outsider := addressOf(0x55)
	for member, want := range map[string]bool{f.members[1]: true, outsider: false, f.hot: false, "": false} {
		require.Equal(t, want, f.k.SentByOperator(f.ctx, &types.MsgCustodyTransfer{MemberAddress: member, CustodyId: 1}), member)
		require.Equal(t, want, f.k.SentByOperator(f.ctx, &types.MsgCustodyApprove{MemberAddress: member, ProposalId: p.Id}), member)
		require.Equal(t, want, f.k.SentByOperator(f.ctx, &types.MsgCustodyCancel{MemberAddress: member, ProposalId: p.Id}), member)
	}
	require.True(t, f.k.SentByOperator(f.ctx, &types.MsgCustodyHotWithdraw{HotOperatorAddress: f.hot, CustodyId: 1}))
	require.False(t, f.k.SentByOperator(f.ctx, &types.MsgCustodyHotWithdraw{HotOperatorAddress: f.members[0], CustodyId: 1}))
	require.False(t, f.k.SentByOperator(f.ctx, &types.MsgCustodyTransfer{MemberAddress: f.members[1], CustodyId: 2}), "another account")
	require.False(t, f.k.SentByOperator(f.ctx, &types.MsgCustodyCancel{MemberAddress: f.members[1], ProposalId: p.Id + 1}))
	require.False(t, f.k.SentByOperator(f.ctx, &types.MsgCustodyHotWithdraw{CustodyId: 1}))

	custody, err := f.k.Custodies.Get(f.ctx, 1)
	require.NoError(t, err)
	custody.MemberAddresses = custody.MemberAddresses[1:]
	custody.Limits.HotOperatorAddress, custody.Limits.HotDailyLimit = "", shared.NewAmount(0)
	require.NoError(t, f.k.Custodies.Set(f.ctx, 1, custody))
	require.False(t, f.k.SentByOperator(f.ctx, &types.MsgCustodyApprove{MemberAddress: f.members[0], ProposalId: p.Id}), "a former member")
	require.False(t, f.k.SentByOperator(f.ctx, &types.MsgCustodyHotWithdraw{CustodyId: 1}), "no hot wallet")

	f.host.enabled = false
	require.False(t, f.k.SentByOperator(f.ctx, &types.MsgCustodyApprove{MemberAddress: f.members[1], ProposalId: p.Id}))
}
