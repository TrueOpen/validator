package keeper

import (
	"testing"

	"github.com/cosmos/gogoproto/proto"
	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/task/types"
)

// A compensation claim is due exactly while its handler registers it.
func TestDispatchClaimDue(t *testing.T) {
	f := newDispatchFixture(t)
	entry := f.entry(t, f.signedOrder(t, 0, f.delegateKey), f.hub.builders[0])
	params, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	deadline, closes, err := dispatchWindowBounds(entry.SignedOrder.Order.EarliestSubmitHeight, entry.WinnerTicket.BoundChangeHeight,
		params.Dispatch.RecordDeadlineBlocks, params.Dispatch.DispatchCompensationClaimWindowBlocks)
	require.NoError(t, err)
	claim := func(change func(*types.MsgClaimDispatchCompensation)) *types.MsgClaimDispatchCompensation {
		msg := &types.MsgClaimDispatchCompensation{Order: entry.SignedOrder, Ticket: entry.WinnerTicket, Accept: entry.Accept, SubmitterAddress: f.worker}
		msg = proto.Clone(msg).(*types.MsgClaimDispatchCompensation)
		if change != nil {
			change(msg)
		}
		return msg
	}
	requireDue := func(height uint64, msg *types.MsgClaimDispatchCompensation, due bool, name string) {
		t.Helper()
		dispatchFixtureHeight(f, height)
		require.Equal(t, due, f.keeper.DispatchClaimDue(f.ctx, msg), name)
		cacheCtx, _ := sdkContextFrom(f.ctx).CacheContext()
		_, err := NewMsgServerImpl(f.keeper).ClaimDispatchCompensation(cacheCtx, msg)
		require.Equal(t, due, err == nil, "%s: %v", name, err)
	}
	requireDue(deadline, claim(nil), false, "the order can still be recorded")
	requireDue(deadline+1, claim(nil), true, "the first height")
	requireDue(closes, claim(nil), true, "the last height")
	requireDue(closes+1, claim(nil), false, "late")
	for name, change := range map[string]func(*types.MsgClaimDispatchCompensation){
		"no acceptance":              func(m *types.MsgClaimDispatchCompensation) { m.Accept = nil },
		"an unsigned acceptance":     func(m *types.MsgClaimDispatchCompensation) { m.Accept.ServiceSignature = make([]byte, 64) },
		"an unsigned ticket":         func(m *types.MsgClaimDispatchCompensation) { m.Ticket.BuilderServiceSignature = make([]byte, 64) },
		"another node's acceptance":  func(m *types.MsgClaimDispatchCompensation) { m.SubmitterAddress = f.hub.builders[1] },
		"an acceptance of no ticket": func(m *types.MsgClaimDispatchCompensation) { m.Accept.DispatchTicketHash = make([]byte, 32) },
	} {
		requireDue(deadline+1, claim(change), false, name)
	}
	for _, msg := range []*types.MsgClaimDispatchCompensation{nil, {}, {Order: &types.SignedOrderV2{}, Ticket: &types.DispatchTicketV1{}, Accept: &types.DispatchAcceptV1{}}} {
		require.False(t, f.keeper.DispatchClaimDue(f.ctx, msg))
	}
	dispatchFixtureClaim(t, f, entry, deadline+1)
	require.False(t, f.keeper.DispatchClaimDue(f.ctx, claim(nil)), "claimed already")
}
