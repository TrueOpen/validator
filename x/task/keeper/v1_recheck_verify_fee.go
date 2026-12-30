package keeper

import (
	"context"
	"encoding/hex"

	errorsmod "cosmossdk.io/errors"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/internal/blockstep"
	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// The verification fee of a rechecked order. The order was settled as not drawn, so
// its user paid the fee into the audit pool. If the recheck does not confirm the
// order the user gets it back, whatever becomes of the Worker's earnings.
//
// The amount is what the settlement of the order recorded as paid into the pool. It
// is paid from one place, the first that covers all of it:
//
//	the audit pool, if it owes no arrears
//	the security fund
//	nothing: it joins the arrears of the pool and is paid in their order
//
// The network fee and the protocol fee of the order are not given back with it. Both
// can be zero; what to do at other rates is not decided.

const (
	vfPaid = types.VerificationFeeRefundStatusV1_VERIFICATION_FEE_REFUND_STATUS_V1_PAID
	vfOwed = types.VerificationFeeRefundStatusV1_VERIFICATION_FEE_REFUND_STATUS_V1_OWED

	vfFromPool = types.VerificationFeeRefundSourceV1_VERIFICATION_FEE_REFUND_SOURCE_V1_AUDIT_POOL
	vfFromFund = types.VerificationFeeRefundSourceV1_VERIFICATION_FEE_REFUND_SOURCE_V1_SECURITY_FUND
)

// v1RecheckReturnsVerifyFee reports whether the user of an order whose recheck ended
// with conclusion gets the verification fee back.
func v1RecheckReturnsVerifyFee(conclusion types.AuditConclusionV1) bool {
	return conclusion == types.AuditConclusionV1_AUDIT_CONCLUSION_V1_UNVERIFIED_TIMEOUT ||
		conclusion == types.AuditConclusionV1_AUDIT_CONCLUSION_V1_MATERIAL_UNAVAILABLE ||
		v1RecheckRejected(conclusion)
}

// v1RecheckRejected reports a recheck that found the order wrong: its user gets the
// fee back like the user of an order rejected by its first audit.
func v1RecheckRejected(conclusion types.AuditConclusionV1) bool {
	return conclusion == types.AuditConclusionV1_AUDIT_CONCLUSION_V1_GRAY ||
		conclusion == types.AuditConclusionV1_AUDIT_CONCLUSION_V1_HARD_REJECT
}

// v1RecheckReturnVerifyFee gives the verification fee of an order whose audit ended
// back to its user, once, and notes it in the row, which the caller stores. It never
// stops the end of the audit: a fee that cannot be paid is owed, and a failure to
// record even that is logged and leaves the row undecided.
func (k Keeper) v1RecheckReturnVerifyFee(ctx context.Context, taskKey types.TaskKey, order *types.RecheckOrderState) {
	if order.AuditHeight == 0 || order.VerificationFeeRefundStatus != types.VerificationFeeRefundStatusV1_VERIFICATION_FEE_REFUND_STATUS_V1_UNSPECIFIED {
		return
	}
	next := *order
	if err := blockstep.Run(ctx, func(ctx context.Context) error {
		return k.v1DecideVerifyFee(ctx, taskKey, &next)
	}); err != nil {
		sdk.UnwrapSDKContext(ctx).Logger().Error("the verification fee of a rechecked order is not returned",
			"task_id", hex.EncodeToString(taskKey), "error", err.Error())
		return
	}
	*order = next
}

func (k Keeper) v1DecideVerifyFee(ctx context.Context, taskKey types.TaskKey, order *types.RecheckOrderState) error {
	meta, err := k.V1.AuditMeta.Get(ctx, taskKey)
	if err != nil || !v1RecheckReturnsVerifyFee(meta.Conclusion) {
		return err
	}
	settlement, err := k.ReadTaskSettlement(ctx, taskKey)
	if err != nil {
		return err
	}
	fee, err := types.SettledVerifyFee(settlement)
	if err != nil {
		return err
	}
	order.VerificationFeeRefund, order.VerificationFeeRefundStatus = v1AmountPointer(fee), vfPaid
	if fee == 0 {
		return nil
	}
	core, err := k.TaskCore.Get(ctx, taskKey)
	if err != nil {
		return err
	}
	paid := false
	if err := blockstep.Run(ctx, func(ctx context.Context) (err error) {
		paid, err = k.v1PayVerifyFeeNow(ctx, core, fee)
		return err
	}); err != nil {
		sdk.UnwrapSDKContext(ctx).Logger().Error("the verification fee of a rechecked order cannot be paid out; it is owed",
			"task_id", hex.EncodeToString(taskKey), "amount", fee, "error", err.Error())
		paid = false
	}
	if paid {
		return nil
	}
	order.VerificationFeeRefundStatus = vfOwed
	order.VerificationFeeArrearsSeq, err = k.v1OweVerifyFee(ctx, core, fee)
	return err
}

// v1PayVerifyFeeNow pays from the audit pool or the security fund. It reports false,
// and moves nothing, when neither covers the fee.
func (k Keeper) v1PayVerifyFeeNow(ctx context.Context, core types.TaskCoreState, fee uint64) (bool, error) {
	ledger, balance, arrears, err := k.v1PoolLedger(ctx)
	if err != nil {
		return false, err
	}
	module, source := types.AuditPoolModuleName, vfFromPool
	if arrears == 0 && balance >= fee {
		if err := k.v1SetPoolLedger(ctx, ledger, balance-fee, arrears); err != nil {
			return false, err
		}
	} else {
		hub, ok := k.v1C2Hub()
		if !ok {
			return false, nil
		}
		if covered, err := hub.DebitSecurityFund(ctx, fee); err != nil || !covered {
			return false, err
		}
		module, source = hubtypes.SecurityFundModuleName, vfFromFund
	}
	toBalance, err := k.v1RefundSession(ctx, module, core.SessionId, nil, fee)
	if err != nil {
		return false, err
	}
	return true, emitTypedEvent(ctx, &types.EventVerificationFeeRefunded{
		TaskId: v1CloneBytes(core.TaskId), SessionId: v1CloneBytes(core.SessionId), Amount: shared.NewAmount(fee),
		Source: source, ToSessionBalance: toBalance,
	})
}

// v1OweVerifyFee puts the fee into the arrears of the audit pool, with where the
// session refunds: the task and the session may be cleaned up before it is paid.
func (k Keeper) v1OweVerifyFee(ctx context.Context, core types.TaskCoreState, fee uint64) (uint64, error) {
	height, err := currentBlockHeight(ctx)
	if err != nil {
		return 0, err
	}
	sessionKey, err := sessionStoreKey(core.SessionId)
	if err != nil {
		return 0, err
	}
	stream, err := k.ReadStream(ctx, sessionKey)
	if err != nil {
		return 0, err
	}
	ledger, balance, arrears, err := k.v1PoolLedger(ctx)
	if err != nil {
		return 0, err
	}
	arrears, overflow := checkedAddUint64(arrears, fee)
	if overflow {
		return 0, errorsmod.Wrap(types.ErrInvariantBroken, "audit pool arrears overflow")
	}
	seq := ledger.NextSeq
	ledger.NextSeq++
	if err := k.V1.Arrears.Set(ctx, seq, types.VerifierArrearsState{
		Seq: seq, TaskId: v1CloneBytes(core.TaskId), SessionId: v1CloneBytes(core.SessionId),
		NetDue: shared.NewAmount(fee), MaintDue: shared.NewAmount(0), CreatedHeight: height,
		Kind: types.ArrearsKindV1_ARREARS_KIND_V1_USER_REFUND, RefundTarget: v1SessionRefundTarget(stream),
	}); err != nil {
		return 0, err
	}
	if err := k.v1SetPoolLedger(ctx, ledger, balance, arrears); err != nil {
		return 0, err
	}
	return seq, emitTypedEvent(ctx, &types.EventVerifierArrearsRecorded{
		Seq: seq, TaskId: v1CloneBytes(core.TaskId), NetDue: shared.NewAmount(fee), MaintDue: shared.NewAmount(0),
		Kind: types.ArrearsKindV1_ARREARS_KIND_V1_USER_REFUND,
	})
}

// v1PayOwedVerifyFee pays a fee out of the arrears. v1PoolPayArrears books the amount
// and removes the row. The row of the order is updated while it is still there.
func (k Keeper) v1PayOwedVerifyFee(ctx context.Context, row types.VerifierArrearsState, amount uint64) error {
	toBalance, err := k.v1RefundSession(ctx, types.AuditPoolModuleName, row.SessionId, row.RefundTarget, amount)
	if err != nil {
		return err
	}
	taskKey := types.NewTaskKey(row.TaskId)
	order, err := k.V1RC.Order.Get(ctx, taskKey)
	if err != nil && !errIsNotFound(err) {
		return err
	}
	if err == nil && order.VerificationFeeArrearsSeq == row.Seq {
		order.VerificationFeeRefundStatus = vfPaid
		if err := k.V1RC.Order.Set(ctx, taskKey, order); err != nil {
			return err
		}
	}
	return emitTypedEvent(ctx, &types.EventVerificationFeeRefunded{
		TaskId: v1CloneBytes(row.TaskId), SessionId: v1CloneBytes(row.SessionId), Amount: row.NetDue,
		Source: vfFromPool, ArrearsSeq: row.Seq, ToSessionBalance: toBalance,
	})
}

// v1VerifyFeeOfEndedOrder is the verification fee the user of an order gets back, and
// the part of it that was recorded as arrears.
func v1VerifyFeeOfEndedOrder(order types.RecheckOrderState) (returned, owed shared.Amount) {
	returned, owed = shared.NewAmount(0), shared.NewAmount(0)
	if order.VerificationFeeRefund != nil {
		returned = *order.VerificationFeeRefund
	}
	if order.VerificationFeeArrearsSeq != 0 {
		owed = returned
	}
	return returned, owed
}
