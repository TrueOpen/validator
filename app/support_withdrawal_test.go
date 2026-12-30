package app

import (
	"testing"

	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	"github.com/stretchr/testify/require"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	tasktypes "github.com/TrueOpen/node/x/task/types"
)

// newV1RenewalChain is a renewalChain with the V1 protocol on.
func newV1RenewalChain(t *testing.T, models int) *renewalChain {
	c := newRenewalChain(t, models)
	c.setV1(true)
	return c
}

func (c *renewalChain) setV1(on bool) {
	params, err := c.app.TaskKeeper.Params.Get(c.ctx)
	require.NoError(c.t, err)
	params = params.WithV1Recommended(1)
	params.Verification.V1ProtocolEnabled = on
	require.NoError(c.t, c.app.TaskKeeper.Params.Set(c.ctx, params))
}

func (c *renewalChain) withdrawal(sender, node feeExemptKey, model int) *hubtypes.MsgWithdrawModelSupport {
	return &hubtypes.MsgWithdrawModelSupport{SubmitterAddress: sender.addr.String(), OperatorAddress: node.addr.String(), ModelId: c.models[model]}
}

func (c *renewalChain) mempool() sdk.Context {
	return c.ctx.WithIsCheckTx(true).WithExecMode(sdk.ExecModeCheck)
}

// needsFee checks that the mempool and a block both refuse the messages without a fee.
func (c *renewalChain) needsFee(sender feeExemptKey, gas uint64, reason string, msgs ...sdk.Msg) {
	c.t.Helper()
	for _, ctx := range []sdk.Context{c.mempool(), c.ctx} {
		require.ErrorIs(c.t, c.admit(ctx, sender, nil, gas, msgs...), sdkerrors.ErrInsufficientFee, reason)
	}
}

// pay gives the node the fee of one transaction and sends it.
func (c *renewalChain) pay(node feeExemptKey, gas uint64, msg sdk.Msg) uint64 {
	c.t.Helper()
	fee := sdk.NewCoins(sdk.NewCoin(c.app.HubKeeper.GetHubParams(c.ctx).BusinessDenom, c.params.RequiredFee(gas)))
	require.NoError(c.t, c.app.BankKeeper.SendCoins(c.ctx, c.stranger.addr, node.addr, fee))
	used, err := c.deliver(node, fee, gas, msg)
	require.NoError(c.t, err)
	return used
}

func (c *renewalChain) declared(node feeExemptKey, model int) bool {
	support, err := c.app.HubKeeper.GetModelSupportState(c.ctx, node.addr.String(), c.models[model])
	require.NoError(c.t, err)
	return support.DeclaredSupport
}

// spendTheLargest sends the three largest challenges the allowance is for, then a claim.
func (c *renewalChain) spendTheLargest(node feeExemptKey) {
	c.t.Helper()
	c.app.txPolicy.task = &claimsDue{txPolicyTask: c.app.txPolicy.task, due: true}
	send := func(gas uint64, msg sdk.Msg) {
		cacheCtx, write := c.ctx.CacheContext()
		_, err := c.app.AnteHandler()(cacheCtx, signFeeExemptTx(c.t, c.app, cacheCtx, node, nil, gas, msg), false)
		require.NoError(c.t, err)
		write()
	}
	for range 3 {
		send(c.params.MaxChallengeTxGas, &tasktypes.MsgChallengeDispatchSkip{ChallengerAddress: node.addr.String()})
	}
	send(1_000_000, unfoundedClaim(node))
}

// A Worker and a Checker without money withdraw their support of a model, and a message that
// would change nothing or is not their own needs a fee.
func TestANodeWithoutMoneyWithdrawsItsSupport(t *testing.T) {
	const gas = uint64(400_000)
	for _, name := range []string{"worker", "checker"} {
		t.Run(name, func(t *testing.T) {
			c := newV1RenewalChain(t, 2)
			node, other := c.worker, c.checker
			if name == "checker" {
				node, other = other, node
			}
			own := c.withdrawal(node, node, 0)
			require.True(t, c.app.BankKeeper.GetAllBalances(c.ctx, node.addr).IsZero())
			require.NoError(t, c.admit(c.mempool(), node, nil, gas, own))
			unknown := c.withdrawal(node, node, 0)
			unknown.ModelId = make([]byte, 32)
			c.needsFee(node, gas, "another node's support", c.withdrawal(node, other, 0))
			c.needsFee(node, gas, "a model it never declared", unknown)
			c.needsFee(node, gas, "two messages", own, c.withdrawal(node, node, 1))
			c.needsFee(node, gas, "with a renewal", own, c.message(node, node))
			c.needsFee(node, minFreeClaimGas-1, "too little gas", own)
			c.needsFee(node, maxFreeWithdrawalGas+1, "too much gas", own)
			c.needsFee(c.stranger, gas, "no node", c.withdrawal(c.stranger, node, 0))
			c.setV1(false)
			c.needsFee(node, gas, "the chain refuses it", own)
			c.setV1(true)
			require.Zero(t, c.quotaUsed(node), "a refused transaction takes nothing")

			used, err := c.deliver(node, nil, gas, own)
			require.NoError(t, err)
			require.False(t, c.declared(node, 0))
			require.True(t, c.declared(node, 1))
			require.Equal(t, gas-min(gas, used+used/2), c.quotaUsed(node), "what it asked for and did not need")
		})
	}
}

// With its allowance used up a node pays for the withdrawal.
func TestAWithdrawalWithoutAllowancePays(t *testing.T) {
	c := newV1RenewalChain(t, 1)
	ok, err := c.app.HubKeeper.ChargeProtocolQuota(c.ctx, c.params, challengeQuota, c.worker.addr.String(), c.params.ChallengeQuotaGas)
	require.NoError(t, err)
	require.True(t, ok)
	c.needsFee(c.worker, 400_000, "no allowance", c.withdrawal(c.worker, c.worker, 0))
	c.pay(c.worker, 400_000, c.withdrawal(c.worker, c.worker, 0))
	require.False(t, c.declared(c.worker, 0))
}

// One declaration, which has a fee, gives one withdrawal without a fee. Neither a repeated
// withdrawal nor a renewal gives another one.
func TestAWithdrawnModelComesBackOnlyForAFee(t *testing.T) {
	const gas = uint64(400_000)
	c := newV1RenewalChain(t, 2)
	node, own := c.worker, c.withdrawal(c.worker, c.worker, 0)
	declare := &hubtypes.MsgDeclareModelSupport{OperatorAddress: node.addr.String(), ModelId: c.models[0], InferenceCapability: true, VerificationCapability: true}
	all := c.models
	for round := range 3 {
		withdrawn, err := c.deliver(node, nil, gas, own)
		require.NoError(t, err)
		taken := c.quotaUsed(node)
		c.needsFee(node, gas, "a second withdrawal", own)

		// A renewal of this model alone has nothing to extend. One of both extends the
		// other, once in the epoch, and does not bring this one back.
		c.models = all[:1]
		c.needsFee(node, gas, "a renewal of the withdrawn model", c.message(node, node))
		c.models = all
		renewal := c.message(node, node)
		renewed, err := c.deliver(node, nil, gas, renewal)
		require.NoError(t, err)
		require.False(t, c.declared(node, 0))
		c.needsFee(node, gas, "a second renewal", renewal)
		c.needsFee(node, gas, "a withdrawal after the renewal", own)
		require.LessOrEqual(t, c.quotaUsed(node), taken+gas)

		c.needsFee(node, gas, "a declaration", declare)
		declared := c.pay(node, gas, declare)
		require.True(t, c.declared(node, 0))
		c.needsFee(node, gas, "a renewal in the same epoch", c.message(node, node))
		t.Logf("round %d: %d gas without a fee for the withdrawal and %d for the renewal, %d paid for the declaration", round, withdrawn, renewed, declared)
		c.nextEpoch()
	}
}

// Withdrawals leave the allowance to challenges and claims, also when a node withdraws all its
// models and asks for the most gas each time.
func TestWithdrawalsLeaveTheAllowanceToChallenges(t *testing.T) {
	c := newV1RenewalChain(t, 64)
	most := uint64(0)
	for i := range c.models {
		own, now := c.withdrawal(c.worker, c.worker, i), c.ctx
		c.ctx, _ = now.CacheContext()
		used, err := c.deliver(c.worker, nil, maxFreeWithdrawalGas, own)
		require.NoError(t, err)
		c.ctx = now
		gas := used*13/10 + 20_000
		require.LessOrEqual(t, gas, uint64(maxFreeWithdrawalGas))
		_, err = c.deliver(c.worker, nil, gas, own)
		require.NoError(t, err)
		most = max(most, used)
	}
	t.Logf("64 withdrawals: at most %d gas used; %d taken from the allowance", most, c.quotaUsed(c.worker))
	require.Zero(t, c.quotaUsed(c.worker))
	c.spendTheLargest(c.worker)
}

// While the policy is off, the older list lets a withdrawal into the mempool.
func TestWithdrawalWhileThePolicyIsOff(t *testing.T) {
	c := newV1RenewalChain(t, 1)
	require.NoError(t, c.app.HubKeeper.TxPolicyRecord.Set(c.ctx, hubtypes.TxPolicyState{Version: 2}))
	price := sdk.NewDecCoins(sdk.NewDecCoinFromDec(c.app.HubKeeper.GetHubParams(c.ctx).BusinessDenom, sdkmath.LegacyMustNewDecFromStr("0.005")))
	for _, node := range []feeExemptKey{c.worker, c.checker} {
		own := c.withdrawal(node, node, 0)
		require.NoError(t, c.admit(c.mempool().WithMinGasPrices(price), node, nil, 400_000, own))
		_, err := c.deliver(node, nil, 400_000, own)
		require.NoError(t, err)
		require.ErrorIs(t, c.admit(c.mempool().WithMinGasPrices(price), node, nil, 400_000, own), sdkerrors.ErrInsufficientFee)
	}
}
