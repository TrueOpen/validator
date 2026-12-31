package app

import (
	"context"
	"errors"
	"math"
	"slices"

	"cosmossdk.io/core/address"
	storetypes "cosmossdk.io/store/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkaddress "github.com/cosmos/cosmos-sdk/types/address"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	authsigning "github.com/cosmos/cosmos-sdk/x/auth/signing"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	tasktypes "github.com/TrueOpen/node/x/task/types"
	timelocktypes "github.com/TrueOpen/node/x/timelock/types"
)

// The transaction policy (x/hub TxPolicyParamsV1) is the rule on fees that every
// block enforces. A transaction passes when one of these holds:
//
//  1. it is the inbound bridge message genesis bound to go without a fee;
//  2. it has no fee and is a duty: a single message the chain waits for from its
//     signer. Neither the signer's bond, balance and allowance nor what others
//     send matters;
//  3. it has no fee, its messages all belong to one protocol role, its signer
//     holds that role, and the role's allowance covers the gas it requests. A
//     gateway out of allowance may still send one dispatch record every few
//     blocks;
//  4. it pays at least the lowest gas price for the gas it requests, in the
//     business denom.
//
// The same code decides in the mempool, in a block and in a simulation. The
// lookups for 2 and 3 cost a fixed amount of gas that depends on the message
// types only, so a simulation consumes the gas the block will.
//
// While the policy is off, which is the default, a transaction takes the path it
// took before the policy existed (v1FeeExemptionDecorator), gas included.

const (
	txPolicyDutyLookupGas  = storetypes.Gas(30_000)
	txPolicyQuotaLookupGas = storetypes.Gas(20_000)
)

type txPolicyHub interface {
	TxPolicy(ctx context.Context) (hubtypes.TxPolicyState, error)
	GetHubParams(ctx sdk.Context) hubtypes.HubParamsSnapshot
	ChallengeQuotaHolder(ctx context.Context, signer string) (string, bool)
	ChargeProtocolQuota(ctx context.Context, params hubtypes.TxPolicyParamsV1, kind hubtypes.ProtocolQuotaBucketKind, holder string, gas uint64) (bool, error)
	UseGatewayReserve(ctx context.Context, params hubtypes.TxPolicyParamsV1, holder string) (bool, error)
	RefundProtocolQuota(ctx context.Context, params hubtypes.TxPolicyParamsV1, kind hubtypes.ProtocolQuotaBucketKind, holder string, gas uint64) error
	nodeUpkeepState
}

type txPolicyTask interface {
	OpenDuty(ctx context.Context, msg sdk.Msg) (string, bool)
	GatewayOf(ctx context.Context, signer string) (string, bool)
	dispatchClaimState
}

// policyDuties adds the duty of a validator to those of x/task.
type policyDuties struct {
	txPolicyTask
	emergency interface {
		EmergencyDuty(ctx context.Context, msg *timelocktypes.MsgSignEmergencyUpgrade) (string, bool)
	}
}

func (d policyDuties) OpenDuty(ctx context.Context, msg sdk.Msg) (string, bool) {
	if sign, ok := msg.(*timelocktypes.MsgSignEmergencyUpgrade); ok {
		return d.emergency.EmergencyDuty(ctx, sign)
	}
	return d.txPolicyTask.OpenDuty(ctx, msg)
}

type txPolicyCustody interface {
	SentByOperator(ctx context.Context, msg sdk.Msg) bool
	// UrgentFor tells the operations of a custody account that cannot wait, such as
	// tightening its limits, from the others. It returns the account and how many of
	// its members must agree.
	UrgentFor(ctx context.Context, msg sdk.Msg) (custodyID uint64, threshold uint32, urgent bool)
}

type txPolicyDecorator struct {
	hub     txPolicyHub
	task    txPolicyTask
	custody txPolicyCustody
	codec   address.Codec
	// bridgeBootstrap recognizes the transaction of rule 1.
	bridgeBootstrap func(sdk.Context, sdk.Tx) bool
	// whileOff is what runs while the policy is off.
	whileOff sdk.AnteDecorator
	// pool limits what waits in this node's mempool.
	pool *txPolicyPool
}

const (
	gatewayQuota   = hubtypes.ProtocolQuotaBucketKind_PROTOCOL_QUOTA_BUCKET_KIND_GATEWAY
	challengeQuota = hubtypes.ProtocolQuotaBucketKind_PROTOCOL_QUOTA_BUCKET_KIND_CHALLENGE
	custodyQuota   = hubtypes.ProtocolQuotaBucketKind_PROTOCOL_QUOTA_BUCKET_KIND_CUSTODY
)

// txPolicyQuotas maps each message sent from an allowance to that allowance.
var txPolicyQuotas = func() map[string]hubtypes.ProtocolQuotaBucketKind {
	quotas := map[string]hubtypes.ProtocolQuotaBucketKind{}
	for kind, urls := range map[hubtypes.ProtocolQuotaBucketKind][]string{
		gatewayQuota: hubtypes.GatewayQuotaMsgTypeURLs, challengeQuota: hubtypes.ChallengeQuotaMsgTypeURLs, custodyQuota: hubtypes.CustodyFeeBypassTypeURLs,
	} {
		for _, url := range urls {
			quotas[url] = kind
		}
	}
	return quotas
}()

func isDutyMsg(url string) bool {
	return slices.Contains(hubtypes.NodeDutyMsgTypeURLs, url) || slices.Contains(hubtypes.GatewayDutyMsgTypeURLs, url) ||
		slices.Contains(hubtypes.ValidatorDutyMsgTypeURLs, url)
}

// txStanding is what the chain knows about a transaction besides its fee.
type txStanding struct {
	// duty names the duty the transaction fulfills, empty if none.
	duty string
	// quota and holder are the allowance its messages belong to, if the signer
	// holds the role.
	quota  hubtypes.ProtocolQuotaBucketKind
	holder string
	// urgent is set for the urgent operations of one custody account. They have an
	// allowance of their own, under a holder derived from the member.
	urgent *urgentOperation
	// upkeep is set for the message a node keeps its own standing with. These have an
	// allowance of their own too, under a holder derived from the node.
	upkeep bool
	// maxGas is the limit that comes with the duty or the role.
	maxGas uint64
	// disabled: the policy makes these messages pay.
	disabled bool
}

type urgentOperation struct {
	custodyID uint64
	threshold uint32
}

// quotaCharge is what a transaction took from an allowance. It travels in the
// context from the ante handler to the post handler.
type quotaCharge struct {
	params  hubtypes.TxPolicyParamsV1
	kind    hubtypes.ProtocolQuotaBucketKind
	holder  string
	gas     uint64
	outcome shared.TxOutcome
}

type quotaChargeKey struct{}

// openDutyKey carries the duty of a transaction to the post handler.
type openDutyKey struct{}

func (d *txPolicyDecorator) AnteHandle(ctx sdk.Context, tx sdk.Tx, simulate bool, next sdk.AnteHandler) (sdk.Context, error) {
	if ctx.BlockHeight() == 0 {
		return d.whileOff.AnteHandle(ctx, tx, simulate, next)
	}
	policy, err := d.hub.TxPolicy(unmetered(ctx))
	if err != nil {
		return ctx, err
	}
	if !policy.Params.Enabled() {
		return d.whileOff.AnteHandle(ctx, tx, simulate, next)
	}
	return d.enforce(ctx, tx, simulate, policy.Params, next)
}

func (d *txPolicyDecorator) enforce(ctx sdk.Context, tx sdk.Tx, simulate bool, params hubtypes.TxPolicyParamsV1, next sdk.AnteHandler) (sdk.Context, error) {
	feeTx, ok := tx.(sdk.FeeTx)
	if !ok {
		return ctx, sdkerrors.ErrTxDecode.Wrap("Tx must be a FeeTx")
	}
	gas, fee := feeTx.GetGas(), feeTx.GetFee()
	standing := d.standing(ctx, tx, params)
	if simulate {
		return next(ctx, tx, simulate)
	}
	if fee.IsZero() {
		charge, free, err := d.withoutFee(ctx, tx, gas, standing, params)
		if err != nil {
			return ctx, err
		}
		if free {
			if !standing.upkeep { // withoutFee booked it
				if err := d.bookFree(ctx, standing, charge, gas); err != nil {
					return ctx, err
				}
			}
			if charge != nil {
				ctx = shared.WithTxOutcome(ctx.WithValue(quotaChargeKey{}, charge), &charge.outcome)
			}
			// This node's own lowest price does not apply either.
			localPrice := ctx.MinGasPrices()
			if standing.duty != "" {
				ctx = ctx.WithValue(openDutyKey{}, standing.duty)
			}
			newCtx, err := next(ctx.WithMinGasPrices(sdk.DecCoins{}), tx, simulate)
			// The signatures are valid. Until its message has run, the duty counts
			// as failed.
			if err == nil && standing.duty != "" && d.pool != nil && ctx.ExecMode() == sdk.ExecModeFinalize {
				d.pool.dutyStarted(ctx, standing.duty)
			}
			return newCtx.WithMinGasPrices(localPrice), err
		}
	}
	if err := d.requireFee(ctx, gas, fee, params); err != nil {
		return ctx, err
	}
	// These limits go by the message types, not by the signer's role: a role can
	// end in the block the transaction is in, and it would then fail there without
	// paying.
	msgs := tx.GetMsgs()
	quota := quotaOf(msgs)
	_, _, limit := params.Quota(quota)
	limit = max(limit, params.MaxOrdinaryTxGas)
	gatewayMsgs := quota == gatewayQuota
	if len(msgs) == 1 && isDutyMsg(sdk.MsgTypeURL(msgs[0])) {
		limit = max(limit, params.DutyGasCap(sdk.MsgTypeURL(msgs[0])))
		gatewayMsgs = gatewayMsgs || slices.Contains(hubtypes.GatewayDutyMsgTypeURLs, sdk.MsgTypeURL(msgs[0]))
	}
	if gas > limit {
		return ctx, sdkerrors.ErrInvalidGasLimit.Wrapf("the transaction requests %d gas; at most %d is allowed", gas, limit)
	}
	if size := uint64(len(ctx.TxBytes())); size > params.MaxOrdinaryTxBytes && !gatewayMsgs {
		return ctx, sdkerrors.ErrTxTooLarge.Wrapf("the transaction has %d bytes; at most %d are allowed", size, params.MaxOrdinaryTxBytes)
	}
	if err := d.bookPool(ctx, func() (func(), error) { return d.pool.admitPaid(ctx, tx, d.isGatewayAt(ctx)) }); err != nil {
		return ctx, err
	}
	newCtx, err := next(ctx, tx, simulate)
	if d.pool != nil && ctx.ExecMode() == sdk.ExecModeFinalize && errors.Is(err, sdkerrors.ErrInsufficientFunds) {
		d.pool.feeUnpaid(ctx, feeTx.FeePayer(), d.isGatewayAt(ctx))
	}
	return newCtx, err
}

// bookFree books a transaction that needs no fee in this node's mempool. The
// bridge message of genesis is neither a duty nor in an allowance.
func (d *txPolicyDecorator) bookFree(ctx sdk.Context, standing txStanding, charge *quotaCharge, gas uint64) error {
	if d.pool == nil {
		return nil
	}
	switch {
	case standing.duty != "":
		return d.bookPool(ctx, func() (func(), error) { return d.pool.admitDuty(ctx, standing.duty) })
	case standing.urgent != nil:
		return d.bookPool(ctx, func() (func(), error) { return d.pool.admitUrgent(ctx, *standing.urgent, standing.holder) })
	case standing.upkeep:
		return d.bookPool(ctx, func() (func(), error) { return d.pool.admitUpkeep(ctx, standing.holder, gas) })
	case charge != nil || standing.quota != 0:
		return d.bookPool(ctx, func() (func(), error) { return d.pool.admitQuota(ctx, standing.quota, standing.holder, gas) })
	}
	return nil
}

// requireFee keeps the wording of the SDK's own check: clients read the amount
// after "required:".
func (d *txPolicyDecorator) requireFee(ctx sdk.Context, gas uint64, fee sdk.Coins, params hubtypes.TxPolicyParamsV1) error {
	denom := d.hub.GetHubParams(unmetered(ctx)).BusinessDenom
	required := sdk.NewCoin(denom, params.RequiredFee(gas))
	if len(fee) != 1 || fee[0].Denom != denom || fee[0].Amount.LT(required.Amount) {
		return sdkerrors.ErrInsufficientFee.Wrapf("insufficient fees; got: %s required: %s", fee, required)
	}
	return nil
}

// quotaOf returns the allowance all the messages belong to, 0 if there is none.
func quotaOf(msgs []sdk.Msg) hubtypes.ProtocolQuotaBucketKind {
	if len(msgs) == 0 || len(msgs) > hubtypes.MaxTxPolicyExemptMsgs {
		return 0
	}
	quota := txPolicyQuotas[sdk.MsgTypeURL(msgs[0])]
	for _, msg := range msgs[1:] {
		if txPolicyQuotas[sdk.MsgTypeURL(msg)] != quota {
			return 0
		}
	}
	return quota
}

// standing looks up the duty or role behind a transaction. It charges the gas of
// the lookup before it reads anything.
func (d *txPolicyDecorator) standing(ctx sdk.Context, tx sdk.Tx, params hubtypes.TxPolicyParamsV1) txStanding {
	msgs := tx.GetMsgs()
	dutyMsg, quota := len(msgs) == 1 && isDutyMsg(sdk.MsgTypeURL(msgs[0])), quotaOf(msgs)
	if dutyMsg {
		ctx.GasMeter().ConsumeGas(txPolicyDutyLookupGas, "duty lookup")
	}
	if quota != 0 {
		ctx.GasMeter().ConsumeGas(txPolicyQuotaLookupGas, "role lookup")
	}
	if !dutyMsg && quota == 0 {
		return txStanding{}
	}
	signer, ok := d.onlySigner(tx)
	if !ok {
		return txStanding{}
	}
	at := policyContext(ctx)
	if dutyMsg {
		if duty, open := d.task.OpenDuty(at, msgs[0]); open {
			return txStanding{duty: duty + "/" + signer, maxGas: params.DutyGasCap(sdk.MsgTypeURL(msgs[0]))}
		}
	}
	var holder string
	var urgent *urgentOperation
	upkeep := slices.ContainsFunc(msgs, isUpkeepMsg)
	switch quota {
	case gatewayQuota:
		holder, ok = d.task.GatewayOf(at, signer)
		if ok {
			upkeep = false // a gateway renews for many nodes
		} else if upkeep {
			quota = challengeQuota
			holder, ok = d.upkeepHolder(at, signer, msgs)
		}
	case challengeQuota:
		if upkeep {
			holder, ok = d.upkeepHolder(at, signer, msgs)
			break
		}
		holder, ok = d.hub.ChallengeQuotaHolder(at, signer)
		ok = ok && freeOnlyWhenDue(at, d.task, tx)
	case custodyQuota:
		holder, ok = signer, true
		for _, msg := range msgs {
			ok = ok && d.custody.SentByOperator(at, msg)
		}
		if ok {
			if urgent = d.urgentOperation(at, msgs); urgent != nil {
				holder, ok = d.derivedHolder("urgent-custody", signer)
			}
		}
	default:
		ok = false
	}
	if !ok {
		return txStanding{}
	}
	disabled := slices.ContainsFunc(msgs, func(msg sdk.Msg) bool {
		return slices.Contains(params.DisabledExemptTypeUrls, sdk.MsgTypeURL(msg))
	})
	_, _, maxGas := params.Quota(quota)
	return txStanding{quota: quota, holder: holder, urgent: urgent, upkeep: upkeep, maxGas: maxGas, disabled: disabled}
}

// minFreeClaimGas is the least gas of a compensation claim without a fee, and of every other
// message that is checked before it goes without one, which bounds how many of them an
// allowance covers. A claim uses more.
const minFreeClaimGas = 100_000

// maxFreePauseGas is the most gas of a request to stop or resume orders without a fee. Those
// after the first in a block are refused there and pay nothing, but take room from others.
const maxFreePauseGas = 500_000

type dispatchClaimState interface {
	hubtypes.TaskSafetyWindowProvider
	DispatchClaimDue(ctx context.Context, msg *tasktypes.MsgClaimDispatchCompensation) bool
	WorkerServicePauseDue(ctx context.Context, msg *tasktypes.MsgSetWorkerServicePause) bool
}

// nodeUpkeepState is what x/hub knows of the messages a node keeps its own standing with.
type nodeUpkeepState interface {
	ModelSupportRenewalDue(ctx context.Context, msg *hubtypes.MsgBatchConfirmModelSupport) bool
	ModelSupportWithdrawalDue(ctx context.Context, windows hubtypes.TaskSafetyWindowProvider, msg *hubtypes.MsgWithdrawModelSupport) bool
	VerifierReactivationDue(ctx context.Context, windows hubtypes.TaskSafetyWindowProvider, msg *hubtypes.MsgReactivateVerifier) bool
}

// freeOnlyWhenDue checks a compensation claim, and a request to stop or resume the orders of a
// Worker, before it goes without a fee: it is alone in its transaction, and the chain would
// carry it out at the height of ctx. One that is refused or changes nothing needs a fee. Any
// other transaction passes. It reads without gas.
func freeOnlyWhenDue(at sdk.Context, state dispatchClaimState, tx sdk.Tx) bool {
	msgs := tx.GetMsgs()
	for _, msg := range msgs {
		var due func() bool
		maxGas := uint64(math.MaxUint64)
		switch msg := msg.(type) {
		case *tasktypes.MsgClaimDispatchCompensation:
			due = func() bool { return state.DispatchClaimDue(at, msg) }
		case *tasktypes.MsgSetWorkerServicePause:
			due, maxGas = func() bool { return state.WorkerServicePauseDue(at, msg) }, maxFreePauseGas
		default:
			continue
		}
		feeTx, ok := tx.(sdk.FeeTx)
		return ok && len(msgs) == 1 && feeTx.GetGas() >= minFreeClaimGas && feeTx.GetGas() <= maxGas && due()
	}
	return true
}

// isUpkeepMsg names the messages a node keeps its own standing with: the renewal and the
// withdrawal of its model support, and a Checker's return after a suspension.
func isUpkeepMsg(msg sdk.Msg) bool {
	switch msg.(type) {
	case *hubtypes.MsgBatchConfirmModelSupport, *hubtypes.MsgWithdrawModelSupport, *hubtypes.MsgReactivateVerifier:
		return true
	}
	return false
}

// upkeepDue reports whether the chain would carry out an upkeep message now and it would change
// something. Only then does it go without a fee. It runs the message in a cache with the gas the
// transaction has left, so it costs a node no more than the message itself.
func upkeepDue(ctx sdk.Context, windows hubtypes.TaskSafetyWindowProvider, node nodeUpkeepState, msg sdk.Msg) (due bool) {
	defer func() {
		switch failure := recover().(type) {
		case nil:
		case storetypes.ErrorOutOfGas, storetypes.ErrorGasOverflow:
			due = false
		default:
			panic(failure)
		}
	}()
	at := policyContext(ctx).WithGasMeter(storetypes.NewGasMeter(ctx.GasMeter().GasRemaining()))
	switch msg := msg.(type) {
	case *hubtypes.MsgBatchConfirmModelSupport:
		return node.ModelSupportRenewalDue(at, msg)
	case *hubtypes.MsgWithdrawModelSupport:
		return node.ModelSupportWithdrawalDue(at, windows, msg)
	case *hubtypes.MsgReactivateVerifier:
		return node.VerifierReactivationDue(at, windows, msg)
	}
	return false
}

// upkeepHolder names the allowance of the upkeep messages of the node behind signer. It has the
// size of the one for challenges and claims, and neither can use up the other. An upkeep message
// is alone in its transaction.
func (d *txPolicyDecorator) upkeepHolder(at sdk.Context, signer string, msgs []sdk.Msg) (string, bool) {
	if len(msgs) != 1 {
		return "", false
	}
	node, ok := d.hub.ChallengeQuotaHolder(at, signer)
	if !ok {
		return "", false
	}
	return d.derivedHolder("node-upkeep", node)
}

// urgentOperation returns the custody account all the messages are urgent for,
// nil if there is no single one.
func (d *txPolicyDecorator) urgentOperation(ctx sdk.Context, msgs []sdk.Msg) *urgentOperation {
	var operation *urgentOperation
	for _, msg := range msgs {
		id, threshold, urgent := d.custody.UrgentFor(ctx, msg)
		if !urgent || (operation != nil && operation.custodyID != id) {
			return nil
		}
		operation = &urgentOperation{custodyID: id, threshold: threshold}
	}
	return operation
}

// derivedHolder names a second allowance of an account, for one purpose: what else the
// account sends cannot use it up, and no other account can.
func (d *txPolicyDecorator) derivedHolder(purpose, member string) (string, bool) {
	raw, err := d.codec.StringToBytes(member)
	if err != nil {
		return "", false
	}
	holder, err := d.codec.BytesToString(sdkaddress.Module("tx-policy", []byte(purpose), raw)[:len(raw)])
	return holder, err == nil
}

func (d *txPolicyDecorator) onlySigner(tx sdk.Tx) (string, bool) {
	feeTx, ok := tx.(sdk.FeeTx)
	if !ok || len(feeTx.FeeGranter()) != 0 {
		return "", false
	}
	sigTx, ok := tx.(authsigning.SigVerifiableTx)
	if !ok {
		return "", false
	}
	signers, err := sigTx.GetSigners()
	if err != nil || len(signers) != 1 {
		return "", false
	}
	signer, err := d.codec.BytesToString(signers[0])
	return signer, err == nil
}

// withoutFee decides whether a transaction without a fee passes, and takes its
// gas from the allowance it belongs to.
func (d *txPolicyDecorator) withoutFee(ctx sdk.Context, tx sdk.Tx, gas uint64, standing txStanding, params hubtypes.TxPolicyParamsV1) (*quotaCharge, bool, error) {
	if d.bridgeBootstrap(unmetered(ctx), tx) {
		return nil, true, nil
	}
	if gas == 0 || gas > standing.maxGas {
		return nil, false, nil
	}
	if standing.duty != "" {
		return nil, true, nil
	}
	if standing.quota == 0 || standing.disabled {
		return nil, false, nil
	}
	at := policyContext(ctx)
	if standing.upkeep {
		// The message is tried last: not without allowance, nor while the mempool has no place.
		if gas < minFreeClaimGas {
			return nil, false, nil
		}
		cacheCtx, write := at.CacheContext()
		if charged, err := d.hub.ChargeProtocolQuota(cacheCtx, params, standing.quota, standing.holder, gas); err != nil || !charged {
			return nil, false, err
		}
		if err := d.bookFree(ctx, standing, nil, gas); err != nil {
			return nil, false, err
		}
		if !upkeepDue(ctx, d.task, d.hub, tx.GetMsgs()[0]) {
			return nil, false, nil
		}
		write()
		return &quotaCharge{params: params, kind: standing.quota, holder: standing.holder, gas: gas}, true, nil
	}
	charged, err := d.hub.ChargeProtocolQuota(at, params, standing.quota, standing.holder, gas)
	if err != nil {
		return nil, false, err
	}
	if charged {
		return &quotaCharge{params: params, kind: standing.quota, holder: standing.holder, gas: gas}, true, nil
	}
	if msgs := tx.GetMsgs(); standing.quota == gatewayQuota && len(msgs) == 1 && sdk.MsgTypeURL(msgs[0]) == recordDispatchURL {
		reserved, err := d.hub.UseGatewayReserve(at, params, standing.holder)
		return nil, reserved, err
	}
	return nil, false, nil
}

const recordDispatchURL = "/task.v1.MsgRecordDispatch"

// settleAfter settles a transaction whose messages ran and succeeded in a block.
// The post handler also runs in the mempool, where no message ran.
func (d *txPolicyDecorator) settleAfter(ctx sdk.Context, tx sdk.Tx, simulate, success bool) {
	if !success || simulate || ctx.ExecMode() != sdk.ExecModeFinalize {
		return
	}
	if duty, ok := ctx.Value(openDutyKey{}).(string); ok && d.pool != nil {
		d.pool.dutyDone(duty)
	}
	d.settle(ctx, tx)
}

// settle returns the unused part of an allowance after the messages of a
// transaction ran in a block. The transaction already succeeded, so nothing that
// goes wrong here may undo it, and it consumes no gas.
func (d *txPolicyDecorator) settle(ctx sdk.Context, tx sdk.Tx) {
	charge, ok := ctx.Value(quotaChargeKey{}).(*quotaCharge)
	if !ok {
		return
	}
	refund := charge.refund(ctx.GasMeter().GasConsumed(), len(tx.GetMsgs()))
	if refund == 0 {
		return
	}
	cacheCtx, write := unmetered(ctx).CacheContext()
	if err := d.hub.RefundProtocolQuota(cacheCtx, charge.params, charge.kind, charge.holder, refund); err != nil {
		ctx.Logger().Error("protocol allowance not returned", "holder", charge.holder, "err", err)
		return
	}
	write()
}

// refund is the gas requested, or 1.5 times the gas used if that is less, in the
// proportion of the items that changed something. A message that did not report
// counts as one item that changed nothing.
func (c *quotaCharge) refund(gasUsed uint64, msgs int) uint64 {
	total := c.outcome.Total + msgs - c.outcome.Messages
	if total <= 0 || c.outcome.Applied <= 0 {
		return 0
	}
	base := min(c.gas, gasUsed+gasUsed/2)
	// Below 2^40 gas and a few thousand items: no overflow.
	return base * uint64(c.outcome.Applied) / uint64(total)
}

func unmetered(ctx sdk.Context) sdk.Context {
	return ctx.WithGasMeter(storetypes.NewInfiniteGasMeter())
}

// policyContext is the context of a lookup. The mempool and a simulation look at
// the block the transaction can be in, which is the next one.
func policyContext(ctx sdk.Context) sdk.Context {
	at := unmetered(ctx)
	if ctx.IsCheckTx() {
		at = at.WithBlockHeight(ctx.BlockHeight() + 1)
	}
	return at
}

// postHandler reimburses and returns allowances once the messages ran.
func (app *App) postHandler(ctx sdk.Context, tx sdk.Tx, simulate, success bool) (sdk.Context, error) {
	newCtx, err := app.taskGasPostHandler(ctx, tx, simulate, success)
	if err == nil {
		app.txPolicy.settleAfter(newCtx, tx, simulate, success)
	}
	return newCtx, err
}
