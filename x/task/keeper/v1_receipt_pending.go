package keeper

import (
	"context"

	"cosmossdk.io/collections"
	errorsmod "cosmossdk.io/errors"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/TrueOpen/wire/dispatch"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// Receipts that wait for the recording Task Builder (receipt_pending_blocks).
//
// A receipt of a delivered file that the Worker submits after the Task Builders'
// window, and a text receipt over the period's quota of unchecked ones, waits in
// the slow receipt queue:
//
//	PENDING ──the recording Task Builder's check──► CONFIRMED: drawn like any other
//	   ├──── it states that no output reached it ──► NOT_RECEIVED: refunded at once
//	   └──── nothing until slow_due_height ────────► LAPSED: refunded
//
// A refunded one was never drawn: nobody is paid for it and nobody is at fault.
// While it waits it is no member of the Worker's batch, no unchecked receipt of
// the quota and no receipt of the revenue tree.

const (
	receiptPending     = types.ReceiptConfirmationV1_RECEIPT_CONFIRMATION_V1_PENDING
	receiptConfirmed   = types.ReceiptConfirmationV1_RECEIPT_CONFIRMATION_V1_CONFIRMED
	receiptNotReceived = types.ReceiptConfirmationV1_RECEIPT_CONFIRMATION_V1_NOT_RECEIVED
	receiptLapsed      = types.ReceiptConfirmationV1_RECEIPT_CONFIRMATION_V1_LAPSED
)

// receiptWaitEnd is when the wait of a receipt accepted at height ends: wait
// blocks later, and not before the inference deadline, which a receipt that
// nobody submitted would have had, but at most ReceiptPendingMaximum. An outage
// during the wait moves the end like that of any other window
// (v1WorkerSideExtension), by outage_extension_max_blocks at most.
func receiptWaitEnd(height, wait, inferDeadline uint64) (uint64, error) {
	due, overflow := checkedHeightAdd(height, wait)
	limit, limitOverflow := checkedHeightAdd(height, types.ReceiptPendingMaximum)
	if overflow || limitOverflow || wait == 0 {
		return 0, errorsmod.Wrap(types.ErrInvariantBroken, "the wait of a receipt has no end")
	}
	return min(max(due, inferDeadline), limit), nil
}

// v1StartReceiptWait files a receipt that waits.
func (k Keeper) v1StartReceiptWait(ctx context.Context, taskKey types.TaskKey, meta *types.TaskAuditMetaState, height uint64, params types.TaskParamsV1) error {
	assignment, err := k.ReadTaskAssignment(ctx, taskKey)
	if err != nil {
		return errorsmod.Wrap(types.ErrInvariantBroken, "V1 worker assignment is unavailable")
	}
	due, err := receiptWaitEnd(height, params.Verification.ReceiptPendingBlocks, assignment.InferDeadlineHeight)
	if err != nil {
		return err
	}
	clock, _, err := k.v1Clock(ctx)
	if err != nil {
		return err
	}
	meta.ReceiptConfirmation = receiptPending
	meta.BillingStatus = types.BillingCheckStatusV1_BILLING_CHECK_STATUS_V1_UNCHECKED_SLOW
	meta.SlowDueHeight = due
	meta.WindowStartPausedClock = clock.CumulativePausedBlocks
	if err := k.V1.SlowReceiptDue.Set(ctx, types.NewDeadlineIndexKey(meta.SlowDueHeight, taskKey)); err != nil {
		return err
	}
	// The Worker's other earnings of the period do not wait with it.
	if params.Verification.FreezeOn() {
		return k.detachOpenOrder(ctx, taskKey, height)
	}
	return k.closeWorkerBatchTask(ctx, taskKey, 0, false,
		types.WorkerBatchStatusV1_WORKER_BATCH_STATUS_V1_UNSPECIFIED, false, height)
}

// v1CheckWaitingReceipt applies a Task Builder's check to a receipt that waits.
// ended reports that there is nothing left to do: the check counts for nothing,
// or the task was refunded. Otherwise the receipt is confirmed and the caller
// records the billing check.
func (k Keeper) v1CheckWaitingReceipt(ctx context.Context, taskKey types.TaskKey, meta *types.TaskAuditMetaState, attest v1ReceiptAttestation, height uint64) (ended bool, mutation shared.MutationStatusV1, err error) {
	gateway, _, err := k.taskGateway(ctx, taskKey)
	if err != nil {
		return false, 0, err
	}
	if gateway == "" || attest.builder != gateway {
		// Nothing is written: the recording Task Builder's check may still come.
		return true, shared.MutationStatusV1_MUTATION_STATUS_V1_NOOP, nil
	}
	switch attest.delivery {
	case types.ReceiptDeliveryCheckV1_RECEIPT_DELIVERY_CHECK_V1_OUTPUT_HELD:
		infer, err := k.ReadInferReceipt(ctx, taskKey)
		if err != nil {
			return false, 0, errorsmod.Wrap(types.ErrInvalidBillingCheck, "task receipt is unavailable")
		}
		if err := attest.validate(infer.GeneratedTokenCount); err != nil {
			return false, 0, err
		}
		meta.ReceiptConfirmation = receiptConfirmed
		// The later windows of the Worker have their whole outage allowance.
		meta.OutageExtUsed = 0
		return false, 0, k.v1CountReceiptOutcome(ctx, taskKey, *meta)
	case types.ReceiptDeliveryCheckV1_RECEIPT_DELIVERY_CHECK_V1_OUTPUT_NOT_RECEIVED:
		if !attest.unset() {
			return false, 0, errorsmod.Wrap(types.ErrInvalidBillingCheck, "OUTPUT_NOT_RECEIVED carries no billing check")
		}
		if meta.OutputConfirmedByGateway {
			return false, 0, errorsmod.Wrap(types.ErrInvalidBillingCheck, "the Task Builder confirmed that it stored the output")
		}
		if err := k.V1.SlowReceiptDue.Remove(ctx, types.NewDeadlineIndexKey(meta.SlowDueHeight, taskKey)); err != nil {
			return false, 0, err
		}
		return true, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, k.v1RefundWaitingReceipt(ctx, taskKey, meta, receiptNotReceived, height)
	default:
		return false, 0, errorsmod.Wrap(types.ErrInvalidBillingCheck, "the check of a waiting receipt states whether the output was held")
	}
}

// v1RefundWaitingReceipt ends the wait of a receipt without a check. The caller
// has removed its queue row.
func (k Keeper) v1RefundWaitingReceipt(ctx context.Context, taskKey types.TaskKey, meta *types.TaskAuditMetaState, how types.ReceiptConfirmationV1, height uint64) error {
	if err := k.v1LeaveTaskQueue(ctx, taskKey, meta, types.V1QueueKindV1_V1_QUEUE_KIND_V1_SLOW_RECEIPT); err != nil {
		return err
	}
	meta.ReceiptConfirmation, meta.SlowDueHeight = how, 0
	meta.Conclusion = types.AuditConclusionV1_AUDIT_CONCLUSION_V1_RECEIPT_UNCONFIRMED
	if err := k.v1SettleConcluded(ctx, taskKey, meta, false, 0, nil, height); err != nil {
		return err
	}
	// Neither a success nor a reject of the Worker: its dispatch is uncounted.
	k.notePerformance(ctx, "unconfirmed receipt", func(ctx context.Context) error {
		core, err := k.TaskCore.Get(ctx, taskKey)
		if err != nil {
			return err
		}
		bucket, _, err := k.taskPerformanceBucket(ctx, core.ModelId, core.ProfileVersion)
		if err != nil {
			return err
		}
		return k.hubKeeper.RevokeWorkerDispatch(ctx, meta.Worker, bucket, meta.RecordHeight)
	})
	return k.v1CountReceiptOutcome(ctx, taskKey, *meta)
}

// v1NoteOutputConfirmation records that the recording Task Builder confirmed the
// storage of the output of a receipt that waits. A confirmation that does not
// verify is ignored: the receipt stands without it.
func (k Keeper) v1NoteOutputConfirmation(ctx context.Context, taskKey types.TaskKey, sessionID []byte, receipt types.InferReceiptV3, confirmation *types.OutputStorageConfirmationV1) error {
	if confirmation == nil {
		return nil
	}
	meta, err := k.V1.AuditMeta.Get(ctx, taskKey)
	if err != nil || meta.ReceiptConfirmation != receiptPending {
		return err
	}
	gateway, _, err := k.taskGateway(ctx, taskKey)
	if err != nil {
		return err
	}
	if err := k.verifyOutputConfirmation(ctx, gateway, sessionID, receipt, *confirmation); err != nil {
		sdk.UnwrapSDKContext(ctx).Logger().Debug("output storage confirmation ignored", "error", err.Error())
		return nil
	}
	meta.OutputConfirmedByGateway = true
	return k.V1.AuditMeta.Set(ctx, taskKey, meta)
}

func (k Keeper) verifyOutputConfirmation(ctx context.Context, gateway string, sessionID []byte, receipt types.InferReceiptV3, confirmation types.OutputStorageConfirmationV1) error {
	digest, err := types.OutputStorageConfirmationDigest(sdkChainID(ctx), gateway, sessionID, receipt, confirmation)
	if err != nil {
		return err
	}
	binding, err := k.hubKeeper.GetDispatchServiceProofKey(ctx, shared.ParticipantType_PARTICIPANT_TYPE_BUILDER, gateway)
	if err != nil {
		return err
	}
	if binding.OperatorAddress != gateway || (binding.PreviousRevoked && binding.PreviousAuthorizationNonce == confirmation.ServiceAuthorizationNonce) {
		return errorsmod.Wrap(types.ErrInvalidSignature, "the Task Builder's key is unavailable or revoked")
	}
	key, err := binding.ResolveProofKey(confirmation.ServiceAuthorizationNonce)
	if err != nil {
		return err
	}
	if key.RevokedHeight != 0 || (key.Status != dispatch.ProofKeyActive && key.Status != dispatch.ProofKeyPrevious) {
		return errorsmod.Wrap(types.ErrInvalidSignature, "the Task Builder's key is revoked")
	}
	return dispatch.VerifyDigestSignature(key.PublicKey, digest[:], confirmation.ServiceSignature)
}

// ---- counts per gateway ------------------------------------------------------

func (k Keeper) v1GatewayPeriodKey(ctx context.Context, taskKey types.TaskKey, period uint64) (string, collections.Pair[types.AddrKey, uint64], bool, error) {
	gateway, _, err := k.taskGateway(ctx, taskKey)
	if err != nil || gateway == "" {
		return "", collections.Pair[types.AddrKey, uint64]{}, false, err
	}
	raw, err := k.sessionAddressToStore("builder_operator_address", gateway)
	return gateway, v1ActorPeriodKey(raw, period), err == nil, err
}

// v1CountReceipt counts an accepted receipt for the gateway that recorded the
// order.
func (k Keeper) v1CountReceipt(ctx context.Context, taskKey types.TaskKey, meta types.TaskAuditMetaState, height uint64, params types.TaskParamsV1) error {
	if !params.Verification.ReceiptWindowOn() {
		return nil
	}
	gateway, key, found, err := k.v1GatewayPeriodKey(ctx, taskKey, meta.DispatchPeriod)
	if err != nil || !found {
		return err
	}
	row, err := k.V1.GatewayReceipts.Get(ctx, key)
	if errIsNotFound(err) {
		row = types.GatewayReceiptCountState{BuilderAddress: gateway, Period: meta.DispatchPeriod}
		err = k.v1ScheduleBuilderPrune(ctx, key, height, params)
	}
	if err != nil {
		return err
	}
	row.Receipts++
	if meta.ReceiptConfirmation == receiptPending {
		row.WorkerSubmitted++
	}
	return k.V1.GatewayReceipts.Set(ctx, key, row)
}

// v1CountReceiptOutcome counts how the wait of a receipt ended. A period whose
// counts were removed meanwhile stays removed.
func (k Keeper) v1CountReceiptOutcome(ctx context.Context, taskKey types.TaskKey, meta types.TaskAuditMetaState) error {
	_, key, found, err := k.v1GatewayPeriodKey(ctx, taskKey, meta.DispatchPeriod)
	if err != nil || !found {
		return err
	}
	row, err := k.V1.GatewayReceipts.Get(ctx, key)
	if errIsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	switch meta.ReceiptConfirmation {
	case receiptConfirmed:
		row.Confirmed++
	case receiptNotReceived:
		row.NotReceived++
	case receiptLapsed:
		row.Lapsed++
	default:
		return nil
	}
	return k.V1.GatewayReceipts.Set(ctx, key, row)
}

// GatewayReceiptCounts returns the counts of one gateway, oldest period first.
func (q *queryServer) GatewayReceiptCounts(ctx context.Context, req *types.QueryGatewayReceiptCountsRequest) (*types.QueryGatewayReceiptCountsResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "request is required")
	}
	raw, err := q.k.sessionAddressToStore("builder_address", req.BuilderAddress)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	iter, err := q.k.V1.GatewayReceipts.Iterate(ctx, collections.NewPrefixedPairRange[types.AddrKey, uint64](raw))
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	counts, err := iter.Values()
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	return &types.QueryGatewayReceiptCountsResponse{Counts: counts}, nil
}
