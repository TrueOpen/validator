package app

import (
	"testing"

	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	"github.com/stretchr/testify/require"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
)

// suspend suspends the Checker for 100 blocks.
func (c *renewalChain) suspend() {
	require.NoError(c.t, c.app.HubKeeper.SuspendV1Verifier(c.ctx, c.checker.addr.String(), uint64(c.ctx.BlockHeight())+100))
}

func (c *renewalChain) skip(blocks int64) {
	c.ctx = c.ctx.WithBlockHeight(c.ctx.BlockHeight() + blocks)
}

func reactivation(node feeExemptKey) *hubtypes.MsgReactivateVerifier {
	return &hubtypes.MsgReactivateVerifier{OperatorAddress: node.addr.String()}
}

// A Checker without money returns once after each suspension that ran out. Before that, without
// a suspension and a second time it needs a fee.
func TestACheckerWithoutMoneyReturnsAfterASuspension(t *testing.T) {
	const gas = uint64(200_000)
	c := newV1RenewalChain(t, 1)
	node, own := c.checker, reactivation(c.checker)
	require.True(t, c.app.BankKeeper.GetAllBalances(c.ctx, node.addr).IsZero())
	c.needsFee(node, gas, "not suspended", own)
	for round := range 3 {
		c.suspend()
		c.needsFee(node, gas, "suspended", own)
		c.skip(98)
		c.needsFee(node, gas, "two blocks early", own)
		c.skip(2)
		require.NoError(t, c.admit(c.mempool(), node, nil, gas, own))
		c.needsFee(node, gas, "two messages", own, own)
		c.needsFee(node, gas, "with a withdrawal", own, c.withdrawal(node, node, 0))
		c.needsFee(node, minFreeClaimGas-1, "too little gas", own)
		c.needsFee(node, maxFreeReactivationGas+1, "too much gas", own)
		c.setV1(false)
		c.needsFee(node, gas, "the chain refuses it", own)
		c.setV1(true)

		before := c.quotaUsed(node)
		used, err := c.deliver(node, nil, gas, own)
		require.NoError(t, err)
		bond, err := c.app.HubKeeper.ReadServiceBondValue(c.ctx, hubtypes.NewServiceBondKey(node.addr.String()))
		require.NoError(t, err)
		require.False(t, bond.VerifierAutoSuspended)
		require.Equal(t, before+gas-min(gas, used+used/2), c.quotaUsed(node), "what it asked for and did not need")
		c.needsFee(node, gas, "a second time", own)
		t.Logf("round %d: %d gas used", round, used)
	}
	c.needsFee(c.stranger, gas, "no node", reactivation(c.stranger))
}

// With its allowance used up a Checker pays for its return.
func TestAReactivationWithoutAllowancePays(t *testing.T) {
	c := newV1RenewalChain(t, 1)
	c.suspend()
	c.skip(100)
	ok, err := c.app.HubKeeper.ChargeProtocolQuota(c.ctx, c.params, challengeQuota, c.checker.addr.String(), c.params.ChallengeQuotaGas)
	require.NoError(t, err)
	require.True(t, ok)
	c.needsFee(c.checker, 200_000, "no allowance", reactivation(c.checker))
	c.pay(c.checker, 200_000, reactivation(c.checker))
}

// A withdrawal, a return and a renewal, each with the most gas it may ask for, still leave three
// of the largest challenges and a claim.
func TestNodeUpkeepLeavesTheAllowanceToChallenges(t *testing.T) {
	for _, models := range []int{2, 64} {
		c := newV1RenewalChain(t, models)
		c.suspend()
		c.skip(100)
		renewal := c.message(c.checker, c.checker)
		for _, step := range []struct {
			gas uint64
			msg sdk.Msg
		}{
			{maxFreeWithdrawalGas, c.withdrawal(c.checker, c.checker, 0)},
			{maxFreeReactivationGas, reactivation(c.checker)},
			{min(maxFreeRenewalGas(renewal), c.params.MaxChallengeTxGas), renewal},
		} {
			_, err := c.deliver(c.checker, nil, step.gas, step.msg)
			require.NoError(t, err)
		}
		t.Logf("%d models: %d of %d taken from the allowance", models, c.quotaUsed(c.checker), c.params.ChallengeQuotaGas)
		c.spendTheLargest(c.checker)
	}
}

// The older list, for a chain with the policy off, goes by service addresses. The operator signs
// a reactivation, so it is not in that list and has a fee there.
func TestReactivationWhileThePolicyIsOffPays(t *testing.T) {
	c := newV1RenewalChain(t, 1)
	c.suspend()
	c.skip(100)
	require.NoError(t, c.app.HubKeeper.TxPolicyRecord.Set(c.ctx, hubtypes.TxPolicyState{Version: 2}))
	price := sdk.NewDecCoins(sdk.NewDecCoinFromDec(c.app.HubKeeper.GetHubParams(c.ctx).BusinessDenom, sdkmath.LegacyMustNewDecFromStr("0.005")))
	require.ErrorIs(t, c.admit(c.mempool().WithMinGasPrices(price), c.checker, nil, 200_000, reactivation(c.checker)), sdkerrors.ErrInsufficientFee)
}
