package app

import (
	"context"
	"testing"

	sdkmath "cosmossdk.io/math"
	storetypes "cosmossdk.io/store/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	"github.com/cosmos/cosmos-sdk/types/tx/signing"
	authsigning "github.com/cosmos/cosmos-sdk/x/auth/signing"
	"github.com/stretchr/testify/require"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// openPool gives the node a place in the candidate pools of the epoch that begins now and of the
// next one, which are still open. A change of its support then writes its rows there again.
func (c *renewalChain) openPool(node feeExemptKey) {
	slot := uint32(node.addr[0])
	hub, address, epoch := c.app.HubKeeper, node.addr.String(), uint64(c.ctx.BlockHeight()/c.epochLength())
	require.NoError(c.t, hub.WriteOperatorCandidateSlot(c.ctx, address, hubtypes.OperatorCandidateSlotState{OperatorAddress: address, Slot: slot, SlotVersion: 1}))
	for _, target := range []uint64{epoch, epoch + 1} {
		require.NoError(c.t, hub.WriteCandidatePoolMember(c.ctx, hubtypes.NewCandidatePoolMemberKey(target, slot), hubtypes.CandidatePoolMemberState{
			Epoch: target, Slot: slot, SlotVersion: 1, OperatorAddress: address, BindingHash: make([]byte, 32),
			WeightInputs: &hubtypes.CandidateWeightInputsV1{ActiveBond: shared.NewAmount(0), AvailableBond: shared.NewAmount(0), PerformanceMethodVersion: uint32(hubtypes.PerformanceScoreMethodVersionV1)},
		}))
	}
	require.NoError(c.t, hub.CandidatePoolBuildStatus.Set(c.ctx, hubtypes.CandidatePoolBuildStatusState{
		TargetEpoch: epoch + 1, Status: hubtypes.CandidatePoolBuildStatus_CANDIDATE_POOL_BUILD_STATUS_PUBLISHED,
	}))
}

// requested is the gas a node asks for: what the message takes, a third more and 20,000.
func (c *renewalChain) requested(msg sdk.Msg) uint64 {
	ctx, _ := c.ctx.CacheContext()
	ctx = ctx.WithGasMeter(storetypes.NewInfiniteGasMeter())
	_, err := c.app.MsgServiceRouter().Handler(msg)(ctx, msg)
	require.NoError(c.t, err)
	const ante = 48_000
	return (ctx.GasMeter().GasConsumed()+ante)*13/10 + 20_000
}

// triedUpkeep records how often a renewal is tried before it goes without a fee, and with what gas.
type triedUpkeep struct {
	txPolicyHub
	tries     int
	mostGas   uint64
	mostLimit uint64
}

func (h *triedUpkeep) ModelSupportRenewalDue(ctx context.Context, msg *hubtypes.MsgBatchConfirmModelSupport) bool {
	h.tries++
	meter := sdk.UnwrapSDKContext(ctx).GasMeter()
	defer func() {
		h.mostGas, h.mostLimit = max(h.mostGas, meter.GasConsumedToLimit()), max(h.mostLimit, meter.Limit())
	}()
	return h.txPolicyHub.ModelSupportRenewalDue(ctx, msg)
}

// The upkeep messages and the challenges cannot use up each other's allowance.
func TestNodeUpkeepAndChallengesHaveSeparateAllowances(t *testing.T) {
	for _, models := range []int{2, 64} {
		c := newV1RenewalChain(t, models)
		c.suspend()
		c.skip(100)
		for _, msg := range []sdk.Msg{c.withdrawal(c.checker, c.checker, 0), reactivation(c.checker), c.message(c.checker, c.checker)} {
			_, err := c.deliver(c.checker, nil, c.params.MaxChallengeTxGas, msg)
			require.NoError(t, err)
		}
		t.Logf("%d models: %d of %d taken from the allowance", models, c.quotaUsed(c.checker), c.params.ChallengeQuotaGas)
		c.spendUpkeep(c.checker, 0)
		c.spendTheLargest(c.checker)

		c.spendTheLargest(c.worker)
		_, err := c.deliver(c.worker, nil, c.params.MaxChallengeTxGas, c.message(c.worker, c.worker))
		require.NoError(t, err)
	}
}

// Every model of a node is renewed by one transaction. One that asks for what it needs takes
// nothing in the end, and neither do the withdrawals of all the models.
func TestUpkeepThatSucceedsTakesNothing(t *testing.T) {
	c := newV1RenewalChain(t, 64)
	for _, node := range []feeExemptKey{c.worker, c.checker} {
		own := c.message(node, node)
		gas := c.requested(own)
		used, err := c.deliver(node, nil, gas, own)
		require.NoError(t, err)
		require.Zero(t, c.quotaUsed(node))
		t.Logf("64 models: %d gas used, %d requested", used, gas)
	}
	most := uint64(0)
	for i := range c.models {
		own := c.withdrawal(c.worker, c.worker, i)
		used, err := c.deliver(c.worker, nil, c.requested(own), own)
		require.NoError(t, err)
		most = max(most, used)
	}
	require.Zero(t, c.quotaUsed(c.worker))
	t.Logf("64 withdrawals: at most %d gas used", most)
}

// While pools are open a renewal takes more. It is free up to the limit of one transaction, and
// has a fee above it. In every other block 64 models are free.
func TestRenewalWhilePoolsAreOpen(t *testing.T) {
	for _, tt := range []struct {
		name         string
		models       int
		end, checker bool
		free         bool
	}{
		{"boundary", 8, false, false, true},
		{"boundary", 12, false, false, false},
		{"end", 12, true, false, true},
		{"end", 16, true, false, false},
		{"boundary", 16, false, true, true},
		{"end", 16, true, true, true},
	} {
		c := newV1RenewalChain(t, tt.models)
		node := c.worker
		if tt.checker {
			node = c.checker
		}
		c.openPool(node)
		if tt.end {
			c.skip(c.epochLength() - 1)
		}
		own := c.message(node, node)
		gas := c.requested(own)
		_, err := c.deliver(node, nil, gas, own)
		t.Logf("%s, %d models, checker %t: %d requested, %v", tt.name, tt.models, tt.checker, gas, err)
		if tt.free {
			require.NoError(t, err)
			continue
		}
		require.ErrorIs(t, err, sdkerrors.ErrInsufficientFee)
	}
}

// Without allowance the message is not tried, and with it no more than the gas requested is spent.
func TestTryingAnUpkeepMessageIsBounded(t *testing.T) {
	c := newV1RenewalChain(t, 32)
	c.openPool(c.worker)
	hub := &triedUpkeep{txPolicyHub: c.app.txPolicy.hub}
	c.app.txPolicy.hub = hub
	own := c.message(c.worker, c.worker)

	c.needsFee(c.worker, 1_000_000, "more gas than requested", own)
	require.Equal(t, 2, hub.tries)
	require.LessOrEqual(t, hub.mostLimit, uint64(1_000_000))
	require.LessOrEqual(t, hub.mostGas, uint64(1_000_000))
	require.Zero(t, c.quotaUsed(c.worker))

	hub.tries = 0
	fee := sdk.NewCoins(sdk.NewCoin(c.app.HubKeeper.GetHubParams(c.ctx).BusinessDenom, c.params.RequiredFee(1_000_000)))
	require.ErrorIs(t, c.admit(c.ctx, c.worker, fee, 1_000_000, own), sdkerrors.ErrInsufficientFunds)
	require.Zero(t, hub.tries, "a transaction with a fee")
	c.needsFee(c.stranger, 1_000_000, "no node", c.message(c.stranger, c.worker))
	require.Zero(t, hub.tries, "no node")
	c.spendUpkeep(c.worker, 900_000)
	for range 20 {
		c.needsFee(c.worker, 1_000_000, "no allowance", own)
	}
	require.Zero(t, hub.tries, "without allowance")

	c = newV1RenewalChain(t, 1)
	hub = &triedUpkeep{txPolicyHub: c.app.txPolicy.hub}
	c.app.txPolicy.hub = hub
	mempool := c.mempool()
	for range poolPerChallenger {
		_, err := c.app.txPolicy.pool.admitUpkeep(mempool, c.upkeepOf(c.worker), 1)
		require.NoError(t, err)
	}
	require.ErrorIs(t, c.send(mempool, signFeeExemptTx(t, c.app, mempool, c.worker, nil, 450_000, c.message(c.worker, c.worker))), sdkerrors.ErrMempoolIsFull)
	require.Zero(t, hub.tries, "without a place in the mempool")
}

// triedWhileOff is triedUpkeep for the older path.
type triedWhileOff struct {
	v1FeeExemptionState
	tries int
}

func (h *triedWhileOff) ModelSupportRenewalDue(ctx context.Context, msg *hubtypes.MsgBatchConfirmModelSupport) bool {
	h.tries++
	return h.v1FeeExemptionState.ModelSupportRenewalDue(ctx, msg)
}

// upkeepPaths runs a test with the transaction policy on and off. tries is how often a renewal
// was tried.
func upkeepPaths(t *testing.T, test func(t *testing.T, c *renewalChain, mempool func() sdk.Context, tries func() int)) {
	t.Run("policy on", func(t *testing.T) {
		c := newV1RenewalChain(t, 2)
		hub := &triedUpkeep{txPolicyHub: c.app.txPolicy.hub}
		c.app.txPolicy.hub = hub
		test(t, c, c.mempool, func() int { return hub.tries })
	})
	t.Run("policy off", func(t *testing.T) {
		c := newV1RenewalChain(t, 2)
		require.NoError(t, c.app.HubKeeper.TxPolicyRecord.Set(c.ctx, hubtypes.TxPolicyState{Version: 2}))
		hub := &triedWhileOff{v1FeeExemptionState: c.app.v1FeeExemption.hub}
		c.app.v1FeeExemption.hub = hub
		price := sdk.NewDecCoins(sdk.NewDecCoinFromDec(c.app.HubKeeper.GetHubParams(c.ctx).BusinessDenom, sdkmath.LegacyMustNewDecFromStr("0.005")))
		test(t, c, func() sdk.Context { return c.mempool().WithMinGasPrices(price) }, func() int { return hub.tries })
	})
}

// A message is tried only once its signature is verified, and a wrong one changes nothing for
// the node it names.
func TestAnUpkeepMessageWithAWrongSignatureIsNotTried(t *testing.T) {
	const gas = uint64(600_000)
	upkeepPaths(t, func(t *testing.T, c *renewalChain, mempool func() sdk.Context, tries func() int) {
		tx := signFeeExemptTx(t, c.app, c.ctx, c.worker, nil, gas, c.message(c.worker, c.worker))
		signatures, err := tx.(authsigning.SigVerifiableTx).GetSignaturesV2()
		require.NoError(t, err)
		signature := *signatures[0].Data.(*signing.SingleSignatureData)
		signature.Signature = append([]byte(nil), signature.Signature...)
		signature.Signature[10] ^= 1
		signatures[0].Data = &signature
		builder, err := c.app.TxConfig().WrapTxBuilder(tx)
		require.NoError(t, err)
		require.NoError(t, builder.SetSignatures(signatures...))
		for range 20 {
			require.ErrorIs(t, c.send(mempool(), builder.GetTx()), sdkerrors.ErrUnauthorized)
		}
		require.ErrorIs(t, c.send(c.ctx, builder.GetTx()), sdkerrors.ErrUnauthorized)
		require.Zero(t, tries())
		require.Zero(t, c.quotaUsed(c.worker))

		require.NoError(t, c.send(mempool(), signFeeExemptTx(t, c.app, c.ctx, c.worker, nil, gas, c.message(c.worker, c.worker))))
		require.Equal(t, 1, tries())
	})
}

// A node may send two messages without effect in a block. Then it waits for the next one. Other
// nodes, blocks and what is checked again are not concerned.
func TestUpkeepWithoutEffectIsLimitedInABlock(t *testing.T) {
	const gas = uint64(600_000)
	upkeepPaths(t, func(t *testing.T, c *renewalChain, mempool func() sdk.Context, tries func() int) {
		foreign := func() sdk.Tx {
			return signFeeExemptTx(t, c.app, c.ctx, c.worker, nil, gas, c.message(c.worker, c.checker))
		}
		own := func(node feeExemptKey) sdk.Tx {
			return signFeeExemptTx(t, c.app, c.ctx, node, nil, gas, c.message(node, node))
		}
		for range 5 {
			require.ErrorIs(t, c.send(mempool().WithIsReCheckTx(true), foreign()), sdkerrors.ErrInsufficientFee)
		}
		before := tries()
		for i := range 20 {
			want := sdkerrors.ErrInsufficientFee
			if i >= poolRefusedUpkeep {
				want = sdkerrors.ErrMempoolIsFull
			}
			require.ErrorIs(t, c.send(mempool(), foreign()), want)
		}
		require.Equal(t, poolRefusedUpkeep, tries()-before)
		require.ErrorIs(t, c.send(mempool(), own(c.worker)), sdkerrors.ErrMempoolIsFull, "try again later")
		require.NoError(t, c.send(mempool(), own(c.checker)), "another node")
		require.Zero(t, c.quotaUsed(c.worker))

		c.skip(1)
		require.NoError(t, c.send(mempool(), own(c.worker)), "in the next block")
	})
}

// Failed renewals can use up the allowance of the other two messages. A node without money then
// waits until enough has come back, which takes a few minutes.
func TestUpkeepMessagesShareOneAllowance(t *testing.T) {
	c := newV1RenewalChain(t, 1)
	c.suspend()
	c.skip(100)
	node := c.checker
	failed := 0
	for ; ; failed++ {
		cacheCtx, write := c.ctx.CacheContext()
		if _, err := c.app.AnteHandler()(cacheCtx, signFeeExemptTx(t, c.app, cacheCtx, node, nil, c.params.MaxChallengeTxGas, c.message(node, node)), false); err != nil {
			require.ErrorIs(t, err, sdkerrors.ErrInsufficientFee)
			break
		}
		write()
	}
	require.Equal(t, 3, failed, "failed renewals with the most gas")
	c.spendUpkeep(node, 0)

	require.Equal(t, c.params.ChallengeQuotaGas, c.quotaUsed(node))
	empty := c.ctx
	for _, message := range []func() sdk.Msg{
		func() sdk.Msg { return reactivation(node) },
		func() sdk.Msg { return c.withdrawal(node, node, 0) },
		func() sdk.Msg { return c.message(node, node) },
	} {
		c.ctx, _ = empty.CacheContext()
		gas := max(c.requested(message()), minFreeClaimGas)
		c.needsFee(node, gas, "no allowance", message())
		wait := int64((gas*c.params.ChallengeQuotaRefillBlocks + c.params.ChallengeQuotaGas - 1) / c.params.ChallengeQuotaGas)
		require.LessOrEqual(t, wait, int64(400))
		c.skip(wait + 1)
		msg := message()
		_, err := c.deliver(node, nil, gas, msg)
		require.NoError(t, err)
		t.Logf("%T: %d gas, free again after %d blocks", msg, gas, wait+1)
	}
}

// A node that sizes its renewal before a pool opens asks for too little once it is open. The
// chain refuses it without a fee and takes nothing from the allowance.
func TestARenewalSizedBeforeAPoolOpens(t *testing.T) {
	for _, name := range []string{"worker", "checker"} {
		for _, end := range []bool{true, false} {
			fits := map[int]bool{}
			for _, models := range []int{1, 2, 3, 4} {
				c := newV1RenewalChain(t, models)
				node := c.worker
				if name == "checker" {
					node = c.checker
				}
				gas := c.requested(c.message(node, node))
				c.openPool(node)
				if end {
					c.skip(c.epochLength() - 1)
				}
				own := c.message(node, node)
				used, err := c.deliver(node, nil, c.params.MaxChallengeTxGas, own)
				require.NoError(t, err)
				fits[models] = used <= gas
				t.Logf("%s, %d models, end of the epoch %t: %d requested before, %d taken", name, models, end, gas, used)
			}
			require.Equal(t, name == "checker", fits[1], "one model")
			require.False(t, fits[4])
		}
	}
	c := newV1RenewalChain(t, 4)
	gas := c.requested(c.message(c.worker, c.worker))
	c.openPool(c.worker)
	c.needsFee(c.worker, gas, "too little gas by now", c.message(c.worker, c.worker))
	require.Zero(t, c.quotaUsed(c.worker))
}

// failingUpkeep fails with something else than too little gas.
type failingUpkeep struct{ txPolicyHub }

func (failingUpkeep) ModelSupportRenewalDue(context.Context, *hubtypes.MsgBatchConfirmModelSupport) bool {
	panic("not for want of gas")
}

// Only running out of gas is a no. Any other panic is passed on.
func TestTryingAnUpkeepMessageHidesNoOtherPanic(t *testing.T) {
	c := newV1RenewalChain(t, 1)
	require.PanicsWithValue(t, "not for want of gas", func() {
		upkeepDue(c.ctx, c.app.TaskKeeper, failingUpkeep{c.app.txPolicy.hub}, c.message(c.worker, c.worker))
	})
}

// Nodes that keep up their support at the same time do not keep challenges out of the mempool.
func TestPoolCountsUpkeepApart(t *testing.T) {
	pool, _, at := poolFixture(t)
	for _, node := range []string{"a", "b"} {
		_, err := pool.admitUpkeep(at(10, node), node, poolUpkeepGas/2)
		require.NoError(t, err)
	}
	_, err := pool.admitUpkeep(at(10, "c"), "c", 1)
	require.ErrorIs(t, err, sdkerrors.ErrMempoolIsFull)
	undo, err := pool.admitQuota(at(10, "d"), challengeQuota, "d", poolChallengeGas)
	require.NoError(t, err)
	undo()
	_, err = pool.admitUpkeep(at(11, "e"), "e", 12_000_000)
	require.NoError(t, err, "in the next block")
	require.LessOrEqual(t, hubtypes.RecommendedTxPolicyParams().MaxChallengeTxGas, uint64(poolUpkeepGas))
}
