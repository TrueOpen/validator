package app

import (
	"context"
	"crypto/sha256"
	"strconv"
	"sync"

	errorsmod "cosmossdk.io/errors"
	"github.com/cosmos/cosmos-sdk/telemetry"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	authsigning "github.com/cosmos/cosmos-sdk/x/auth/signing"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
)

// The mempool limits of the transaction policy. They are this node's own: no
// block depends on them, and nodes may differ. All of them exist because a
// transaction pays only once it runs in a block, so what waits in the mempool
// has not paid yet.
//
// A refusal here says "try again later" (ErrMempoolIsFull) and never "pay
// more": a sender that is free of charge must not start paying because this node
// is busy.
//
// The counts are those of the transactions that passed since the last block.
// They restart with every block, when the mempool checks again everything it
// holds, so the node must run with mempool.recheck = true.
const (
	poolPaidPerSigner        = 1
	poolPaidPerGatewaySigner = 64
	// One full block (200,000,000 gas, 4 MB) of ordinary transactions waits at
	// most: blocks are filled in the order of arrival, so a duty message waits
	// behind them, and GPU nodes send some of theirs only a few blocks early.
	poolPaidGas          = 200_000_000
	poolPaidBytes        = 4 << 20
	poolPaidTxs          = 3_000
	poolPerDuty          = 2
	poolPerGateway       = 64
	poolPerChallenger    = 2
	poolPerCustodyMember = 2
	poolChallengeGas     = 40_000_000
	poolCustodyGas       = 40_000_000
	// poolUpkeepGas is apart from the challenges, so that nodes that renew their support
	// at the same time do not keep them out. It has room for the largest of these messages.
	poolUpkeepGas = 20_000_000
	// poolRefusedUpkeep is how many messages without effect a node may send for its own
	// standing before it has to wait for the next block.
	poolRefusedUpkeep = 2
	// Each member of a custody account has one urgent operation waiting, and an
	// account as many as its members must send together. Neither the other custody
	// messages nor a single member can keep them out.
	poolUrgentPerCustodyMember = 1
	// poolNewSignerGas limits an account whose balance another transaction of the
	// same block can take away: the account of an isolated session, and an
	// account that never sent anything and can still become one.
	poolNewSignerGas = 1_000_000
	// poolUnpaidPause is how many blocks this node refuses the paying
	// transactions of a payer that could not pay for one in a block.
	poolUnpaidPause = 200
	// poolDutyRetryInterval is how many blocks pass before a duty message is
	// admitted again after it failed in a block.
	poolDutyRetryInterval = 8
)

type txPolicyPoolTask interface {
	IsIsolatedOwnerAccount(ctx context.Context, addr sdk.AccAddress) (bool, error)
}

type txPolicyPoolHub interface {
	IsRegisteredParticipantOrServiceAddress(ctx context.Context, addr sdk.AccAddress) (bool, error)
}

type txPolicyPoolAccounts interface {
	GetAccount(ctx context.Context, addr sdk.AccAddress) sdk.AccountI
}

type poolHolder struct {
	kind   hubtypes.ProtocolQuotaBucketKind
	holder string
}

type txPolicyPool struct {
	hub      txPolicyPoolHub
	task     txPolicyPoolTask
	accounts txPolicyPoolAccounts

	// CheckTx, FinalizeBlock and an optimistic execution of the next block run at
	// the same time.
	mu           sync.Mutex
	height       int64
	paidBySigner map[string]int
	paidGas      uint64
	paidBytes    uint64
	paidTxs      int
	// paidSeen are the paying transactions this node checked, signatures
	// included, since the last block.
	paidSeen map[[sha256.Size]byte]struct{}
	byDuty   map[string]int
	byHolder map[poolHolder]int
	// gasByKind is the gas of the challenges and of the custody messages.
	gasByKind map[hubtypes.ProtocolQuotaBucketKind]uint64
	// upkeepGas is the gas of what nodes keep their own standing with.
	upkeepGas uint64
	// refusedUpkeep counts what nodes sent for their own standing without effect.
	refusedUpkeep map[string]int
	// urgentByCustody counts the urgent operations of a custody account.
	urgentByCustody map[uint64]uint32

	// failedDuties and unpaidPayers survive the block: the height a duty message
	// failed at, and the height a payer could not pay at.
	failedDuties map[string]int64
	unpaidPayers map[string]int64
}

func newTxPolicyPool(hub txPolicyPoolHub, task txPolicyPoolTask, accounts txPolicyPoolAccounts) *txPolicyPool {
	p := &txPolicyPool{hub: hub, task: task, accounts: accounts, failedDuties: map[string]int64{}, unpaidPayers: map[string]int64{}}
	p.reset(0)
	return p
}

func (p *txPolicyPool) reset(height int64) {
	p.height = height
	p.paidBySigner, p.paidSeen = map[string]int{}, map[[sha256.Size]byte]struct{}{}
	p.byDuty, p.byHolder = map[string]int{}, map[poolHolder]int{}
	p.gasByKind = map[hubtypes.ProtocolQuotaBucketKind]uint64{}
	p.urgentByCustody, p.refusedUpkeep = map[uint64]uint32{}, map[string]int{}
	p.paidGas, p.paidBytes, p.paidTxs, p.upkeepGas = 0, 0, 0, 0
	for duty, failed := range p.failedDuties {
		if height-failed >= poolDutyRetryInterval {
			delete(p.failedDuties, duty)
		}
	}
	for payer, failed := range p.unpaidPayers {
		if height-failed >= poolUnpaidPause {
			delete(p.unpaidPayers, payer)
		}
	}
}

func poolBusy(format string, args ...any) error {
	return errorsmod.Wrapf(sdkerrors.ErrMempoolIsFull, "try again later: "+format, args...)
}

// admitPaid books a transaction that pays its fee. The returned function undoes
// it.
func (p *txPolicyPool) admitPaid(ctx sdk.Context, tx sdk.Tx, isGateway func(signer sdk.AccAddress) bool) (func(), error) {
	feeTx, ok := tx.(sdk.FeeTx)
	if !ok {
		return nil, sdkerrors.ErrTxDecode.Wrap("Tx must be a FeeTx")
	}
	sigTx, ok := tx.(authsigning.SigVerifiableTx)
	if !ok {
		return nil, sdkerrors.ErrTxDecode.Wrap("Tx must be a SigVerifiableTx")
	}
	signers, err := sigTx.GetSigners()
	if err != nil {
		return nil, err
	}
	at := policyContext(ctx)
	gas, size := feeTx.GetGas(), uint64(len(ctx.TxBytes()))
	limits, gateway := map[string]int{}, false
	for _, signer := range signers {
		limits[string(signer)] = poolPaidPerSigner
		if isGateway(signer) {
			limits[string(signer)], gateway = poolPaidPerGatewaySigner, true
		}
	}
	payer := sdk.AccAddress(feeTx.FeePayer())
	if gas > poolNewSignerGas {
		fresh, err := p.balanceCanVanish(at, payer)
		if err != nil {
			return nil, err
		}
		if fresh {
			return nil, sdkerrors.ErrInvalidGasLimit.Wrapf("the transaction requests %d gas; at most %d is allowed for an account that has not sent a transaction or belongs to an isolated session", gas, poolNewSignerGas)
		}
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	p.startBlock(ctx.BlockHeight())
	if failed, ok := p.unpaidPayers[string(payer)]; ok && failed <= p.height && p.height-failed < poolUnpaidPause {
		return nil, poolBusy("%s could not pay for a transaction in block %d", payer, failed)
	}
	for signer, limit := range limits {
		if p.paidBySigner[signer] >= limit {
			return nil, poolBusy("%s has %d transactions waiting for a block", sdk.AccAddress(signer), p.paidBySigner[signer])
		}
	}
	// The messages of a gateway do not wait behind other people's transactions.
	if !gateway {
		if p.paidTxs >= poolPaidTxs || gas > poolPaidGas-min(p.paidGas, poolPaidGas) || size > poolPaidBytes-min(p.paidBytes, poolPaidBytes) {
			return nil, poolBusy("%d transactions with %d gas and %d bytes are waiting for a block", p.paidTxs, p.paidGas, p.paidBytes)
		}
		p.paidTxs, p.paidGas, p.paidBytes = p.paidTxs+1, p.paidGas+gas, p.paidBytes+size
	}
	for signer := range limits {
		p.paidBySigner[signer]++
	}
	hash, height := sha256.Sum256(ctx.TxBytes()), p.height
	p.paidSeen[hash] = struct{}{}
	return p.undo(height, func() {
		if !gateway {
			p.paidTxs, p.paidGas, p.paidBytes = p.paidTxs-1, p.paidGas-gas, p.paidBytes-size
		}
		for signer := range limits {
			p.paidBySigner[signer]--
		}
		delete(p.paidSeen, hash)
	}), nil
}

func (p *txPolicyPool) balanceCanVanish(ctx sdk.Context, payer sdk.AccAddress) (bool, error) {
	account := p.accounts.GetAccount(ctx, payer)
	if account == nil || (account.GetPubKey() == nil && account.GetSequence() == 0) {
		return true, nil
	}
	return p.task.IsIsolatedOwnerAccount(ctx, payer)
}

// admitDuty books a duty message. One copy per duty is enough; a second one
// covers a client that signed again.
func (p *txPolicyPool) admitDuty(ctx sdk.Context, duty string) (func(), error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.startBlock(ctx.BlockHeight())
	if failed, ok := p.failedDuties[duty]; ok && failed <= p.height && p.height-failed < poolDutyRetryInterval {
		return nil, poolBusy("this message failed in block %d; the next attempt is admitted at height %d", failed, failed+poolDutyRetryInterval)
	}
	if p.byDuty[duty] >= poolPerDuty {
		return nil, poolBusy("this message is already waiting for a block")
	}
	p.byDuty[duty]++
	return p.undo(p.height, func() { p.byDuty[duty]-- }), nil
}

// admitQuota books a message sent from an allowance.
func (p *txPolicyPool) admitQuota(ctx sdk.Context, kind hubtypes.ProtocolQuotaBucketKind, holder string, gas uint64) (func(), error) {
	limit := map[hubtypes.ProtocolQuotaBucketKind]int{gatewayQuota: poolPerGateway, challengeQuota: poolPerChallenger, custodyQuota: poolPerCustodyMember}[kind]
	key := poolHolder{kind: kind, holder: holder}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.startBlock(ctx.BlockHeight())
	if p.byHolder[key] >= limit {
		return nil, poolBusy("%s has %d protocol transactions waiting for a block", holder, p.byHolder[key])
	}
	if total, limited := map[hubtypes.ProtocolQuotaBucketKind]uint64{challengeQuota: poolChallengeGas, custodyQuota: poolCustodyGas}[kind]; limited && gas > total-min(p.gasByKind[kind], total) {
		return nil, poolBusy("transactions of this kind with %d gas are waiting for a block", p.gasByKind[kind])
	}
	p.gasByKind[kind] += gas
	p.byHolder[key]++
	return p.undo(p.height, func() {
		p.byHolder[key]--
		p.gasByKind[kind] -= gas
	}), nil
}

// admitUpkeep books a message a node keeps its own standing with.
func (p *txPolicyPool) admitUpkeep(ctx sdk.Context, holder string, gas uint64) (func(), error) {
	key := poolHolder{kind: challengeQuota, holder: holder}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.startBlock(ctx.BlockHeight())
	if p.byHolder[key] >= poolPerChallenger {
		return nil, poolBusy("%d messages of this node for its own standing are waiting for a block", p.byHolder[key])
	}
	if gas > poolUpkeepGas-min(p.upkeepGas, poolUpkeepGas) {
		return nil, poolBusy("transactions of this kind with %d gas are waiting for a block", p.upkeepGas)
	}
	p.upkeepGas += gas
	p.byHolder[key]++
	return p.undo(p.height, func() {
		p.byHolder[key]--
		p.upkeepGas -= gas
	}), nil
}

// upkeepAllowed tells whether the node may have another message for its own standing looked at in
// this block, and upkeepRefused notes one that had no effect. The signature is valid by then.
func (p *txPolicyPool) upkeepAllowed(ctx sdk.Context, holder string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.startBlock(ctx.BlockHeight())
	if refused := p.refusedUpkeep[holder]; refused >= poolRefusedUpkeep {
		return poolBusy("%d messages of this node for its own standing had no effect", refused)
	}
	return nil
}

func (p *txPolicyPool) upkeepRefused(ctx sdk.Context, holder string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.startBlock(ctx.BlockHeight())
	p.refusedUpkeep[holder]++
}

// admitUrgent books urgent operations of a custody account.
func (p *txPolicyPool) admitUrgent(ctx sdk.Context, operation urgentOperation, holder string) (func(), error) {
	key := poolHolder{kind: custodyQuota, holder: holder}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.startBlock(ctx.BlockHeight())
	if p.byHolder[key] >= poolUrgentPerCustodyMember {
		return nil, poolBusy("an urgent operation of this member is waiting for a block")
	}
	if p.urgentByCustody[operation.custodyID] >= max(operation.threshold, 1) {
		return nil, poolBusy("%d urgent operations of custody %d are waiting for a block", p.urgentByCustody[operation.custodyID], operation.custodyID)
	}
	p.byHolder[key]++
	p.urgentByCustody[operation.custodyID]++
	return p.undo(p.height, func() {
		p.byHolder[key]--
		p.urgentByCustody[operation.custodyID]--
	}), nil
}

func (p *txPolicyPool) startBlock(height int64) {
	if height != p.height {
		p.reset(height)
	}
}

// undo runs change unless a new block restarted the counts.
func (p *txPolicyPool) undo(height int64, change func()) func() {
	return func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.height == height {
			change()
		}
	}
}

// dutyStarted and dutyDone frame a duty message in a block: one that started and
// is not done failed. A block can run more than once before it is final, so both
// may repeat, and CheckTx looks only at heights already committed.
func (p *txPolicyPool) dutyStarted(ctx sdk.Context, duty string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.failedDuties[duty] = ctx.BlockHeight()
}

func (p *txPolicyPool) dutyDone(duty string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.failedDuties, duty)
}

// feeUnpaid notes the payer of a transaction whose fee could not be taken in a
// block. The fee is taken before the signatures are verified, so this counts
// only a transaction this node had checked itself. Gateways and nodes are
// exempt: their balance can move for reasons of the protocol.
func (p *txPolicyPool) feeUnpaid(ctx sdk.Context, payer sdk.AccAddress, isGateway func(signer sdk.AccAddress) bool) {
	known, err := p.hub.IsRegisteredParticipantOrServiceAddress(unmetered(ctx), payer)
	if err != nil || known || isGateway(payer) {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.paidSeen[sha256.Sum256(ctx.TxBytes())]; ok {
		p.unpaidPayers[string(payer)] = ctx.BlockHeight()
	}
}

// txPoolUndo collects what a CheckTx booked, for the end of the whole ante
// handler: a transaction that a later check refuses must free its place.
type txPoolUndo struct{ undo func() }

type txPoolUndoKey struct{}

// withPoolBookkeeping runs the ante handler and releases the place of a refused
// transaction. In a block it counts the transactions that failed before they
// paid, by reason: the ante handler's writes are dropped, the fee included.
func withPoolBookkeeping(run sdk.AnteHandler) sdk.AnteHandler {
	return func(ctx sdk.Context, tx sdk.Tx, simulate bool) (sdk.Context, error) {
		if !simulate && ctx.ExecMode() == sdk.ExecModeFinalize && ctx.BlockHeight() > 0 {
			newCtx, err := run(ctx, tx, simulate)
			if err != nil {
				countUnpaid(err)
			}
			return newCtx, err
		}
		if simulate || !ctx.IsCheckTx() {
			return run(ctx, tx, simulate)
		}
		booked := &txPoolUndo{}
		release := func() {
			if booked.undo != nil {
				booked.undo()
			}
		}
		finished := false
		defer func() {
			if !finished {
				release()
			}
		}()
		newCtx, err := run(ctx.WithValue(txPoolUndoKey{}, booked), tx, simulate)
		finished = err == nil
		return newCtx, err
	}
}

func countUnpaid(err error) {
	space, code, _ := errorsmod.ABCIInfo(err, false)
	telemetry.IncrCounter(1, "tx", "failed", "unpaid", space, strconv.FormatUint(uint64(code), 10))
}

// bookPool books a transaction the policy lets through, in CheckTx only.
func (d *txPolicyDecorator) bookPool(ctx sdk.Context, book func() (func(), error)) error {
	if d.pool == nil || !ctx.IsCheckTx() {
		return nil
	}
	undo, err := book()
	if err != nil {
		return err
	}
	if booked, ok := ctx.Value(txPoolUndoKey{}).(*txPoolUndo); ok {
		booked.undo = undo
	}
	return nil
}

func (d *txPolicyDecorator) isGatewayAt(ctx sdk.Context) func(sdk.AccAddress) bool {
	at := policyContext(ctx)
	return func(signer sdk.AccAddress) bool {
		address, err := d.codec.BytesToString(signer)
		if err != nil {
			return false
		}
		_, ok := d.task.GatewayOf(at, address)
		return ok
	}
}
