package keeper

import (
	"bytes"
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/shield/types"
)

func queueRefunds(t *testing.T, count int) *shieldTestEnv {
	t.Helper()
	env := newShieldTestEnv(t)
	session := bytes.Repeat([]byte{0xab}, 32)
	require.NoError(t, env.k.SessionRefundStates.Set(env.ctx, session, types.ShieldSessionRefundStateV1{SessionId: session, NextPayoutSeq: 1}))
	tree, err := env.k.Tree.Get(env.ctx)
	require.NoError(t, err)
	tree.ReservedCloseLeafSlots = uint64(count)
	require.NoError(t, env.k.Tree.Set(env.ctx, tree))
	for i := 0; i < count; i++ {
		require.NoError(t, env.k.OnShieldSessionRefund(env.ctx, session, deterministicCommitment(9999), uint64(100+i), true))
	}
	return env
}

func refundState(t *testing.T, env *shieldTestEnv) (leaves, pending uint64) {
	t.Helper()
	tree, err := env.k.Tree.Get(env.ctx)
	require.NoError(t, err)
	pending, err = env.k.getPendingRefundCount(env.ctx)
	require.NoError(t, err)
	return tree.NextLeafIndex, pending
}

func deferrals(ctx sdk.Context) (count int) {
	for _, event := range ctx.EventManager().Events() {
		if event.Type == EventTypeShieldRefundDeferred {
			count++
		}
	}
	return count
}

func (env *shieldTestEnv) refundsAt(t *testing.T, height int64) sdk.Context {
	t.Helper()
	ctx := sdk.UnwrapSDKContext(env.ctx).WithBlockHeight(height).WithEventManager(sdk.NewEventManager())
	require.NoError(t, env.k.ProcessPendingShieldRefunds(ctx))
	return ctx
}

func TestBadRefundStaysQueuedAndTheOthersAreInserted(t *testing.T) {
	env := queueRefunds(t, 3)
	refund, err := env.k.PendingRefunds.Get(env.ctx, 1)
	require.NoError(t, err)
	good := refund
	refund.Amount = shared.NewAmount(0)
	require.NoError(t, env.k.PendingRefunds.Set(env.ctx, 1, refund))

	height := int64(100)
	for attempt := 1; attempt <= maxRefundAttempts; attempt++ {
		require.Equal(t, 1, deferrals(env.refundsAt(t, height)))
		leaves, pending := refundState(t, env)
		require.Equal(t, uint64(2), leaves)
		require.Equal(t, uint64(1), pending)
		wait := int64(refundRetryBlocks) << (attempt - 1)
		require.Zero(t, deferrals(env.refundsAt(t, height+wait-1)))
		height += wait
	}
	require.Zero(t, deferrals(env.refundsAt(t, height)), "no more attempts")
	failures, err := env.k.RefundFailures.Get(env.ctx)
	require.NoError(t, err)
	require.Equal(t, uint64(maxRefundAttempts), failures.K1())

	require.NoError(t, env.k.PendingRefunds.Set(env.ctx, 1, good))
	require.NoError(t, env.k.ReleaseRefundHolds(env.ctx))
	env.refundsAt(t, height+1)
	leaves, pending := refundState(t, env)
	require.Equal(t, uint64(3), leaves)
	require.Zero(t, pending)
}

func TestTreeFailureKeepsEveryRefundQueued(t *testing.T) {
	env := queueRefunds(t, 2)
	tree, err := env.k.Tree.Get(env.ctx)
	require.NoError(t, err)
	broken := tree
	broken.FilledSubtrees = nil
	require.NoError(t, env.k.Tree.Set(env.ctx, broken))
	require.Equal(t, 1, deferrals(env.refundsAt(t, 100)))
	require.Zero(t, deferrals(env.refundsAt(t, 101)), "reported once while it lasts")
	leaves, pending := refundState(t, env)
	require.Zero(t, leaves)
	require.Equal(t, uint64(2), pending)

	require.NoError(t, env.k.Tree.Set(env.ctx, tree))
	env.refundsAt(t, 102)
	leaves, pending = refundState(t, env)
	require.Equal(t, uint64(2), leaves)
	require.Zero(t, pending)
}

func TestRefundCountMismatchStillStopsTheChain(t *testing.T) {
	env := queueRefunds(t, 2)
	require.NoError(t, env.k.PendingRefundCount.Set(env.ctx, 1))
	require.ErrorIs(t, env.k.ProcessPendingShieldRefunds(env.ctx), types.ErrInvariantBroken)
}
