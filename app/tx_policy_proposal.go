package app

import (
	"cmp"
	"crypto/sha256"
	"slices"

	abci "github.com/cometbft/cometbft/abci/types"
	cmttypes "github.com/cometbft/cometbft/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authsigning "github.com/cosmos/cosmos-sdk/x/auth/signing"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
)

// CometBFT gives a proposer the transactions in the order they arrived, one
// block of them at most. While blocks are full, a message the chain waits for
// would stand behind the ordinary transactions of every validator. While the
// transaction policy is on, a proposer therefore takes the protocol messages
// first, from what this node's CheckTx let through, and the ordinary
// transactions after them in the order of CometBFT.
//
// A message counts as one only if CheckTx found, besides its type, that the
// signer owes it or holds the role it belongs to. This is the proposer's own
// choice: ProcessProposal does not look at it, and a block in another order is
// valid. While the policy is off the proposal is the one of the inner handler,
// byte for byte.

// The protocol messages of a block take three quarters of its gas, its bytes and
// this many transactions at most, so that they never keep the ordinary ones out.
// What either side leaves free goes to the other.
//
// 1,500 transactions are three quarters of a block of 200,000,000 gas at 100,000
// gas each, which is what a commit or a receipt asks for.
const (
	proposalProtocolTxs = 1_500
	// proposalStaleBlocks is how long a transaction is kept that the mempool has
	// not checked again: a recheck stops after a second.
	proposalStaleBlocks = 3
	// proposalCarriedGas is what one signer's earlier ordinary transactions may
	// request together to go in front with its protocol messages. Larger ones keep
	// their place, and the protocol message waits for them.
	proposalCarriedGas = 1_000_000
	// proposalChallengeGas is what the messages of challengers may request in front
	// of the ordinary transactions, paid ones included.
	proposalChallengeGas = poolChallengeGas
)

func protocolShare(limit uint64) uint64 { return limit - limit/4 }

// gatewayAnswerShare limits the answers a gateway owes: one of them may request
// 30,000,000 gas.
func gatewayAnswerShare(limit uint64) uint64 { return limit / 4 }

// txClass orders the protocol messages of a block.
type txClass int

const (
	// ordinaryTx is everything else, a protocol message of the wrong sender
	// included.
	ordinaryTx txClass = iota
	// nodeDutyTx is a message the chain waits for from a GPU node or a verifier.
	nodeDutyTx
	// urgentCustodyTx cannot wait, such as tightening the limits of an account.
	urgentCustodyTx
	// gatewayAnswerTx is an answer a gateway owes.
	gatewayAnswerTx
	// gatewayTx and challengeTx are messages of the dispatch protocol that their
	// sender may send free of charge from an allowance, or for a fee once that is
	// used up.
	gatewayTx
	challengeTx
)

var protocolClasses = []txClass{nodeDutyTx, urgentCustodyTx, gatewayAnswerTx, gatewayTx, challengeTx}

// class is the place of a transaction in a block. One that requests more gas than
// the protocol gives such a message free of charge is an ordinary one, whatever it
// pays.
func (s txStanding) class(tx sdk.Tx) txClass {
	msgs := tx.GetMsgs()
	if feeTx, ok := tx.(sdk.FeeTx); !ok || feeTx.GetGas() == 0 || feeTx.GetGas() > s.maxGas {
		return ordinaryTx
	}
	switch {
	case s.duty != "" && slices.Contains(hubtypes.GatewayDutyMsgTypeURLs, sdk.MsgTypeURL(msgs[0])):
		return gatewayAnswerTx
	case s.duty != "":
		return nodeDutyTx
	case s.urgent != nil:
		return urgentCustodyTx
	case s.quota == gatewayQuota && !s.disabled:
		return gatewayTx
	case s.quota == challengeQuota && !s.disabled:
		return challengeTx
	}
	return ordinaryTx
}

type txSigner struct {
	address  string
	sequence uint64
}

// waitingTx is a transaction that passed CheckTx.
type waitingTx struct {
	tx      sdk.Tx
	bytes   []byte
	size    uint64
	gas     uint64
	signers []txSigner
	class   txClass
	// arrival orders the transactions as CheckTx saw them first.
	arrival uint64
	// checked is the height of the last CheckTx.
	checked int64
	// ran is the height of a block it ran in, 0 if none. That block may not become
	// final, and the next proposal for the height needs the transaction again.
	ran int64
}

func newWaitingTx(tx sdk.Tx, bytes []byte, class txClass) *waitingTx {
	w := &waitingTx{tx: tx, bytes: bytes, size: uint64(cmttypes.ComputeProtoSizeForTxs([]cmttypes.Tx{bytes})), class: class}
	if feeTx, ok := tx.(sdk.FeeTx); ok {
		w.gas = feeTx.GetGas()
	}
	if unordered, ok := tx.(sdk.TxWithUnordered); ok && unordered.GetUnordered() {
		return w
	}
	sigTx, ok := tx.(authsigning.SigVerifiableTx)
	if !ok {
		return w
	}
	signers, err := sigTx.GetSigners()
	if err != nil {
		return w
	}
	signatures, err := sigTx.GetSignaturesV2()
	if err != nil || len(signatures) != len(signers) {
		return w
	}
	for i, signer := range signers {
		w.signers = append(w.signers, txSigner{address: string(signer), sequence: signatures[i].Sequence})
	}
	return w
}

// note keeps a transaction that passed CheckTx for the next proposals.
func (p *txPolicyPool) note(ctx sdk.Context, tx sdk.Tx, class txClass) {
	w := newWaitingTx(tx, ctx.TxBytes(), class)
	hash := sha256.Sum256(w.bytes)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.startBlock(ctx.BlockHeight())
	w.checked = p.height
	if before, ok := p.waiting[hash]; ok {
		w.arrival = before.arrival
	} else {
		p.arrivals++
		w.arrival = p.arrivals
	}
	p.waiting[hash] = w
}

// ran notes that a transaction ran in a block of a height.
func (p *txPolicyPool) ran(bytes []byte, height int64) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.waiting) == 0 {
		return
	}
	hash := sha256.Sum256(bytes)
	if before, ok := p.waiting[hash]; ok {
		w := *before
		w.ran = height
		p.waiting[hash] = &w
	}
}

// forget drops a transaction that a recheck refused.
func (p *txPolicyPool) forget(bytes []byte) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.waiting) > 0 {
		delete(p.waiting, sha256.Sum256(bytes))
	}
}

// waitingTxs returns what is known to wait for the block of a height. The entries
// are not changed once they are in the pool.
func (p *txPolicyPool) waitingTxs(height int64) map[[sha256.Size]byte]*waitingTx {
	p.mu.Lock()
	defer p.mu.Unlock()
	waiting := make(map[[sha256.Size]byte]*waitingTx, len(p.waiting))
	for hash, w := range p.waiting {
		if w.ran == 0 || w.ran >= height {
			waiting[hash] = w
		}
	}
	return waiting
}

// proposal wraps the handler that fits the transactions of CometBFT into a
// block. Whatever goes wrong here leaves the order of CometBFT.
func (d *txPolicyDecorator) proposal(decode sdk.TxDecoder, inner sdk.PrepareProposalHandler) sdk.PrepareProposalHandler {
	return func(ctx sdk.Context, req *abci.RequestPrepareProposal) (*abci.ResponsePrepareProposal, error) {
		if txs, ok := d.protocolFirst(ctx, req, decode); ok {
			ordered := *req
			ordered.Txs = txs
			return inner(ctx, &ordered)
		}
		return inner(ctx, req)
	}
}

func (d *txPolicyDecorator) protocolFirst(ctx sdk.Context, req *abci.RequestPrepareProposal, decode sdk.TxDecoder) (txs [][]byte, ok bool) {
	defer func() {
		if r := recover(); r != nil {
			ctx.Logger().Error("the proposal keeps the order of arrival", "height", req.Height, "panic", r)
			txs, ok = nil, false
		}
	}()
	if d.pool == nil {
		return nil, false
	}
	policy, err := d.hub.TxPolicy(unmetered(ctx))
	if err != nil || !policy.Params.Enabled() {
		return nil, false
	}
	b := newProposalBuilder(ctx, d, policy.Params, req.MaxTxBytes)
	b.addProtocol(true)
	later := b.addArrived(req.Txs, decode)
	b.addProtocol(false)
	for _, w := range later {
		b.addNext(w)
	}
	return b.txs, true
}

// txRoom is an amount of gas, bytes and transactions.
type txRoom struct{ gas, bytes, txs uint64 }

func (r txRoom) fits(need txRoom) bool {
	return need.gas <= r.gas && need.bytes <= r.bytes && need.txs <= r.txs
}

func (r *txRoom) take(need txRoom) {
	r.gas, r.bytes, r.txs = r.gas-need.gas, r.bytes-need.bytes, r.txs-need.txs
}

type proposalBuilder struct {
	ctx    sdk.Context
	policy *txPolicyDecorator
	params hubtypes.TxPolicyParamsV1

	waiting map[[sha256.Size]byte]*waitingTx
	// protocol are the waiting protocol messages by class, in the order of
	// arrival.
	protocol map[txClass][]*waitingTx
	// bySigner are the waiting transactions of the signers of protocol messages,
	// those with one signer only, by sequence.
	bySigner map[string]map[uint64]*waitingTx
	// next is the sequence each of these signers uses next in this block.
	next map[string]uint64

	txs   [][]byte
	taken map[*waitingTx]bool
	// left is what the block has free, protocolLeft what protocol messages may
	// take of it at first, and classLeft what those of a class may.
	left, protocolLeft txRoom
	classLeft          map[txClass]*txRoom
	// carried is the gas of the ordinary transactions that went in front, by
	// signer.
	carried map[string]uint64
	// skipped are the signers of an ordinary transaction that did not fit.
	skipped map[string]bool
}

func newProposalBuilder(ctx sdk.Context, policy *txPolicyDecorator, params hubtypes.TxPolicyParamsV1, maxBytes int64) *proposalBuilder {
	block := txRoom{gas: 1 << 62, bytes: uint64(max(maxBytes, 0)), txs: 1 << 62}
	if limits := ctx.ConsensusParams().Block; limits != nil && limits.MaxGas > 0 {
		block.gas = uint64(limits.MaxGas)
	}
	b := &proposalBuilder{
		ctx: ctx, policy: policy, params: params, waiting: policy.pool.waitingTxs(ctx.BlockHeight()),
		protocol: map[txClass][]*waitingTx{}, bySigner: map[string]map[uint64]*waitingTx{}, next: map[string]uint64{},
		taken: map[*waitingTx]bool{}, skipped: map[string]bool{}, carried: map[string]uint64{},
		left:         block,
		protocolLeft: txRoom{gas: protocolShare(block.gas), bytes: protocolShare(block.bytes), txs: proposalProtocolTxs},
		classLeft: map[txClass]*txRoom{
			gatewayAnswerTx: {gas: gatewayAnswerShare(block.gas), bytes: gatewayAnswerShare(block.bytes), txs: proposalProtocolTxs},
			challengeTx:     {gas: proposalChallengeGas, bytes: block.bytes, txs: proposalProtocolTxs},
		},
	}
	for _, w := range b.waiting {
		// Without one signer and its sequence it keeps its place in the order of
		// CometBFT. The roles are those of one signer, so this does not happen.
		if w.class == ordinaryTx || len(w.signers) != 1 {
			continue
		}
		b.protocol[w.class] = append(b.protocol[w.class], w)
		b.bySigner[w.signers[0].address] = map[uint64]*waitingTx{}
	}
	for _, txs := range b.protocol {
		slices.SortFunc(txs, func(x, y *waitingTx) int { return cmp.Compare(x.arrival, y.arrival) })
	}
	for _, w := range b.waiting {
		if len(w.signers) != 1 {
			continue
		}
		txs, ok := b.bySigner[w.signers[0].address]
		if !ok {
			continue
		}
		// Of two with one sequence the mempool still holds the one checked last.
		if other := txs[w.signers[0].sequence]; other == nil || other.checked < w.checked || other.checked == w.checked && other.arrival < w.arrival {
			txs[w.signers[0].sequence] = w
		}
	}
	for signer := range b.bySigner {
		if account := policy.pool.accounts.GetAccount(unmetered(ctx), sdk.AccAddress(signer)); account != nil {
			b.next[signer] = account.GetSequence()
		}
	}
	return b
}

// addProtocol adds the protocol messages, within their share of the block or, at
// the end, as far as there is room.
func (b *proposalBuilder) addProtocol(withinShare bool) {
	for _, class := range protocolClasses {
		for _, w := range b.protocol[class] {
			b.addWithEarlier(w, withinShare)
		}
	}
}

// addWithEarlier adds a protocol message, and before it what its signer sent
// earlier: the block would refuse it otherwise. It adds all of them or none.
func (b *proposalBuilder) addWithEarlier(w *waitingTx, withinShare bool) {
	if b.taken[w] {
		return
	}
	signer, txs := w.signers[0], []*waitingTx(nil)
	if signer.sequence < b.next[signer.address] {
		return // in a block already
	}
	var need txRoom
	carried := b.carried[signer.address]
	// perShare is what this group takes of each capped class, the message w and
	// everything carried before it alike. A challenge carried in front of a duty
	// draws down the challenge share, so it cannot ride into the protocol room
	// uncounted. A carried message whose own class has no share falls under the
	// share of w, the message it is carried for, so a gateway cannot borrow one
	// answer to bring its earlier messages in over the answer share.
	perShare := map[*txRoom]*txRoom{}
	for sequence := b.next[signer.address]; sequence <= signer.sequence; sequence++ {
		tx := b.bySigner[signer.address][sequence]
		if tx == nil || !b.stillValid(tx) {
			return
		}
		need.gas, need.bytes, need.txs = need.gas+tx.gas, need.bytes+tx.size, need.txs+1
		if tx.class == ordinaryTx {
			carried += tx.gas
		}
		share := b.classLeft[tx.class]
		if share == nil {
			share = b.classLeft[w.class]
		}
		if share != nil {
			r := perShare[share]
			if r == nil {
				r = &txRoom{}
				perShare[share] = r
			}
			r.gas, r.bytes, r.txs = r.gas+tx.gas, r.bytes+tx.size, r.txs+1
		}
		if !b.left.fits(need) {
			return
		}
		if withinShare {
			if carried > proposalCarriedGas || !b.protocolLeft.fits(need) {
				return
			}
			for share, r := range perShare {
				if !share.fits(*r) {
					return
				}
			}
		}
		txs = append(txs, tx)
	}
	if txs[len(txs)-1] != w {
		return // replaced by another one with its sequence
	}
	if withinShare {
		b.protocolLeft.take(need)
		for share, r := range perShare {
			share.take(*r)
		}
		b.carried[signer.address] = carried
	}
	for _, tx := range txs {
		b.add(tx)
	}
}

// stillValid looks again at a protocol message that the mempool did not check
// after the last block, which may have settled it.
func (b *proposalBuilder) stillValid(w *waitingTx) bool {
	if w.class == ordinaryTx || w.checked >= b.ctx.BlockHeight()-1 {
		return true
	}
	return b.policy.standing(unmetered(b.ctx), w.tx, b.params).class(w.tx) == w.class
}

func (b *proposalBuilder) add(w *waitingTx) {
	b.txs = append(b.txs, w.bytes)
	b.left.take(txRoom{gas: w.gas, bytes: w.size, txs: 1})
	b.taken[w] = true
	for _, signer := range w.signers {
		if _, ok := b.bySigner[signer.address]; ok {
			b.next[signer.address] = signer.sequence + 1
		}
	}
}

// addArrived adds the transactions CometBFT gave, in its order. It returns those
// that wait for a protocol message of the same signer that found no room yet.
func (b *proposalBuilder) addArrived(txs [][]byte, decode sdk.TxDecoder) []*waitingTx {
	var later []*waitingTx
	for _, bytes := range txs {
		w := b.waiting[sha256.Sum256(bytes)]
		if w == nil {
			// Not seen by CheckTx since this node started.
			tx, err := decode(bytes)
			if err != nil {
				continue
			}
			w = newWaitingTx(tx, bytes, ordinaryTx)
		}
		if b.taken[w] {
			continue
		}
		if w.class != ordinaryTx || !b.addNext(w) {
			later = append(later, w)
		}
	}
	return later
}

// addNext adds a transaction if there is room and its signers sent nothing
// earlier that is missing in the block. Only the signers of protocol messages are
// looked up: the others keep the order of CometBFT, which is that of their
// sequences.
func (b *proposalBuilder) addNext(w *waitingTx) bool {
	if b.taken[w] {
		return true
	}
	ready := b.left.fits(txRoom{gas: w.gas, bytes: w.size, txs: 1})
	for _, signer := range w.signers {
		if _, ok := b.bySigner[signer.address]; ok {
			ready = ready && signer.sequence == b.next[signer.address]
		}
		ready = ready && !b.skipped[signer.address]
	}
	if ready {
		b.add(w)
		return true
	}
	for _, signer := range w.signers {
		if _, ok := b.bySigner[signer.address]; !ok {
			b.skipped[signer.address] = true
		}
	}
	return false
}
