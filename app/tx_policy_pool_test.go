package app

import (
	"bytes"
	"context"
	"math/rand"
	"testing"
	"time"

	sdkmath "cosmossdk.io/math"
	abci "github.com/cometbft/cometbft/abci/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	"github.com/cosmos/cosmos-sdk/types/tx/signing"
	authsigning "github.com/cosmos/cosmos-sdk/x/auth/signing"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"

	custodytypes "github.com/TrueOpen/node/x/custody/types"
	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	tasktypes "github.com/TrueOpen/node/x/task/types"
)

type poolState struct {
	members  map[string]bool
	isolated map[string]bool
	accounts map[string]sdk.AccountI
}

func (s poolState) IsRegisteredParticipantOrServiceAddress(_ context.Context, addr sdk.AccAddress) (bool, error) {
	return s.members[string(addr)], nil
}

func (s poolState) IsIsolatedOwnerAccount(_ context.Context, addr sdk.AccAddress) (bool, error) {
	return s.isolated[string(addr)], nil
}

func (s poolState) GetAccount(_ context.Context, addr sdk.AccAddress) sdk.AccountI {
	return s.accounts[string(addr)]
}

func poolFixture(t *testing.T) (*txPolicyPool, poolState, func(height int64, tx string) sdk.Context) {
	t.Helper()
	state := poolState{members: map[string]bool{}, isolated: map[string]bool{}, accounts: map[string]sdk.AccountI{}}
	base := feeExemptApp(t, newFeeExemptKey(1), newFeeExemptKey(2), newFeeExemptKey(3), newFeeExemptKey(4)).NewContextLegacy(true, cmtproto.Header{Height: 1})
	return newTxPolicyPool(state, state, state), state, func(height int64, tx string) sdk.Context {
		return base.WithBlockHeight(height).WithTxBytes([]byte(tx))
	}
}

func poolTx(gas uint64, signers ...string) feeExemptTestTx {
	tx := feeExemptTestTx{gas: gas}
	for _, signer := range signers {
		tx.signers = append(tx.signers, []byte(signer))
	}
	return tx
}

func (s poolState) active(signers ...string) {
	for _, signer := range signers {
		key := newFeeExemptKey(signer[0])
		s.accounts[signer] = authtypes.NewBaseAccount(sdk.AccAddress(signer), key.priv.PubKey(), 1, 1)
	}
}

func TestPoolTakesOnePayingTransactionPerSigner(t *testing.T) {
	pool, state, at := poolFixture(t)
	state.active("a", "b", "c", "g")
	gateway := func(signer sdk.AccAddress) bool { return string(signer) == "g" }
	admit := func(ctx sdk.Context, tx feeExemptTestTx) (func(), error) { return pool.admitPaid(ctx, tx, gateway) }

	_, err := admit(at(10, "1"), poolTx(100, "a", "b"))
	require.NoError(t, err)
	for _, signer := range []string{"a", "b"} {
		_, err = admit(at(10, "2"), poolTx(100, signer))
		require.ErrorIs(t, err, sdkerrors.ErrMempoolIsFull)
	}
	undo, err := admit(at(10, "3"), poolTx(100, "c"))
	require.NoError(t, err)
	undo()
	_, err = admit(at(10, "3"), poolTx(100, "c"))
	require.NoError(t, err, "a refused transaction frees its place")
	for range poolPaidPerGatewaySigner {
		_, err = admit(at(10, "4"), poolTx(100, "g"))
		require.NoError(t, err)
	}
	_, err = admit(at(10, "4"), poolTx(100, "g"))
	require.ErrorIs(t, err, sdkerrors.ErrMempoolIsFull)

	_, err = admit(at(11, "5"), poolTx(100, "a"))
	require.NoError(t, err, "the next block counts anew")
	undo()
	require.Equal(t, 1, pool.paidTxs, "an undo of an older block does nothing")
}

func TestPoolLimitsWhatWaitsUnpaid(t *testing.T) {
	pool, state, at := poolFixture(t)
	none := func(sdk.AccAddress) bool { return false }
	state.active("a", "b", "g")
	pool.startBlock(10)
	pool.paidGas = poolPaidGas - 100
	_, err := pool.admitPaid(at(10, "1"), poolTx(101, "a"), none)
	require.ErrorIs(t, err, sdkerrors.ErrMempoolIsFull)
	_, err = pool.admitPaid(at(10, "1"), poolTx(101, "g"), func(sdk.AccAddress) bool { return true })
	require.NoError(t, err, "a gateway does not queue behind others")
	_, err = pool.admitPaid(at(10, "1"), poolTx(100, "a"), none)
	require.NoError(t, err)
	pool.reset(10)
	pool.paidTxs = poolPaidTxs
	_, err = pool.admitPaid(at(10, "1"), poolTx(1, "b"), none)
	require.ErrorIs(t, err, sdkerrors.ErrMempoolIsFull)
	pool.reset(10)
	pool.paidBytes = poolPaidBytes
	_, err = pool.admitPaid(at(10, "1"), poolTx(1, "b"), none)
	require.ErrorIs(t, err, sdkerrors.ErrMempoolIsFull)
}

func TestPoolLimitsAccountsWhoseBalanceCanVanish(t *testing.T) {
	pool, state, at := poolFixture(t)
	none := func(sdk.AccAddress) bool { return false }
	state.active("i")
	state.isolated["i"] = true
	state.accounts["n"] = authtypes.NewBaseAccount(sdk.AccAddress("n"), nil, 1, 0)
	for _, signer := range []string{"i", "n", "unknown"} {
		_, err := pool.admitPaid(at(10, signer), poolTx(poolNewSignerGas+1, signer), none)
		require.ErrorIs(t, err, sdkerrors.ErrInvalidGasLimit, signer)
		_, err = pool.admitPaid(at(10, signer), poolTx(poolNewSignerGas, signer), none)
		require.NoError(t, err, signer)
	}
}

func TestPoolPausesAPayerThatCouldNotPay(t *testing.T) {
	pool, state, at := poolFixture(t)
	state.active("a", "m")
	state.members["m"] = true
	none := func(sdk.AccAddress) bool { return false }
	pool.feeUnpaid(at(11, "forged"), sdk.AccAddress("a"), none)
	require.Empty(t, pool.unpaidPayers, "this node never checked the signature")
	for _, signer := range []string{"a", "m"} {
		_, err := pool.admitPaid(at(10, signer), poolTx(100, signer), none)
		require.NoError(t, err)
		pool.feeUnpaid(at(11, signer), sdk.AccAddress(signer), none)
	}
	require.Len(t, pool.unpaidPayers, 1, "a node of the protocol is exempt")
	for height, refused := range map[int64]bool{11: true, 210: true, 211: false} {
		pool.unpaidPayers["a"] = 11
		_, err := pool.admitPaid(at(height, "again"), poolTx(100, "a"), none)
		require.Equal(t, refused, err != nil, height)
	}
}

func TestPoolRetriesAFailedDutySlowly(t *testing.T) {
	pool, _, at := poolFixture(t)
	for range poolPerDuty {
		_, err := pool.admitDuty(at(10, "1"), "commit")
		require.NoError(t, err)
	}
	_, err := pool.admitDuty(at(10, "1"), "commit")
	require.ErrorIs(t, err, sdkerrors.ErrMempoolIsFull)
	_, err = pool.admitDuty(at(10, "1"), "another")
	require.NoError(t, err)

	pool.dutyStarted(at(11, "1"), "commit")
	pool.dutyStarted(at(11, "2"), "another")
	pool.dutyDone("another")
	_, err = pool.admitDuty(at(11, "1"), "another")
	require.NoError(t, err)
	for height := int64(11); height < 11+poolDutyRetryInterval; height++ {
		_, err = pool.admitDuty(at(height, "1"), "commit")
		require.ErrorIs(t, err, sdkerrors.ErrMempoolIsFull, height)
	}
	_, err = pool.admitDuty(at(11+poolDutyRetryInterval, "1"), "commit")
	require.NoError(t, err)
	pool.dutyStarted(at(30, "1"), "commit")
	_, err = pool.admitDuty(at(29, "1"), "commit")
	require.NoError(t, err, "that block is not final yet")
}

func TestPoolLimitsAllowanceHolders(t *testing.T) {
	pool, _, at := poolFixture(t)
	for kind, limit := range map[hubtypes.ProtocolQuotaBucketKind]int{gatewayQuota: poolPerGateway, challengeQuota: poolPerChallenger, custodyQuota: poolPerCustodyMember} {
		for range limit {
			_, err := pool.admitQuota(at(10, "1"), kind, "a", 1)
			require.NoError(t, err)
		}
		_, err := pool.admitQuota(at(10, "1"), kind, "a", 1)
		require.ErrorIs(t, err, sdkerrors.ErrMempoolIsFull)
	}
	undo, err := pool.admitQuota(at(11, "1"), challengeQuota, "b", poolChallengeGas)
	require.NoError(t, err)
	_, err = pool.admitQuota(at(11, "1"), challengeQuota, "c", 1)
	require.ErrorIs(t, err, sdkerrors.ErrMempoolIsFull)
	undo()
	_, err = pool.admitQuota(at(11, "1"), challengeQuota, "c", 1)
	require.NoError(t, err)
}

func TestPoolKeepsAPlaceForUrgentCustodyOperations(t *testing.T) {
	pool, _, at := poolFixture(t)
	for _, member := range []string{"a", "b"} {
		for range poolPerCustodyMember {
			_, err := pool.admitQuota(at(10, "1"), custodyQuota, member, 10_000_000)
			require.NoError(t, err)
		}
	}
	_, err := pool.admitQuota(at(10, "1"), custodyQuota, "c", 1)
	require.ErrorIs(t, err, sdkerrors.ErrMempoolIsFull)

	account := urgentOperation{custodyID: 1, threshold: 2}
	undo, err := pool.admitUrgent(at(10, "1"), account, "urgent-a")
	require.NoError(t, err)
	_, err = pool.admitUrgent(at(10, "1"), account, "urgent-a")
	require.ErrorIs(t, err, sdkerrors.ErrMempoolIsFull, "one per member")
	_, err = pool.admitUrgent(at(10, "1"), account, "urgent-b")
	require.NoError(t, err)
	_, err = pool.admitUrgent(at(10, "1"), account, "urgent-c")
	require.ErrorIs(t, err, sdkerrors.ErrMempoolIsFull, "as many as must agree")
	undo()
	_, err = pool.admitUrgent(at(10, "1"), account, "urgent-c")
	require.NoError(t, err)
	_, err = pool.admitUrgent(at(10, "1"), urgentOperation{custodyID: 2, threshold: 2}, "urgent-d")
	require.NoError(t, err, "another account")
}

// signPolicyTx is signFeeExemptTx for several signers and a timeout height.
func signPolicyTx(t *testing.T, application *App, ctx sdk.Context, keys []feeExemptKey, fee sdk.Coins, gas, timeout uint64, msgs ...sdk.Msg) []byte {
	t.Helper()
	builder := application.TxConfig().NewTxBuilder()
	require.NoError(t, builder.SetMsgs(msgs...))
	builder.SetFeeAmount(fee)
	builder.SetGasLimit(gas)
	builder.SetTimeoutHeight(timeout)
	signatures := make([]signing.SignatureV2, len(keys))
	for i, key := range keys {
		signatures[i] = signing.SignatureV2{PubKey: key.priv.PubKey(), Data: &signing.SingleSignatureData{SignMode: signing.SignMode_SIGN_MODE_DIRECT}, Sequence: application.AuthKeeper.GetAccount(ctx, key.addr).GetSequence()}
	}
	require.NoError(t, builder.SetSignatures(signatures...))
	signed := make([]signing.SignatureV2, len(keys))
	for i, key := range keys {
		account := application.AuthKeeper.GetAccount(ctx, key.addr)
		signBytes, err := authsigning.GetSignBytesAdapter(ctx, application.TxConfig().SignModeHandler(), signing.SignMode_SIGN_MODE_DIRECT,
			authsigning.SignerData{Address: key.addr.String(), ChainID: SimAppChainID, AccountNumber: account.GetAccountNumber(), Sequence: account.GetSequence(), PubKey: key.priv.PubKey()}, builder.GetTx())
		require.NoError(t, err)
		sig, err := key.priv.Sign(signBytes)
		require.NoError(t, err)
		signed[i] = signing.SignatureV2{PubKey: key.priv.PubKey(), Data: &signing.SingleSignatureData{SignMode: signing.SignMode_SIGN_MODE_DIRECT, Signature: sig[:64]}, Sequence: account.GetSequence()}
	}
	require.NoError(t, builder.SetSignatures(signed...))
	raw, err := application.TxConfig().TxEncoder()(builder.GetTx())
	require.NoError(t, err)
	return raw
}

// paidOrFree reports whether a transaction in a block paid or was let through:
// one that fails in the ante handler leaves no events.
func paidOrFree(result *abci.ExecTxResult) bool { return result.Code == 0 || len(result.Events) != 0 }

// TestPoolAdmitsNothingThatFailsUnpaid mixes the transactions of a few accounts at random,
// puts what one node's mempool took into the next block, and expects each of them to pay or
// to be free. The order in the block is random, except that a mempool hands out the
// transactions of one signer in the order it took them. Without the mempool limits the same mix fails.
func TestPoolAdmitsNothingThatFailsUnpaid(t *testing.T) {
	require.Empty(t, unpaidInBlocks(t, true))
	require.NotEmpty(t, unpaidInBlocks(t, false), "the mix must be able to fail")
}

type pooledTx struct {
	raw     []byte
	signers []feeExemptKey
}

// anyOrder picks at random among the transactions that no earlier one of the
// same signer waits before.
func anyOrder(random *rand.Rand, txs []pooledTx) [][]byte {
	var ordered [][]byte
	for len(txs) > 0 {
		var ready []int
		waiting := map[string]bool{}
		for i, tx := range txs {
			free := true
			for _, signer := range tx.signers {
				free = free && !waiting[string(signer.addr)]
				waiting[string(signer.addr)] = true
			}
			if free {
				ready = append(ready, i)
			}
		}
		next := ready[random.Intn(len(ready))]
		ordered = append(ordered, txs[next].raw)
		txs = append(txs[:next:next], txs[next+1:]...)
	}
	return ordered
}

func unpaidInBlocks(t *testing.T, limits bool) []string {
	t.Helper()
	keys := []feeExemptKey{newFeeExemptKey(0x51), newFeeExemptKey(0x52), newFeeExemptKey(0x53), newFeeExemptKey(0x54)}
	application := feeExemptApp(t, keys[0], keys[1], keys[2], keys[3])
	random := rand.New(rand.NewSource(7))
	if !limits {
		application.txPolicy.pool = nil
	}
	commit := func(txs [][]byte) []*abci.ExecTxResult {
		height := application.LastBlockHeight() + 1
		response, err := application.FinalizeBlock(&abci.RequestFinalizeBlock{Height: height, Hash: testFinalizeBlockHash(height), Txs: txs})
		require.NoError(t, err)
		_, err = application.Commit()
		require.NoError(t, err)
		return response.TxResults
	}
	// Written straight to the store; the next commit makes it the state of CheckTx.
	state := application.NewUncachedContext(false, cmtproto.Header{Height: application.LastBlockHeight() + 1, ChainID: SimAppChainID})
	require.NoError(t, application.HubKeeper.TxPolicyRecord.Set(state, hubtypes.TxPolicyState{Version: 1, Params: hubtypes.RecommendedTestnetTxPolicyParams()}))
	commit(nil)

	var unpaid []string
	admitted := 0
	for round := 0; round < 40; round++ {
		check := application.NewContextLegacy(true, cmtproto.Header{Height: application.LastBlockHeight(), ChainID: SimAppChainID})
		policy, err := application.HubKeeper.TxPolicy(check)
		require.NoError(t, err)
		require.True(t, policy.Params.Enabled())
		denom := application.HubKeeper.GetHubParams(check).BusinessDenom
		var block []pooledTx
		for range 12 {
			from, to := keys[random.Intn(len(keys))], keys[random.Intn(len(keys))]
			gas := uint64(200_000 + random.Intn(200_000))
			fee := policy.Params.RequiredFee(gas)
			balance := application.BankKeeper.GetBalance(check, from.addr, denom).Amount
			amount := sdkmath.NewInt(int64(1 + random.Intn(1_000)))
			if random.Intn(2) == 0 && balance.GT(fee) {
				amount = balance.Sub(fee) // leaves nothing for a second fee
			}
			if !amount.IsPositive() {
				continue
			}
			timeout := []uint64{0, uint64(check.BlockHeight()), uint64(check.BlockHeight()) + 1}[random.Intn(3)]
			signers, msgs := []feeExemptKey{from}, []sdk.Msg{&banktypes.MsgSend{FromAddress: from.addr.String(), ToAddress: to.addr.String(), Amount: sdk.NewCoins(sdk.NewCoin(denom, amount))}}
			paid := sdk.NewCoins(sdk.NewCoin(denom, fee))
			switch random.Intn(5) {
			case 0:
				if !to.addr.Equals(from.addr) {
					signers = append(signers, to)
					msgs = append(msgs, &banktypes.MsgSend{FromAddress: to.addr.String(), ToAddress: from.addr.String(), Amount: sdk.NewCoins(sdk.NewInt64Coin(denom, 1))})
				}
			case 1:
				paid, msgs = nil, []sdk.Msg{&tasktypes.MsgChallengeDispatchSkip{ChallengerAddress: from.addr.String(), TaskId: make([]byte, 32)}}
			}
			raw := signPolicyTx(t, application, check, signers, paid, gas, timeout, msgs...)
			response, err := application.CheckTx(&abci.RequestCheckTx{Tx: raw, Type: abci.CheckTxType_New})
			require.NoError(t, err)
			if response.Code == 0 {
				block = append(block, pooledTx{raw: raw, signers: signers})
			}
		}
		admitted += len(block)
		for _, result := range commit(anyOrder(random, block)) {
			if !paidOrFree(result) {
				unpaid = append(unpaid, result.Log)
			}
		}
	}
	require.Greater(t, admitted, 60)
	return unpaid
}

// On a chain with real value, whose transaction policy is on, members who own
// nothing stop a hot key and hold a penalty while other members keep all places for
// the custody messages that can wait taken, and with their own allowance used up.
func TestUrgentCustodyOperationsPassUnderTheTxPolicy(t *testing.T) {
	var members []feeExemptKey
	for seed := range byte(5) {
		members = append(members, newFeeExemptKey(0x61+seed))
	}
	app := newMainnetTestApp(t, members)
	at := func(height int64) sdk.Context {
		return app.NewContextLegacy(false, cmtproto.Header{Height: height, ChainID: mainnetTestChainID, Time: time.Unix(1_800_000_000+height, 0)}).
			WithExecMode(sdk.ExecModeFinalize)
	}
	policy, err := app.HubKeeper.TxPolicy(at(1))
	require.NoError(t, err)
	require.True(t, policy.Params.Enabled())
	most := policy.Params.MaxCustodyTxGas
	taskParams, err := app.TaskKeeper.Params.Get(at(1))
	require.NoError(t, err)
	reviewer, err := app.CustodyKeeper.CustodyByAddress.Get(at(1), sdk.MustAccAddressFromBech32(taskParams.Verification.CheatReviewAuthority))
	require.NoError(t, err)
	require.NoError(t, app.TaskKeeper.V1C2.PendingEffect.Set(at(1), 5, tasktypes.PendingCheatEffectState{EffectId: 5, Worker: members[0].addr.String()}))
	const hot = uint64(2)
	custody, err := app.CustodyKeeper.Custodies.Get(at(1), hot)
	require.NoError(t, err)
	custody.Limits.HotOperatorAddress, custody.Limits.HotDailyLimit = sdk.AccAddress(bytes.Repeat([]byte{0xf0}, 20)).String(), shared.NewAmount(1)
	require.NoError(t, app.CustodyKeeper.Custodies.Set(at(1), hot, custody))
	for _, member := range members[:3] {
		for range policy.Params.CustodyQuotaGas / most {
			charged, err := app.HubKeeper.ChargeProtocolQuota(at(1), policy.Params, custodyQuota, member.addr.String(), most)
			require.NoError(t, err)
			require.True(t, charged)
		}
	}

	height := int64(1)
	// send puts msg into the mempool and then into a block.
	send := func(member feeExemptKey, msg sdk.Msg) {
		t.Helper()
		height++
		ctx := at(height)
		require.True(t, app.BankKeeper.GetAllBalances(ctx, member.addr).IsZero())
		check, _ := ctx.CacheContext()
		check = check.WithIsCheckTx(true).WithExecMode(sdk.ExecModeCheck)
		enter := func(member feeExemptKey, msg sdk.Msg) error {
			_, err := app.AnteHandler()(check, signFeeExemptTx(t, app, check, member, nil, most, msg), false)
			return err
		}
		wait := func(member feeExemptKey) sdk.Msg {
			return &custodytypes.MsgCustodyTransfer{MemberAddress: member.addr.String(), CustodyId: hot, RecipientAddress: member.addr.String(), Amount: shared.NewAmount(1)}
		}
		taken := uint64(0)
		for _, other := range members[3:] {
			for range poolPerCustodyMember {
				require.NoError(t, enter(other, wait(other)))
				taken += most
			}
		}
		require.Equal(t, uint64(poolCustodyGas), taken)
		require.ErrorIs(t, enter(member, wait(member)), sdkerrors.ErrInsufficientFee, "its allowance is used up")

		require.NoError(t, enter(member, msg))
		tx := signFeeExemptTx(t, app, ctx, member, nil, most, msg)
		after, err := app.AnteHandler()(ctx, tx, false)
		require.NoError(t, err)
		_, err = app.MsgServiceRouter().Handler(msg)(after, msg)
		require.NoError(t, err)
	}
	decide := func(proposalID, custodyID uint64, propose sdk.Msg) {
		t.Helper()
		send(members[0], propose)
		for _, member := range members[1:3] {
			proposal, err := app.CustodyKeeper.Proposals.Get(at(height), proposalID)
			require.NoError(t, err)
			require.Equal(t, custodytypes.CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_OPEN, proposal.Status)
			send(member, &custodytypes.MsgCustodyApprove{MemberAddress: member.addr.String(), ProposalId: proposalID, CustodyId: custodyID, ActionHash: proposal.ActionHash})
		}
	}

	decide(1, hot, &custodytypes.MsgCustodySetLimits{
		MemberAddress: members[0].addr.String(), CustodyId: hot, DailyLimit: custody.Limits.DailyLimit, DelaySeconds: custody.Limits.DelaySeconds,
		ProposalLifetimeSeconds: custody.Limits.ProposalLifetimeSeconds, HotDailyLimit: custody.Limits.HotDailyLimit,
	})
	custody, err = app.CustodyKeeper.Custodies.Get(at(height), hot)
	require.NoError(t, err)
	require.Empty(t, custody.Limits.HotOperatorAddress)

	decide(2, reviewer, &custodytypes.MsgCustodyReviewPenalties{
		MemberAddress: members[0].addr.String(), CustodyId: reviewer, PenaltyKind: custodytypes.CustodyPenaltyKind_CUSTODY_PENALTY_KIND_CHEAT_EFFECT,
		Decision: custodytypes.CustodyPenaltyDecision_CUSTODY_PENALTY_DECISION_HOLD, PenaltyIds: []uint64{5}, Reason: "checker release",
	})
	effect, err := app.TaskKeeper.V1C2.PendingEffect.Get(at(height), 5)
	require.NoError(t, err)
	require.True(t, effect.ManualHold)
}
