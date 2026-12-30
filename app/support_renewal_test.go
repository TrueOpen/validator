package app

import (
	"bytes"
	"fmt"
	"slices"
	"testing"

	sdkmath "cosmossdk.io/math"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	"github.com/stretchr/testify/require"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	tasktypes "github.com/TrueOpen/node/x/task/types"
)

// renewalChain has a Worker and a Checker that support the same models and own nothing but
// their bonds.
type renewalChain struct {
	t                                  *testing.T
	app                                *App
	ctx                                sdk.Context
	checker, worker, stranger, gateway feeExemptKey
	models                             [][]byte
	params                             hubtypes.TxPolicyParamsV1
}

func newRenewalChain(t *testing.T, models int) *renewalChain {
	c := &renewalChain{t: t, checker: newFeeExemptKey(0x51), worker: newFeeExemptKey(0x52), stranger: newFeeExemptKey(0x53), gateway: newFeeExemptKey(0x54), params: hubtypes.RecommendedTxPolicyParams()}
	c.app = feeExemptApp(t, c.checker, c.worker, c.stranger, c.gateway)
	c.ctx = c.app.NewContextLegacy(true, cmtproto.Header{Height: c.app.LastBlockHeight() + 1, ChainID: SimAppChainID}).WithIsCheckTx(false).WithExecMode(sdk.ExecModeFinalize)
	seedFeeExemptBuilder(t, c.app, c.ctx, c.gateway)
	hub, height := c.app.HubKeeper, uint64(c.ctx.BlockHeight())
	proposer := bytes.Repeat([]byte{0x41}, 20)
	for i := range models {
		repo := fmt.Sprintf("trueopen/renewal-%d", i)
		id, err := hubtypes.DeriveModelIDV1(c.ctx.ChainID(), "HUGGINGFACE", repo, proposer)
		require.NoError(t, err)
		profile := appTestModelProfileProjection(id, 1)
		profile.Source.RepoId, profile.Source.SourceUri = repo, "hf://"+repo+"@"+profile.Source.Revision
		digest, _, err := hubtypes.ModelRegistrationDigest(c.ctx.ChainID(), sdk.AccAddress(proposer).String(), profile)
		require.NoError(t, err)
		_, _, _, _, err = hub.RegisterModelProfileState(c.ctx, sdk.AccAddress(proposer).String(), profile, digest, appTestServiceBondMinInitial, hubtypes.ModelRegistrationFeeMinMicroUSDC, height)
		require.NoError(t, err)
		c.models = append(c.models, id)

		_, err = hub.DeclareModelSupport(c.ctx, c.checker.addr.String(), id, false, false, true, height)
		require.NoError(t, err)
		_, err = hub.DeclareModelSupport(c.ctx, c.worker.addr.String(), id, true, true, false, height)
		require.NoError(t, err)
		support, err := hub.GetModelSupportState(c.ctx, c.worker.addr.String(), id)
		require.NoError(t, err)
		support.ActivationKind, support.FirstActivationDuty = hubtypes.ModelSupportActivationVerifierAssignedValid, shared.DutyVerifier
		support.FirstSupportTaskId, support.FirstSupportProfileVersion = bytes.Repeat([]byte{7}, 32), 1
		require.NoError(t, support.Validate())
		require.NoError(t, hub.ModelSupport.Set(c.ctx, hubtypes.NewModelSupportKey(c.worker.addr.String(), id), support))
	}
	slices.SortFunc(c.models, bytes.Compare)
	for _, key := range []feeExemptKey{c.checker, c.worker} {
		require.NoError(t, c.app.BankKeeper.SendCoins(c.ctx, key.addr, c.stranger.addr, c.app.BankKeeper.GetAllBalances(c.ctx, key.addr)))
	}
	require.NoError(t, hub.TxPolicyRecord.Set(c.ctx, hubtypes.TxPolicyState{Version: 1, Params: c.params}))
	c.nextEpoch()
	return c
}

func (c *renewalChain) epochLength() int64 {
	params, err := c.app.HubKeeper.Params.Get(c.ctx)
	require.NoError(c.t, err)
	return int64(params.Epoch.EpochLengthBlocks)
}

func (c *renewalChain) nextEpoch() {
	c.ctx = c.ctx.WithBlockHeight((c.ctx.BlockHeight()/c.epochLength() + 1) * c.epochLength())
}

func (c *renewalChain) confirmation(node feeExemptKey) hubtypes.ModelSupportConfirmationV1 {
	expiry := uint64(c.ctx.BlockHeight()) + 50
	digest, err := hubtypes.CanonicalDailySupportConfirmationSigningBytesV1(c.ctx.ChainID(), node.addr, uint64(c.ctx.BlockHeight()/c.epochLength()), 1, expiry, c.models)
	require.NoError(c.t, err)
	signature, err := hubtypes.SignSecp256k1DigestForTest(&secp256k1.PrivKey{Key: node.priv.Key}, digest)
	require.NoError(c.t, err)
	return hubtypes.ModelSupportConfirmationV1{OperatorAddress: node.addr.String(), SupportedModels: c.models, ServiceAuthorizationNonce: 1, ExpiryHeight: expiry, ServiceSignature: signature}
}

func (c *renewalChain) message(sender feeExemptKey, nodes ...feeExemptKey) *hubtypes.MsgBatchConfirmModelSupport {
	msg := &hubtypes.MsgBatchConfirmModelSupport{SubmitterAddress: sender.addr.String(), EpochIndex: uint64(c.ctx.BlockHeight() / c.epochLength())}
	for _, node := range nodes {
		msg.Confirmations = append(msg.Confirmations, c.confirmation(node))
	}
	return msg
}

// admit runs the ante handler and keeps nothing.
func (c *renewalChain) admit(ctx sdk.Context, sender feeExemptKey, fee sdk.Coins, gas uint64, msgs ...sdk.Msg) error {
	cacheCtx, _ := ctx.CacheContext()
	_, err := c.app.AnteHandler()(cacheCtx, signFeeExemptTx(c.t, c.app, cacheCtx, sender, fee, gas, msgs...), false)
	return err
}

// deliver runs a transaction as a block does and returns the gas it used.
func (c *renewalChain) deliver(sender feeExemptKey, fee sdk.Coins, gas uint64, msg sdk.Msg) (uint64, error) {
	ctx, write := c.ctx.CacheContext()
	tx := signFeeExemptTx(c.t, c.app, ctx, sender, fee, gas, msg)
	ctx, err := c.app.AnteHandler()(ctx, tx, false)
	if err != nil {
		return 0, err
	}
	if _, err = c.app.MsgServiceRouter().Handler(msg)(ctx, msg); err != nil {
		return 0, err
	}
	if _, err = c.app.postHandler(ctx, tx, false, true); err != nil {
		return 0, err
	}
	write()
	return ctx.GasMeter().GasConsumed(), nil
}

func (c *renewalChain) quotaUsed(node feeExemptKey) uint64 {
	exported, err := c.app.HubKeeper.ExportGenesis(c.ctx)
	require.NoError(c.t, err)
	for _, row := range exported.ProtocolQuotas {
		if row.HolderAddress == node.addr.String() {
			require.Equal(c.t, challengeQuota, row.BucketKind)
			return row.UsedAt(uint64(c.ctx.BlockHeight()), c.params.ChallengeQuotaGas, c.params.ChallengeQuotaRefillBlocks)
		}
	}
	return 0
}

func (c *renewalChain) freshUntil(node feeExemptKey) uint64 {
	support, err := c.app.HubKeeper.GetModelSupportState(c.ctx, node.addr.String(), c.models[0])
	require.NoError(c.t, err)
	return support.SupportFreshUntilEpoch
}

// A Worker and a Checker without money keep their model support fresh, once in an epoch.
func TestANodeWithoutMoneyRenewsItsSupport(t *testing.T) {
	const gas = uint64(500_000)
	for _, name := range []string{"worker", "checker"} {
		t.Run(name, func(t *testing.T) {
			c := newRenewalChain(t, 1)
			node, other := c.worker, c.checker
			if name == "checker" {
				node, other = other, node
			}
			require.True(t, c.app.BankKeeper.GetAllBalances(c.ctx, node.addr).IsZero())
			before := c.freshUntil(node)
			mempool := c.ctx.WithIsCheckTx(true).WithExecMode(sdk.ExecModeCheck)
			own := c.message(node, node)
			require.NoError(t, c.admit(mempool, node, nil, gas, own))

			foreign, both := c.message(node, other), c.message(node, c.worker, c.checker)
			wrongSignature := c.message(node, node)
			wrongSignature.Confirmations[0].ServiceSignature = c.confirmation(other).ServiceSignature
			for _, ctx := range []sdk.Context{mempool, c.ctx} {
				for reason, msgs := range map[string][]sdk.Msg{
					"another node's confirmation": {foreign},
					"its own and another's":       {both},
					"wrong signature":             {wrongSignature},
					"two messages":                {own, own},
				} {
					require.ErrorIs(t, c.admit(ctx, node, nil, gas, msgs...), sdkerrors.ErrInsufficientFee, reason)
				}
				require.ErrorIs(t, c.admit(ctx, node, nil, minFreeClaimGas-1, own), sdkerrors.ErrInsufficientFee)
				require.ErrorIs(t, c.admit(ctx, node, nil, gas+1, own), sdkerrors.ErrInsufficientFee)
				require.ErrorIs(t, c.admit(ctx, c.stranger, nil, gas, c.message(c.stranger, node)), sdkerrors.ErrInsufficientFee, "no node")
			}
			require.Zero(t, c.quotaUsed(node), "a refused transaction takes nothing")

			used, err := c.deliver(node, nil, gas, own)
			require.NoError(t, err)
			require.Greater(t, c.freshUntil(node), before)
			require.Equal(t, gas-(used+used/2), c.quotaUsed(node), "what it asked for and did not need")

			for _, ctx := range []sdk.Context{mempool, c.ctx} {
				require.ErrorIs(t, c.admit(ctx, node, nil, gas, own), sdkerrors.ErrInsufficientFee, "a second time in the epoch")
			}
			c.nextEpoch()
			_, err = c.deliver(node, nil, gas, c.message(node, node))
			require.NoError(t, err)
		})
	}
}

// The gateway still sends the confirmations of many nodes from its own allowance.
func TestAGatewayStillConfirmsForManyNodes(t *testing.T) {
	c := newRenewalChain(t, 1)
	nodes := []feeExemptKey{c.checker, c.worker}
	slices.SortFunc(nodes, func(a, b feeExemptKey) int { return bytes.Compare(a.addr, b.addr) })
	_, err := c.deliver(c.gateway, nil, 2_000_000, c.message(c.gateway, nodes...))
	require.NoError(t, err)
	require.Zero(t, c.quotaUsed(c.worker))
	require.Zero(t, c.quotaUsed(c.checker))
}

// With its allowance used up a node pays for the renewal, and one without money cannot send it.
func TestARenewalWithoutAllowancePays(t *testing.T) {
	const gas = 500_000
	c := newRenewalChain(t, 1)
	worker := c.worker.addr.String()
	ok, err := c.app.HubKeeper.ChargeProtocolQuota(c.ctx, c.params, challengeQuota, worker, c.params.ChallengeQuotaGas)
	require.NoError(t, err)
	require.True(t, ok)
	own := c.message(c.worker, c.worker)
	require.ErrorIs(t, c.admit(c.ctx, c.worker, nil, gas, own), sdkerrors.ErrInsufficientFee)
	fee := sdk.NewCoins(sdk.NewCoin(c.app.HubKeeper.GetHubParams(c.ctx).BusinessDenom, c.params.RequiredFee(gas)))
	require.ErrorIs(t, c.admit(c.ctx, c.worker, fee, gas, own), sdkerrors.ErrInsufficientFunds)
	require.NoError(t, c.app.BankKeeper.SendCoins(c.ctx, c.stranger.addr, c.worker.addr, fee))
	_, err = c.deliver(c.worker, fee, gas, own)
	require.NoError(t, err)
	require.True(t, c.app.BankKeeper.GetAllBalances(c.ctx, c.worker.addr).IsZero(), "the fee was paid")
}

// While the policy is off, the older list lets the same messages into the mempool.
func TestRenewalWhileThePolicyIsOff(t *testing.T) {
	c := newRenewalChain(t, 1)
	require.NoError(t, c.app.HubKeeper.TxPolicyRecord.Set(c.ctx, hubtypes.TxPolicyState{Version: 2}))
	price := sdk.NewDecCoins(sdk.NewDecCoinFromDec(c.app.HubKeeper.GetHubParams(c.ctx).BusinessDenom, sdkmath.LegacyMustNewDecFromStr("0.005")))
	mempool := c.ctx.WithIsCheckTx(true).WithExecMode(sdk.ExecModeCheck).WithMinGasPrices(price)
	for _, node := range []feeExemptKey{c.worker, c.checker} {
		require.NoError(t, c.admit(mempool, node, nil, 500_000, c.message(node, node)))
		require.ErrorIs(t, c.admit(mempool, node, nil, 500_000, c.message(node, c.worker, c.checker)), sdkerrors.ErrInsufficientFee)
		_, err := c.deliver(node, nil, 500_000, c.message(node, node))
		require.NoError(t, err)
		require.ErrorIs(t, c.admit(mempool, node, nil, 500_000, c.message(node, node)), sdkerrors.ErrInsufficientFee)
	}
}

// A renewal with the gas a node requests for it, its simulation and a third, leaves the
// allowance to the challenges and claims, however many models it names: what it needed is returned.
func TestRenewalsLeaveTheAllowanceToChallenges(t *testing.T) {
	for _, models := range []int{1, 8, 64} {
		c := newRenewalChain(t, models)
		own, now := c.message(c.worker, c.worker), c.ctx
		most := maxFreeRenewalGas(own)
		require.ErrorIs(t, c.admit(c.ctx, c.worker, nil, most+1, own), sdkerrors.ErrInsufficientFee)
		c.ctx, _ = now.CacheContext()
		used, err := c.deliver(c.worker, nil, min(most, c.params.MaxChallengeTxGas), own)
		require.NoError(t, err)
		c.ctx = now
		gas := used*13/10 + 20_000
		require.LessOrEqual(t, gas, most)
		require.NoError(t, c.admit(c.ctx, c.worker, nil, gas, own))
		_, err = c.deliver(c.worker, nil, gas, own)
		require.NoError(t, err)
		t.Logf("%d models: %d gas used, %d requested, %d at most; %d of %d taken from the allowance",
			models, used, gas, most, c.quotaUsed(c.worker), c.params.ChallengeQuotaGas)
		require.Zero(t, c.quotaUsed(c.worker))

		skip := &tasktypes.MsgChallengeDispatchSkip{ChallengerAddress: c.worker.addr.String()}
		for range c.params.ChallengeQuotaGas / c.params.MaxChallengeTxGas {
			cacheCtx, write := c.ctx.CacheContext()
			_, err := c.app.AnteHandler()(cacheCtx, signFeeExemptTx(t, c.app, cacheCtx, c.worker, nil, c.params.MaxChallengeTxGas, skip), false)
			require.NoError(t, err)
			write()
		}
	}
}
