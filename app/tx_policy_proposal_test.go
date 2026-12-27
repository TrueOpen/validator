package app

import (
	"context"
	"crypto/sha256"
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"

	sdkmath "cosmossdk.io/math"
	abci "github.com/cometbft/cometbft/abci/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	cmttypes "github.com/cometbft/cometbft/types"
	"github.com/cosmos/cosmos-sdk/baseapp"
	addresscodec "github.com/cosmos/cosmos-sdk/codec/address"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	tasktypes "github.com/TrueOpen/node/x/task/types"
)

// openDuties are the signers that owe the chain a verify commit.
type openDuties struct {
	txPolicyTask
	owed map[string]bool
}

func (o openDuties) OpenDuty(_ context.Context, msg sdk.Msg) (string, bool) {
	commit, ok := msg.(*tasktypes.MsgSubmitVerifyCommit)
	return "commit", ok && o.owed[commit.SubmitterAddress]
}

type policyHub struct {
	txPolicyHub
	params hubtypes.TxPolicyParamsV1
}

func (h policyHub) TxPolicy(context.Context) (hubtypes.TxPolicyState, error) {
	return hubtypes.TxPolicyState{Version: 1, Params: h.params}, nil
}

// proposalFixture builds proposals at height 11 for blocks of 1,000 gas. A
// transaction is named by its bytes and signed by one account, whose sequence is 5.
type proposalFixture struct {
	t         *testing.T
	pool      *txPolicyPool
	accounts  map[string]sdk.AccountI
	decorator *txPolicyDecorator
	duties    openDuties
	ctx       sdk.Context
	gas       map[string]uint64
	limit     uint64
	req       [][]byte
}

func newProposalFixture(t *testing.T) *proposalFixture {
	pool, state, at := poolFixture(t)
	pool.startBlock(10)
	f := &proposalFixture{t: t, pool: pool, accounts: state.accounts, duties: openDuties{owed: map[string]bool{}}, gas: map[string]uint64{}, limit: 1_000}
	f.ctx = at(11, "").WithIsCheckTx(false).WithConsensusParams(cmtproto.ConsensusParams{Block: &cmtproto.BlockParams{MaxGas: 1_000, MaxBytes: 1 << 20}})
	f.decorator = &txPolicyDecorator{hub: policyHub{params: hubtypes.RecommendedTestnetTxPolicyParams()}, task: f.duties, pool: pool,
		codec: addresscodec.NewBech32Codec(sdk.GetConfig().GetBech32AccountAddrPrefix())}
	return f
}

// waits puts a transaction into the pool, as CheckTx saw it last at a height.
func (f *proposalFixture) waits(name string, class txClass, gas uint64, signer string, sequence uint64, checked int64) *waitingTx {
	tx := zeroFeeTx([]byte(signer), gas, &banktypes.MsgSend{})
	if class == nodeDutyTx {
		address, err := f.decorator.codec.BytesToString([]byte(signer))
		require.NoError(f.t, err)
		tx = zeroFeeTx([]byte(signer), gas, &tasktypes.MsgSubmitVerifyCommit{SubmitterAddress: address})
	}
	w := newWaitingTx(tx, []byte(name), class)
	w.signers, w.checked = []txSigner{{address: signer, sequence: sequence}}, checked
	f.pool.arrivals++
	w.arrival = f.pool.arrivals
	f.pool.waiting[sha256.Sum256(w.bytes)] = w
	f.gas[name] = gas
	if f.accounts[signer] == nil {
		f.accounts[signer] = authtypes.NewBaseAccount(sdk.AccAddress(signer), nil, 1, 5)
	}
	return w
}

// arrived is waits for a transaction CometBFT also gives to the proposer.
func (f *proposalFixture) arrived(name string, class txClass, gas uint64, signer string, sequence uint64) {
	f.waits(name, class, gas, signer, sequence, 10)
	f.req = append(f.req, []byte(name))
}

func (f *proposalFixture) propose(maxBytes int64) []string {
	f.t.Helper()
	decode := func(bytes []byte) (sdk.Tx, error) {
		if _, ok := f.gas[string(bytes)]; !ok {
			return nil, fmt.Errorf("not a transaction")
		}
		return zeroFeeTx([]byte("not checked"), f.gas[string(bytes)], &banktypes.MsgSend{}), nil
	}
	txs, ok := f.decorator.protocolFirst(f.ctx, &abci.RequestPrepareProposal{Height: 11, MaxTxBytes: maxBytes, Txs: f.req}, decode)
	require.True(f.t, ok)
	var names []string
	var gas uint64
	var size int64
	for _, tx := range txs {
		require.NotContains(f.t, names, string(tx), "twice")
		names = append(names, string(tx))
		gas += f.gas[string(tx)]
		size += cmttypes.ComputeProtoSizeForTxs([]cmttypes.Tx{tx})
	}
	require.LessOrEqual(f.t, gas, f.limit)
	require.LessOrEqual(f.t, size, maxBytes)
	return names
}

func TestProposalTakesProtocolMessagesFirst(t *testing.T) {
	f := newProposalFixture(t)
	f.arrived("send 1", ordinaryTx, 100, "a", 5)
	f.arrived("quota", gatewayTx, 100, "g", 5)
	f.arrived("answer", gatewayAnswerTx, 100, "h", 5)
	f.arrived("urgent", urgentCustodyTx, 100, "m", 5)
	f.arrived("duty 1", nodeDutyTx, 100, "v", 5)
	f.arrived("send 2", ordinaryTx, 100, "b", 5)
	f.waits("duty 2", nodeDutyTx, 100, "w", 5, 10) // too far back for CometBFT to give it
	f.gas["unchecked"] = 100
	f.req = append(f.req, []byte("unchecked"), []byte("garbage"))
	require.Equal(t, []string{"duty 1", "duty 2", "urgent", "answer", "quota", "send 1", "send 2", "unchecked"}, f.propose(1<<20))
}

func TestProposalLeavesAQuarterToOrdinaryTransactions(t *testing.T) {
	f := newProposalFixture(t)
	for i := range 10 {
		f.arrived(fmt.Sprintf("send %d", i), ordinaryTx, 100, fmt.Sprintf("s%d", i), 5)
	}
	for i := range 20 {
		f.waits(fmt.Sprintf("duty %02d", i), nodeDutyTx, 100, fmt.Sprintf("v%d", i), 5, 10)
	}
	count := func(names []string, prefix string) int {
		return len(slices.DeleteFunc(slices.Clone(names), func(name string) bool { return name[:4] != prefix }))
	}
	names := f.propose(1 << 20)
	require.Equal(t, 7, count(names, "duty"))
	require.Equal(t, 3, count(names, "send"))
	require.Equal(t, []string{"duty 00", "duty 01"}, names[:2], "in the order of arrival")

	// Bytes: every one of them takes 9 or 8.
	f.gas = map[string]uint64{}
	for _, w := range f.pool.waiting {
		w.gas, f.gas[string(w.bytes)] = 1, 1
	}
	names = f.propose(100)
	require.Equal(t, 75/9, count(names, "duty"))
	require.Equal(t, 28/8, count(names, "send"))

	// What the ordinary transactions leave free goes to the protocol messages.
	for _, w := range f.pool.waiting {
		w.gas, f.gas[string(w.bytes)] = 100, 100
	}
	f.req = f.req[:1]
	names = f.propose(1 << 20)
	require.Equal(t, 9, count(names, "duty"))
	require.Equal(t, 1, count(names, "send"))
}

func TestProposalLimitsGatewayAnswers(t *testing.T) {
	f := newProposalFixture(t)
	for i := range 6 {
		f.waits(fmt.Sprintf("answer %d", i), gatewayAnswerTx, 100, fmt.Sprintf("g%d", i), 5, 10)
	}
	for i := range 6 {
		f.waits(fmt.Sprintf("quota %d", i), gatewayTx, 100, fmt.Sprintf("h%d", i), 5, 10)
	}
	for i := range 3 {
		f.arrived(fmt.Sprintf("send %d", i), ordinaryTx, 100, fmt.Sprintf("s%d", i), 5)
	}
	require.Equal(t, []string{"answer 0", "answer 1", "quota 0", "quota 1", "quota 2", "quota 3", "quota 4", "send 0", "send 1", "send 2"}, f.propose(1<<20))
}

func TestProposalLimitsTheNumberOfProtocolMessages(t *testing.T) {
	f := newProposalFixture(t)
	f.ctx = f.ctx.WithConsensusParams(cmtproto.ConsensusParams{Block: &cmtproto.BlockParams{MaxGas: -1}})
	for i := range proposalProtocolTxs + 10 {
		f.waits(fmt.Sprintf("duty %d", i), nodeDutyTx, 0, fmt.Sprintf("v%d", i), 5, 10)
	}
	f.arrived("send", ordinaryTx, 100, "s", 5)
	names := f.propose(1 << 30)
	require.Equal(t, proposalProtocolTxs, slices.Index(names, "send"))
	require.Len(t, names, proposalProtocolTxs+11, "the rest follow while there is room")
}

func TestProposalKeepsTheSequencesOfASigner(t *testing.T) {
	t.Run("what was sent earlier goes along", func(t *testing.T) {
		f := newProposalFixture(t)
		f.arrived("other", ordinaryTx, 100, "a", 5)
		f.arrived("send", ordinaryTx, 100, "v", 5)
		f.arrived("duty", nodeDutyTx, 100, "v", 6)
		f.arrived("send after", ordinaryTx, 100, "v", 7)
		require.Equal(t, []string{"send", "duty", "other", "send after"}, f.propose(1<<20))
	})
	t.Run("and counts as a protocol message", func(t *testing.T) {
		f := newProposalFixture(t)
		f.arrived("other", ordinaryTx, 100, "a", 5)
		f.arrived("send", ordinaryTx, 700, "v", 5)
		f.arrived("duty", nodeDutyTx, 100, "v", 6)
		require.Equal(t, []string{"other", "send", "duty"}, f.propose(1<<20))
	})
	t.Run("nothing goes ahead of what is missing", func(t *testing.T) {
		f := newProposalFixture(t)
		f.arrived("duty", nodeDutyTx, 100, "v", 6)
		f.arrived("send", ordinaryTx, 100, "v", 7)
		require.Empty(t, f.propose(1<<20))
	})
	t.Run("nor what is in a block already", func(t *testing.T) {
		f := newProposalFixture(t)
		f.waits("old", nodeDutyTx, 100, "v", 4, 9)
		f.arrived("duty", nodeDutyTx, 100, "v", 5)
		require.Equal(t, []string{"duty"}, f.propose(1<<20))
	})
	t.Run("a sequence is used once", func(t *testing.T) {
		f := newProposalFixture(t)
		f.duties.owed[f.address("v")] = true
		f.waits("replaced", nodeDutyTx, 100, "v", 5, 9)
		f.arrived("duty", nodeDutyTx, 100, "v", 5)
		f.arrived("next", nodeDutyTx, 100, "v", 6)
		require.Equal(t, []string{"duty", "next"}, f.propose(1<<20))
	})
	t.Run("an ordinary transaction that does not fit holds back the later ones", func(t *testing.T) {
		f := newProposalFixture(t)
		f.arrived("large", ordinaryTx, 1_001, "a", 5)
		f.arrived("small", ordinaryTx, 1, "a", 6)
		f.arrived("other", ordinaryTx, 1, "b", 5)
		require.Equal(t, []string{"other"}, f.propose(1<<20))
	})
}

func (f *proposalFixture) address(signer string) string {
	address, err := f.decorator.codec.BytesToString([]byte(signer))
	require.NoError(f.t, err)
	return address
}

// A gateway sends many ordinary transactions one after the other. They do not get
// in front with its protocol message.
func TestProposalLimitsWhatGoesAlong(t *testing.T) {
	f := newProposalFixture(t)
	f.ctx = f.ctx.WithConsensusParams(cmtproto.ConsensusParams{Block: &cmtproto.BlockParams{MaxGas: 200_000_000}})
	f.limit = 200_000_000
	f.arrived("other", ordinaryTx, 100_000, "a", 5)
	f.arrived("small", ordinaryTx, proposalCarriedGas, "g", 5)
	f.arrived("quota 1", gatewayTx, 100_000, "g", 6)
	f.arrived("one more", ordinaryTx, 1, "g", 7)
	f.arrived("quota 2", gatewayTx, 100_000, "g", 8)
	require.Equal(t, []string{"small", "quota 1", "other", "one more", "quota 2"}, f.propose(1<<20))

	f = newProposalFixture(t)
	f.ctx = f.ctx.WithConsensusParams(cmtproto.ConsensusParams{Block: &cmtproto.BlockParams{MaxGas: 200_000_000}})
	f.limit = 200_000_000
	for i := range 5 {
		f.arrived(fmt.Sprintf("challenge %d", i), challengeTx, 10_000_000, fmt.Sprintf("v%d", i), 5)
	}
	f.arrived("send", ordinaryTx, 100_000, "a", 5)
	require.Equal(t, []string{"challenge 0", "challenge 1", "challenge 2", "challenge 3", "send", "challenge 4"}, f.propose(1<<20))
}

// TestProposalChargesCarriedChallenges is the same limit for a challenge that
// rides in front of a duty of the same signer: a node that owes a duty cannot
// push paid challenges into the protocol share uncounted by sending the challenge
// just before its duty. Five signers each send a 10,000,000 gas challenge and then
// their duty; only four challenges (40,000,000) fit the challenge share, the fifth
// signer's pair waits until after it.
func TestProposalChargesCarriedChallenges(t *testing.T) {
	f := newProposalFixture(t)
	f.ctx = f.ctx.WithConsensusParams(cmtproto.ConsensusParams{Block: &cmtproto.BlockParams{MaxGas: 200_000_000}})
	f.limit = 200_000_000
	for i := range 5 {
		v := fmt.Sprintf("v%d", i)
		f.duties.owed[f.address(v)] = true
		f.arrived(fmt.Sprintf("challenge %d", i), challengeTx, 10_000_000, v, 5)
		f.arrived(fmt.Sprintf("duty %d", i), nodeDutyTx, 100, v, 6)
	}
	f.arrived("send", ordinaryTx, 100_000, "a", 5)
	names := f.propose(1 << 20)

	// The ordinary transaction marks the end of the protocol share. Count the
	// challenge gas that went in front of it.
	boundary := slices.Index(names, "send")
	require.GreaterOrEqual(t, boundary, 0, "the ordinary transaction was placed")
	var inShare uint64
	before, after := 0, 0
	for i, name := range names {
		if !strings.HasPrefix(name, "challenge") {
			continue
		}
		if i < boundary {
			inShare += 10_000_000
			before++
		} else {
			after++
		}
	}
	require.LessOrEqual(t, inShare, uint64(proposalChallengeGas), "carried challenges draw down the challenge share")
	require.Equal(t, 4, before)
	require.Equal(t, 1, after, "the fifth signer's challenge and duty wait until after the share")
}

// TestProposalDoesNotCarryQuotaUnderAnAnswer is the matching limit for a gateway:
// it cannot borrow one answer to bring its earlier dispatch records into the
// answer share in the first round. Two 20,000,000 records and the answer are
// 60,000,000, over the quarter-block (50,000,000) answer share, so the answer
// waits until after the share. The records still go in under their own class.
func TestProposalDoesNotCarryQuotaUnderAnAnswer(t *testing.T) {
	f := newProposalFixture(t)
	f.ctx = f.ctx.WithConsensusParams(cmtproto.ConsensusParams{Block: &cmtproto.BlockParams{MaxGas: 200_000_000}})
	f.limit = 200_000_000
	f.arrived("record 1", gatewayTx, 20_000_000, "g", 5)
	f.arrived("record 2", gatewayTx, 20_000_000, "g", 6)
	f.arrived("answer", gatewayAnswerTx, 20_000_000, "g", 7)
	f.arrived("send", ordinaryTx, 100_000, "a", 5)
	names := f.propose(1 << 20)
	require.Greater(t, slices.Index(names, "answer"), slices.Index(names, "send"),
		"the answer waits until after the protocol share, it cannot carry its records in over the answer share")
}

// A block that did not become final leaves its transactions for the next proposal
// of the same height. After the height they are gone.
func TestProposalAfterABlockThatWasNotFinal(t *testing.T) {
	f := newProposalFixture(t)
	f.arrived("send", ordinaryTx, 100, "a", 5)
	f.arrived("duty", nodeDutyTx, 100, "v", 5)
	f.pool.ran([]byte("duty"), 11)
	require.Equal(t, []string{"duty", "send"}, f.propose(1<<20))
	f.ctx = f.ctx.WithBlockHeight(12)
	f.req = f.req[:1]
	require.Equal(t, []string{"send"}, f.propose(1<<20))
	f.pool.startBlock(12)
	require.Len(t, f.pool.waiting, 1)
}

func TestProposalLooksAgainAtADutyTheMempoolDidNotCheck(t *testing.T) {
	f := newProposalFixture(t)
	f.duties.owed[f.address("v")] = true
	f.waits("settled", nodeDutyTx, 100, "w", 5, 9)
	f.waits("open", nodeDutyTx, 100, "v", 5, 9)
	require.Equal(t, []string{"open"}, f.propose(1<<20))
	f.pool.startBlock(9 + proposalStaleBlocks)
	require.Len(t, f.pool.waiting, 2)
	f.pool.startBlock(10 + proposalStaleBlocks)
	require.Empty(t, f.pool.waiting)
}

func TestProposalFallsBackToTheOrderOfArrival(t *testing.T) {
	f := newProposalFixture(t)
	f.arrived("send", ordinaryTx, 100, "a", 5)
	f.arrived("duty", nodeDutyTx, 100, "v", 5)
	req := &abci.RequestPrepareProposal{Height: 11, MaxTxBytes: 1 << 20, Txs: f.req}
	var given *abci.RequestPrepareProposal
	inner := func(_ sdk.Context, req *abci.RequestPrepareProposal) (*abci.ResponsePrepareProposal, error) {
		given = req
		return &abci.ResponsePrepareProposal{Txs: req.Txs}, nil
	}
	decode := func([]byte) (sdk.Tx, error) { return nil, fmt.Errorf("not a transaction") }
	propose := func() {
		_, err := f.decorator.proposal(decode, inner)(f.ctx, req)
		require.NoError(t, err)
	}
	propose()
	require.Equal(t, [][]byte{[]byte("duty"), []byte("send")}, given.Txs)
	require.Equal(t, [][]byte{[]byte("send"), []byte("duty")}, req.Txs)

	f.decorator.hub = policyHub{} // the policy is off
	propose()
	require.Same(t, req, given)
	f.decorator.hub = policyHub{params: hubtypes.RecommendedTestnetTxPolicyParams()}
	f.pool.accounts = nil // a panic
	propose()
	require.Same(t, req, given)
}

// proposalApp is an app in which the first two of four accounts owe a verify
// commit. It returns the accounts and a function that runs a block.
func proposalApp(t *testing.T, enabled bool) (*App, []feeExemptKey, func([][]byte) []*abci.ExecTxResult) {
	t.Helper()
	keys := []feeExemptKey{newFeeExemptKey(0x51), newFeeExemptKey(0x52), newFeeExemptKey(0x53), newFeeExemptKey(0x54)}
	application := feeExemptApp(t, keys[0], keys[1], keys[2], keys[3])
	application.txPolicy.task = openDuties{txPolicyTask: application.TaskKeeper, owed: map[string]bool{keys[0].addr.String(): true, keys[1].addr.String(): true}}
	commit := func(txs [][]byte) []*abci.ExecTxResult {
		height := application.LastBlockHeight() + 1
		response, err := application.FinalizeBlock(&abci.RequestFinalizeBlock{Height: height, Hash: testFinalizeBlockHash(height), Txs: txs})
		require.NoError(t, err)
		_, err = application.Commit()
		require.NoError(t, err)
		return response.TxResults
	}
	state := application.NewUncachedContext(false, cmtproto.Header{Height: application.LastBlockHeight() + 1, ChainID: SimAppChainID})
	if enabled {
		require.NoError(t, application.HubKeeper.TxPolicyRecord.Set(state, hubtypes.TxPolicyState{Version: 1, Params: hubtypes.RecommendedTestnetTxPolicyParams()}))
	}
	commit(nil)
	return application, keys, commit
}

// checkSome signs commits and transfers of any of the accounts at random and
// returns those that pass CheckTx.
func checkSome(t *testing.T, application *App, keys []feeExemptKey, random *rand.Rand, count int) [][]byte {
	t.Helper()
	check := application.NewContextLegacy(true, cmtproto.Header{Height: application.LastBlockHeight(), ChainID: SimAppChainID})
	denom := application.HubKeeper.GetHubParams(check).BusinessDenom
	var txs [][]byte
	for range count {
		from := keys[random.Intn(len(keys))]
		gas := uint64(200_000 + random.Intn(200_000))
		var fee sdk.Coins
		var msg sdk.Msg = &tasktypes.MsgSubmitVerifyCommit{SubmitterAddress: from.addr.String()}
		if random.Intn(3) != 0 {
			fee = sdk.NewCoins(sdk.NewCoin(denom, sdkmath.NewInt(int64(gas))))
			msg = &banktypes.MsgSend{FromAddress: from.addr.String(), ToAddress: keys[0].addr.String(), Amount: sdk.NewCoins(sdk.NewInt64Coin(denom, 1))}
		}
		raw := signPolicyTx(t, application, check, []feeExemptKey{from}, fee, gas, 0, msg)
		response, err := application.CheckTx(&abci.RequestCheckTx{Tx: raw, Type: abci.CheckTxType_New})
		require.NoError(t, err)
		if response.Code == 0 {
			txs = append(txs, raw)
		}
	}
	return txs
}

// While the policy is off, a proposal is the one of the SDK's handler over the
// same transactions, byte for byte.
func TestProposalWithoutThePolicyIsTheOldOne(t *testing.T) {
	application, keys, commit := proposalApp(t, false)
	random := rand.New(rand.NewSource(11))
	compared := 0
	for range 30 {
		txs := checkSome(t, application, keys, random, 15)
		random.Shuffle(len(txs), func(i, j int) { txs[i], txs[j] = txs[j], txs[i] })
		require.Empty(t, application.txPolicy.pool.waiting)
		height := application.LastBlockHeight() + 1
		req := &abci.RequestPrepareProposal{Height: height, MaxTxBytes: int64(500 + random.Intn(5_000)), Txs: txs}
		got, err := application.PrepareProposal(req)
		require.NoError(t, err)
		ctx := application.NewUncachedContext(false, cmtproto.Header{Height: height, ChainID: SimAppChainID})
		ctx = ctx.WithConsensusParams(application.GetConsensusParams(ctx))
		want, err := baseapp.NewDefaultProposalHandler(application.Mempool(), application.BaseApp).PrepareProposalHandler()(ctx, req)
		require.NoError(t, err)
		require.Equal(t, want.Txs, got.Txs)
		compared += len(got.Txs)
		commit(nil)
	}
	require.Greater(t, compared, 60)
}

// Whatever order the proposal has, all of it can run: no transaction of it fails
// on its sequence or without paying, and the duties are in front.
func TestProposalOfTheAppRuns(t *testing.T) {
	application, keys, commit := proposalApp(t, true)
	random := rand.New(rand.NewSource(12))
	duties, others := 0, 0
	for range 40 {
		txs := checkSome(t, application, keys, random, 15)
		response, err := application.PrepareProposal(&abci.RequestPrepareProposal{Height: application.LastBlockHeight() + 1, MaxTxBytes: int64(500 + random.Intn(5_000)), Txs: txs})
		require.NoError(t, err)
		for i, result := range commit(response.Txs) {
			require.NotContains(t, result.Log, "sequence")
			tx, err := application.TxConfig().TxDecoder()(response.Txs[i])
			require.NoError(t, err)
			if _, ok := tx.GetMsgs()[0].(*tasktypes.MsgSubmitVerifyCommit); ok {
				duties++
				continue
			}
			others++
			require.True(t, paidOrFree(result), result.Log)
		}
		waiting := application.txPolicy.pool.waitingTxs(application.LastBlockHeight() + 1)
		for _, raw := range response.Txs {
			require.NotContains(t, waiting, sha256.Sum256(raw), "it ran")
		}
	}
	require.Greater(t, duties, 10)
	require.Greater(t, others, 40)
}

// The type of a message alone gives it no place in front: the signer must owe it.
func TestProposalClassNeedsTheDuty(t *testing.T) {
	application, keys, _ := proposalApp(t, true)
	check := application.NewContextLegacy(true, cmtproto.Header{Height: application.LastBlockHeight(), ChainID: SimAppChainID})
	denom := application.HubKeeper.GetHubParams(check).BusinessDenom
	class := func(key feeExemptKey, gas uint64) txClass {
		sequence := application.AuthKeeper.GetAccount(check, key.addr).GetSequence()
		raw := signPolicyTx(t, application, check, []feeExemptKey{key}, sdk.NewCoins(sdk.NewInt64Coin(denom, 1_000_000)), gas, 0, &tasktypes.MsgSubmitVerifyCommit{SubmitterAddress: key.addr.String()})
		response, err := application.CheckTx(&abci.RequestCheckTx{Tx: raw, Type: abci.CheckTxType_New})
		require.NoError(t, err)
		require.Zero(t, response.Code, response.Log)
		w := application.txPolicy.pool.waiting[sha256.Sum256(raw)]
		require.NotNil(t, w)
		require.Equal(t, []txSigner{{address: string(key.addr), sequence: sequence}}, w.signers)
		return w.class
	}
	limit := hubtypes.RecommendedTestnetTxPolicyParams().DutyGasCap("/task.v1.MsgSubmitVerifyCommit")
	require.Equal(t, nodeDutyTx, class(keys[0], limit))
	require.Equal(t, ordinaryTx, class(keys[1], limit+1), "more gas than the message is given")
	require.Equal(t, ordinaryTx, class(keys[2], limit))
}
