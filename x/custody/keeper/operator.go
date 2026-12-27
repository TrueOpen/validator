package keeper

import (
	"context"
	"slices"

	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/custody/types"
)

// SentByOperator reports whether a custody message comes from someone who may
// send it: a current member of the account it is about, or the operator of its
// hot wallet.
func (k Keeper) SentByOperator(ctx context.Context, msg sdk.Msg) bool {
	switch m := msg.(type) {
	case *types.MsgCustodyHotWithdraw:
		if !k.Enabled(ctx) {
			return false
		}
		custody, err := k.custody(ctx, m.CustodyId)
		return err == nil && custody.Limits.HotOperatorAddress != "" && custody.Limits.HotOperatorAddress == m.HotOperatorAddress
	case *types.MsgCustodyApprove:
		return k.sentByMember(ctx, m.MemberAddress, m.ProposalId)
	case *types.MsgCustodyCancel:
		return k.sentByMember(ctx, m.MemberAddress, m.ProposalId)
	case interface {
		GetMemberAddress() string
		GetCustodyId() uint64
	}:
		_, err := k.memberCustody(ctx, m.GetMemberAddress(), m.GetCustodyId())
		return err == nil
	}
	return false
}

func (k Keeper) sentByMember(ctx context.Context, member string, proposalID uint64) bool {
	if !k.Enabled(ctx) {
		return false
	}
	proposal, err := k.proposal(ctx, proposalID)
	if err != nil {
		return false
	}
	custody, err := k.custody(ctx, proposal.CustodyId)
	return err == nil && slices.Contains(custody.MemberAddresses, member)
}
