package keeper

import (
	"context"

	"cosmossdk.io/collections"
	errorsmod "cosmossdk.io/errors"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// V1 protocol, C1: receipts and the Task Builder billing check.
//
// A Task Builder submits receipts through MsgBatchSubmitInferReceipts, each
// with its billing check; such a receipt is queued for the draw in its own
// block. MsgSubmitInferReceipt remains as the Worker's slow channel: a receipt
// that arrives that way waits slow_receipt_check_window_blocks for the Task
// Builder's check (MsgAttestSlowReceipts, or the same receipt resubmitted in a
// batch) and, without one, turns billing-pending, which is always audited. No
// receipt reaches the draw without passing one of the two.

// v1ReceiptAttestation is the Task Builder billing check of one receipt.
type v1ReceiptAttestation struct {
	status       types.BillingCheckStatusV1
	opsForce     bool
	units        uint64
	digest       []byte
	anomalyClass types.BillingAnomalyClassV1
	// builder is the Task Builder operator the submitter is the service of.
	builder string
	// delivery is read for a receipt that waits (v1CheckWaitingReceipt) only.
	delivery types.ReceiptDeliveryCheckV1
}

// notReceived reports a check that states only that no output arrived.
func (a *v1ReceiptAttestation) notReceived() bool {
	return a.delivery == types.ReceiptDeliveryCheckV1_RECEIPT_DELIVERY_CHECK_V1_OUTPUT_NOT_RECEIVED
}

// unset reports that the billing fields are empty.
func (a *v1ReceiptAttestation) unset() bool {
	return a.status == types.BillingCheckStatusV1_BILLING_CHECK_STATUS_V1_UNSPECIFIED && !a.opsForce && a.units == 0 &&
		len(a.digest) == 0 && a.anomalyClass == types.BillingAnomalyClassV1_BILLING_ANOMALY_CLASS_V1_UNSPECIFIED
}

func (a *v1ReceiptAttestation) validate(receiptUnits uint64) error {
	// For audio tasks (TTS and ASR, unit_kind == 2), both
	// receipt.GeneratedTokenCount and AttestedBillingUnits are measured in
	// milliseconds (ms), so VERIFIED equality compares identical ms units.
	normalizedDigest, err := types.ValidateV1BillingAttestationFields(a.status, a.units, receiptUnits, a.anomalyClass, a.digest)
	if err != nil {
		return errorsmod.Wrap(types.ErrInvalidBillingCheck, err.Error())
	}
	a.digest = normalizedDigest
	return nil
}

// v1PayableUnits is the quantity a V1 task's price applies to when it is
// settled at units of its billing quantity. A speech task (TTS or ASR) bills
// milliseconds while its price, budget and reservation are stated in the
// order's work units; types.V1SpeechPayableWorkUnits converts. Every other
// task is priced in the unit it bills.
func v1PayableUnits(taskType shared.TaskType, budget types.TaskBudgetState, receiptUnits, units uint64) (uint64, error) {
	if !types.IsV1SpeechTaskType(taskType) {
		return units, nil
	}
	payable, err := types.V1SpeechPayableWorkUnits(budget.MaxOutputTokens, receiptUnits, units)
	if err != nil {
		return 0, errorsmod.Wrap(types.ErrInvariantBroken, err.Error())
	}
	return payable, nil
}

// v1ReceiptGross prices payable units (see v1PayableUnits) at the task's bid.
func v1ReceiptGross(units uint64, budget types.TaskBudgetState) (uint64, error) {
	priceBid, err := shared.ParseAmount(budget.PriceBid)
	if err != nil {
		return 0, err
	}
	gross, ok := mulDivFloorRound(units, priceBid, 1_000_000)
	if !ok {
		return 0, errorsmod.Wrap(types.ErrInvariantBroken, "receipt gross overflows")
	}
	return gross, nil
}

// v1ReceiptAdmission loads the audit record of a V1 task whose receipt is
// about to be accepted and applies the slow-channel quota (v1SlowQuotaFull).
// With receipt_worker_window_blocks a receipt over the quota is not refused: it
// waits for the recording Task Builder (v1StartReceiptWait).
func (k Keeper) v1ReceiptAdmission(ctx context.Context, taskKey types.TaskKey, worker string, attest *v1ReceiptAttestation, params types.TaskParamsV1, _ uint64) (types.TaskAuditMetaState, error) {
	meta, err := k.V1.AuditMeta.Get(ctx, taskKey)
	if err != nil || meta.Worker != worker || meta.ReceiptHeight != 0 {
		return meta, errorsmod.Wrap(types.ErrInvariantBroken, "V1 task has no open audit record")
	}
	if attest != nil || params.Verification.ReceiptWindowOn() {
		return meta, nil
	}
	full, err := k.v1SlowQuotaFull(ctx, meta, params)
	if err != nil {
		return meta, err
	}
	if full {
		return meta, errorsmod.Wrap(types.ErrSlowChannelQuotaExceeded, "the Worker holds the period's maximum of unchecked slow-channel receipts")
	}
	return meta, nil
}

// v1SlowQuotaFull reports whether, outside an outage pause, the Worker holds
// max_unattested_slow_receipts_per_period unchecked slow receipts of the task's
// settlement period.
func (k Keeper) v1SlowQuotaFull(ctx context.Context, meta types.TaskAuditMetaState, params types.TaskParamsV1) (bool, error) {
	clock, _, err := k.v1Clock(ctx)
	if err != nil || v1ClockPaused(clock) {
		return false, err
	}
	workerKey, err := k.sessionAddressToStore("worker_operator_address", meta.Worker)
	if err != nil {
		return false, err
	}
	count, err := k.V1.WorkerSlowCnt.Get(ctx, v1ActorPeriodKey(workerKey, meta.DispatchPeriod))
	if err != nil && !errIsNotFound(err) {
		return false, err
	}
	return count >= params.Verification.MaxUnattestedSlowReceiptsPerPeriod, nil
}

// v1NoteOpsForce counts a forced audit against the Task Builder that asked
// for it. Nothing is emitted: which task carries the flag is not public.
func (k Keeper) v1NoteOpsForce(ctx context.Context, builder string, period, height uint64, params types.TaskParamsV1) error {
	if builder == "" {
		return nil
	}
	builderKey, err := k.sessionAddressToStore("builder_operator_address", builder)
	if err != nil {
		return err
	}
	key := v1ActorPeriodKey(builderKey, period)
	count, err := k.V1.BuilderOpsCnt.Get(ctx, key)
	if err != nil && !errIsNotFound(err) {
		return err
	}
	if errIsNotFound(err) {
		if err := k.v1ScheduleBuilderPrune(ctx, key, height, params); err != nil {
			return err
		}
	}
	return k.V1.BuilderOpsCnt.Set(ctx, key, count+1)
}

// v1ScheduleBuilderPrune has the counters of a Task Builder's period removed two
// periods on, and not before a receipt that waits now can have been decided. It
// is called before the first of the period's counters is written.
func (k Keeper) v1ScheduleBuilderPrune(ctx context.Context, key collections.Pair[types.AddrKey, uint64], height uint64, params types.TaskParamsV1) error {
	if has, err := k.V1.BuilderOpsCnt.Has(ctx, key); err != nil || has {
		return err
	}
	if has, err := k.V1.GatewayReceipts.Has(ctx, key); err != nil || has {
		return err
	}
	due, overflow := checkedHeightAdd(height, 2*params.Verification.BatchSettlementPeriodBlocks)
	if !overflow {
		due, overflow = checkedHeightAdd(due, params.Verification.ReceiptPendingBlocks)
	}
	if overflow {
		return nil
	}
	return k.V1.PruneDue.Set(ctx, collections.Join3(due, v1BuilderPruneActor(key.K1()), key.K2()))
}

func (k Keeper) v1AddSlowCount(ctx context.Context, worker string, period uint64, delta int) error {
	workerKey, err := k.sessionAddressToStore("worker_operator_address", worker)
	if err != nil {
		return err
	}
	key := v1ActorPeriodKey(workerKey, period)
	count, err := k.V1.WorkerSlowCnt.Get(ctx, key)
	if err != nil && !errIsNotFound(err) {
		return err
	}
	switch {
	case delta > 0 && count < ^uint32(0):
		count++
	case delta < 0 && count > 0:
		count--
	default:
		return nil
	}
	if live, err := k.v1PeriodCountersLive(ctx, workerKey, period); err != nil || !live {
		return err
	}
	return k.V1.WorkerSlowCnt.Set(ctx, key, count)
}

func (k Keeper) v1FenwickNote(ctx context.Context, meta *types.TaskAuditMetaState, count uint32, revenue uint64) error {
	workerKey, err := k.sessionAddressToStore("worker_operator_address", meta.Worker)
	if err != nil {
		return err
	}
	if live, err := k.v1PeriodCountersLive(ctx, workerKey, meta.DispatchPeriod); err != nil || !live {
		return err
	}
	if err := k.v1FenwickAdd(ctx, workerKey, meta.DispatchPeriod, meta.DispatchSeq, count, revenue); err != nil {
		return err
	}
	if count > 0 {
		meta.FenwickCounted = true
	}
	if revenue > 0 {
		meta.FenwickRevenue = shared.NewAmount(revenue)
	}
	return nil
}

// v1OnReceiptAccepted runs inside the receipt's own transition.
//
// Fast channel: the receipt is entered in the period's tree, with its revenue
// when the billing check verified it and without when billing is pending (a
// Worker cannot inflate its way into the lower tier with an unverified
// figure), and queued for the draw anchored at this block.
//
// Slow channel: the receipt is entered without revenue and waits for the Task
// Builder's check. Under receipt_worker_window_blocks one over the quota, and
// one the caller marked PENDING, waits for the recording Task Builder instead
// and is entered in the tree when it has checked it.
func (k Keeper) v1OnReceiptAccepted(ctx context.Context, taskKey types.TaskKey, meta types.TaskAuditMetaState, receipt types.InferReceiptV3, budget types.TaskBudgetState, attest *v1ReceiptAttestation, taskType shared.TaskType, height uint64, params types.TaskParamsV1) error {
	if attest != nil && attest.notReceived() {
		return errorsmod.Wrap(types.ErrInvalidBillingCheck, "OUTPUT_NOT_RECEIVED checks a receipt that waits, it does not submit one")
	}
	payable, err := v1PayableUnits(taskType, budget, receipt.GeneratedTokenCount, receipt.GeneratedTokenCount)
	if err != nil {
		return err
	}
	gross, err := v1ReceiptGross(payable, budget)
	if err != nil {
		return err
	}
	meta.ReceiptHeight = height
	meta.ReceiptGrossAmount = shared.NewAmount(gross)
	if attest == nil {
		if params.Verification.ReceiptWindowOn() {
			full, err := k.v1SlowQuotaFull(ctx, meta, params)
			if err != nil {
				return err
			}
			if full || meta.ReceiptConfirmation == receiptPending {
				if err := k.v1StartReceiptWait(ctx, taskKey, &meta, height, params); err != nil {
					return err
				}
				if err := k.v1CountReceipt(ctx, taskKey, meta, height, params); err != nil {
					return err
				}
				return k.V1.AuditMeta.Set(ctx, taskKey, meta)
			}
		}
		meta.BillingStatus = types.BillingCheckStatusV1_BILLING_CHECK_STATUS_V1_UNCHECKED_SLOW
		if err := k.v1FenwickNote(ctx, &meta, 1, 0); err != nil {
			return err
		}
		if err := k.v1AddSlowCount(ctx, meta.Worker, meta.DispatchPeriod, 1); err != nil {
			return err
		}
		if err := k.v1CountReceipt(ctx, taskKey, meta, height, params); err != nil {
			return err
		}
		due, overflow := checkedHeightAdd(height, params.Verification.SlowReceiptCheckWindowBlocks)
		if overflow {
			return errorsmod.Wrap(types.ErrInvariantBroken, "slow receipt check window overflows")
		}
		meta.SlowDueHeight = due
		if clock, _, err := k.v1Clock(ctx); err != nil {
			return err
		} else {
			meta.WindowStartPausedClock = clock.CumulativePausedBlocks
		}
		if err := k.V1.SlowReceiptDue.Set(ctx, types.NewDeadlineIndexKey(due, taskKey)); err != nil {
			return err
		}
		return k.V1.AuditMeta.Set(ctx, taskKey, meta)
	}
	if err := attest.validate(receipt.GeneratedTokenCount); err != nil {
		return err
	}
	meta.BillingStatus, meta.HasBuilderAttestation = attest.status, true
	meta.AttestedBillingUnits, meta.OpsForceAudit, meta.AttestingBuilder = attest.units, attest.opsForce, attest.builder
	meta.AttestedBillingDigest, meta.BillingAnomalyClass = attest.digest, attest.anomalyClass
	revenue := uint64(0)
	if attest.status == types.BillingCheckStatusV1_BILLING_CHECK_STATUS_V1_VERIFIED {
		revenue = gross
	}
	if err := k.v1FenwickNote(ctx, &meta, 1, revenue); err != nil {
		return err
	}
	if err := k.v1CountReceipt(ctx, taskKey, meta, height, params); err != nil {
		return err
	}
	if attest.opsForce {
		if err := k.v1NoteOpsForce(ctx, attest.builder, meta.DispatchPeriod, height, params); err != nil {
			return err
		}
	}
	if err := k.v1EnqueueDraw(ctx, taskKey, &meta, height); err != nil {
		return err
	}
	return k.V1.AuditMeta.Set(ctx, taskKey, meta)
}

// v1ApplyAttestation records the Task Builder's billing check of a receipt
// that is already on chain. Depending on where the task stands it queues the
// draw (inside the check window), releases a held settlement, or only records
// the figure for a later settlement.
func (k Keeper) v1ApplyAttestation(ctx context.Context, taskKey types.TaskKey, attest v1ReceiptAttestation, height uint64) (shared.MutationStatusV1, error) {
	if err := k.sortIfDue(ctx, taskKey); err != nil {
		return 0, err
	}
	meta, err := k.V1.AuditMeta.Get(ctx, taskKey)
	if err != nil || meta.ReceiptHeight == 0 {
		return 0, errorsmod.Wrap(types.ErrInvalidBillingCheck, "task has no V1 receipt")
	}
	if meta.HasBuilderAttestation || meta.ForceClosedHeight != 0 ||
		meta.ReceiptConfirmation == receiptNotReceived || meta.ReceiptConfirmation == receiptLapsed {
		// Checked already, closed after its lifecycle in quarantine, or refunded
		// for want of a check.
		return shared.MutationStatusV1_MUTATION_STATUS_V1_NOOP, nil
	}
	waited := meta.ReceiptConfirmation == receiptPending
	if waited {
		ended, mutation, err := k.v1CheckWaitingReceipt(ctx, taskKey, &meta, attest, height)
		if err != nil || ended {
			return mutation, err
		}
	}
	infer, err := k.ReadInferReceipt(ctx, taskKey)
	if err != nil {
		return 0, errorsmod.Wrap(types.ErrInvalidBillingCheck, "task receipt is unavailable")
	}
	if err := attest.validate(infer.GeneratedTokenCount); err != nil {
		return 0, err
	}
	params, err := k.ParamsForTask(ctx, taskKey)
	if err != nil {
		return 0, err
	}
	// A check that arrives after the slow-channel window expired records the
	// Task Builder's figure (settlement takes min(receipt, figure)) but leaves
	// the task billing-pending: its 100% audit stands and it takes no forced
	// audit flag (C6 design section 4; ruling 5 of audit round 2).
	meta.HasBuilderAttestation, meta.AttestedBillingUnits, meta.AttestingBuilder = true, attest.units, attest.builder
	meta.AttestedBillingDigest, meta.BillingAnomalyClass = attest.digest, attest.anomalyClass
	if waited {
		if err := k.v1FenwickNote(ctx, &meta, 1, 0); err != nil {
			return 0, err
		}
	} else if err := k.v1AddSlowCount(ctx, meta.Worker, meta.DispatchPeriod, -1); err != nil {
		// The receipt came through the slow channel and is unchecked no longer.
		return 0, err
	}
	switch {
	case meta.BillingStatus == types.BillingCheckStatusV1_BILLING_CHECK_STATUS_V1_UNCHECKED_SLOW:
		meta.BillingStatus, meta.OpsForceAudit = attest.status, attest.opsForce
		if err := k.V1.SlowReceiptDue.Remove(ctx, types.NewDeadlineIndexKey(meta.SlowDueHeight, taskKey)); err != nil {
			return 0, err
		}
		meta.SlowDueHeight = 0
		// The check ends the slow receipt window, also for a task that was
		// quarantined from its expiry queue.
		if err := k.v1LeaveTaskQueue(ctx, taskKey, &meta, types.V1QueueKindV1_V1_QUEUE_KIND_V1_SLOW_RECEIPT); err != nil {
			return 0, err
		}
		if attest.status == types.BillingCheckStatusV1_BILLING_CHECK_STATUS_V1_VERIFIED {
			gross, err := shared.ParseAmount(meta.ReceiptGrossAmount)
			if err != nil {
				return 0, err
			}
			if err := k.v1FenwickNote(ctx, &meta, 0, gross); err != nil {
				return 0, err
			}
		}
		if attest.opsForce {
			if err := k.v1NoteOpsForce(ctx, attest.builder, meta.DispatchPeriod, height, params); err != nil {
				return 0, err
			}
		}
		if err := k.v1EnqueueDraw(ctx, taskKey, &meta, height); err != nil {
			return 0, err
		}
	case meta.SettlementHeldForBilling:
		units := min(infer.GeneratedTokenCount, attest.units)
		if err := k.v1ReleaseBillingHold(ctx, taskKey, &meta, units, height); err != nil {
			return 0, err
		}
		return shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, nil
	}
	if err := k.V1.AuditMeta.Set(ctx, taskKey, meta); err != nil {
		return 0, err
	}
	if meta.ReviewCaseId != 0 {
		if err := k.attestReviewed(ctx, taskKey, meta, height); err != nil {
			return 0, err
		}
	}
	return shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, nil
}

// v1ReplayedReceipt handles a Task Builder batch entry whose receipt is
// already on chain. The caller has matched it against the stored receipt.
func (k Keeper) v1ReplayedReceipt(ctx context.Context, taskKey types.TaskKey, existing types.InferReceiptState, attest v1ReceiptAttestation, submitter string, height uint64) (*types.MsgSubmitInferReceiptResponse, error) {
	if err := k.requireTaskBuilderSubmitter(ctx, taskKey, existing.TaskId, submitter); err != nil {
		return nil, errorsmod.Wrap(types.ErrInvalidSignature, err.Error())
	}
	mutation, err := k.v1ApplyAttestation(ctx, taskKey, attest, height)
	if err != nil {
		return nil, err
	}
	return &types.MsgSubmitInferReceiptResponse{
		TaskId: append([]byte(nil), existing.TaskId...), InferReceiptHash: append([]byte(nil), existing.InferReceiptHash...),
		Status: mutation,
	}, nil
}

func v1BatchLimits(params types.TaskParamsV1) (uint32, uint64) {
	items, size := params.Batch.MaxBatchReceiptItems, params.Batch.MaxBatchReceiptBytes
	if items == 0 {
		items = types.RecommendedMaxBatchReceiptItems
	}
	if size == 0 {
		size = types.RecommendedMaxBatchReceiptBytes
	}
	return items, size
}

// BatchSubmitInferReceipts is the Task Builder's receipt entry under the V1
// protocol. Entries are independent: one that is refused leaves the others
// untouched and is reported REJECTED.
func (m msgServer) BatchSubmitInferReceipts(ctx context.Context, req *types.MsgBatchSubmitInferReceipts) (*types.MsgBatchSubmitInferReceiptsResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "receipt batch request is required")
	}
	if _, _, err := m.k.canonicalAddress("submitter_address", req.SubmitterAddress); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	params, err := m.k.Params.Get(ctx)
	if err != nil {
		return nil, err
	}
	maxItems, maxBytes := v1BatchLimits(params)
	if len(req.Entries) == 0 || uint64(len(req.Entries)) > uint64(maxItems) || uint64(req.Size()) > maxBytes {
		return nil, status.Error(codes.InvalidArgument, "receipt batch exceeds its item or byte limit")
	}
	height, err := currentBlockHeight(ctx)
	if err != nil {
		return nil, err
	}
	authority, err := m.k.dispatchSubmitterAuthority(ctx, req.SubmitterAddress, height)
	if err != nil {
		return nil, status.Error(codes.PermissionDenied, err.Error())
	}
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	results := make([]types.BatchItemResultV1, len(req.Entries))
	for index, entry := range req.Entries {
		attest := v1ReceiptAttestation{
			status: entry.BillingStatus, opsForce: entry.OpsForceAudit, units: entry.AttestedBillingUnits,
			digest: entry.AttestedBillingDigest, anomalyClass: entry.BillingAnomalyClass,
			builder: authority.Binding.OperatorAddress, delivery: entry.DeliveryCheck,
		}
		results[index] = types.BatchItemResultV1{
			ItemIndex: uint32(index), ObjectId: append([]byte(nil), entry.Receipt.TaskId...),
			Status: shared.MutationStatusV1_MUTATION_STATUS_V1_REJECTED,
		}
		// An entry whose billing check fields break the contract (a PENDING
		// without its anomaly class, a digest where none belongs, ...) is
		// refused alone, like any other refused entry: the rest of the batch
		// goes on (CHAINFIX1). OUTPUT_NOT_RECEIVED has none; it is refused below
		// for a receipt that does not wait.
		if !attest.notReceived() {
			if err := attest.validate(entry.Receipt.GeneratedTokenCount); err != nil {
				sdkCtx.Logger().Debug("V1 receipt batch entry refused", "index", index, "error", err.Error())
				continue
			}
		}
		itemCtx, commit := sdkCtx.CacheContext()
		response, err := m.submitInferReceipt(sdk.WrapSDKContext(itemCtx),
			&types.MsgSubmitInferReceipt{Receipt: entry.Receipt, SubmitterAddress: req.SubmitterAddress}, &attest, uint32(index))
		if err != nil {
			sdkCtx.Logger().Debug("V1 receipt batch entry refused", "index", index, "error", err.Error())
			continue
		}
		commit()
		results[index].Status = response.Status
	}
	if err := m.k.v1NoteBuilderTx(ctx, height); err != nil {
		return nil, err
	}
	return &types.MsgBatchSubmitInferReceiptsResponse{Results: results}, nil
}

// AttestSlowReceipts records the Task Builder billing check of receipts the
// Worker submitted itself.
func (m msgServer) AttestSlowReceipts(ctx context.Context, req *types.MsgAttestSlowReceipts) (*types.MsgAttestSlowReceiptsResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "slow receipt attestation request is required")
	}
	if _, _, err := m.k.canonicalAddress("submitter_address", req.SubmitterAddress); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	params, err := m.k.Params.Get(ctx)
	if err != nil {
		return nil, err
	}
	maxItems, maxBytes := v1BatchLimits(params)
	if len(req.Items) == 0 || uint64(len(req.Items)) > uint64(maxItems) || uint64(req.Size()) > maxBytes {
		return nil, status.Error(codes.InvalidArgument, "attestation batch exceeds its item or byte limit")
	}
	height, err := currentBlockHeight(ctx)
	if err != nil {
		return nil, err
	}
	authority, err := m.k.dispatchSubmitterAuthority(ctx, req.SubmitterAddress, height)
	if err != nil {
		return nil, status.Error(codes.PermissionDenied, err.Error())
	}
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	results := make([]types.BatchItemResultV1, len(req.Items))
	for index, item := range req.Items {
		if len(item.TaskId) != types.Hash32Len {
			return nil, status.Errorf(codes.InvalidArgument, "items[%d]: task_id must be Hash32", index)
		}
		results[index] = types.BatchItemResultV1{
			ItemIndex: uint32(index), ObjectId: append([]byte(nil), item.TaskId...),
			Status: shared.MutationStatusV1_MUTATION_STATUS_V1_REJECTED,
		}
		taskKey := types.NewTaskKey(item.TaskId)
		itemCtx, commit := sdkCtx.CacheContext()
		cache := sdk.WrapSDKContext(itemCtx)
		builder, err := m.k.isTaskBuilderSubmitter(cache, taskKey, item.TaskId, req.SubmitterAddress)
		if err != nil || !builder {
			continue
		}
		mutation, err := m.k.v1ApplyAttestation(cache, taskKey, v1ReceiptAttestation{
			status: item.BillingStatus, opsForce: item.OpsForceAudit, units: item.AttestedBillingUnits,
			digest: item.AttestedBillingDigest, anomalyClass: item.BillingAnomalyClass,
			builder: authority.Binding.OperatorAddress, delivery: item.DeliveryCheck,
		}, height)
		if err != nil {
			sdkCtx.Logger().Debug("V1 slow receipt attestation refused", "index", index, "error", err.Error())
			continue
		}
		commit()
		results[index].Status = mutation
	}
	if err := m.k.v1NoteBuilderTx(ctx, height); err != nil {
		return nil, err
	}
	return &types.MsgAttestSlowReceiptsResponse{Results: results}, nil
}

// v1DueTasks collects up to limit tasks of a (due_height, task_id) index that
// are due at height.
func v1DueTasks(ctx context.Context, set collections.KeySet[types.DeadlineIndexKey], height uint64, limit uint32) ([]types.DeadlineIndexKey, error) {
	iter, err := set.Iterate(ctx, nil)
	if err != nil {
		return nil, err
	}
	var due []types.DeadlineIndexKey
	for ; iter.Valid() && uint32(len(due)) < limit; iter.Next() {
		key, err := iter.Key()
		if err != nil {
			_ = iter.Close()
			return nil, err
		}
		if key.K1() > height {
			break
		}
		due = append(due, types.NewDeadlineIndexKey(key.K1(), append(types.TaskKey(nil), key.K2()...)))
	}
	return due, iter.Close()
}

// v1ExpireSlowReceipts is the EndBlock step for slow receipts whose check
// window fell due. The window is a Worker-side window: it is first extended
// by the outage pause; once that is used up the receipt turns billing-pending
// and is queued for the draw anchored at this block. One that waited for the
// recording Task Builder is refunded.
func (k Keeper) v1ExpireSlowReceipts(ctx context.Context, height uint64, limit uint32) error {
	return sweepDueRows(ctx, k, k.V1.SlowReceiptDue, dueBy(pairHeight[[]byte], height), height, int(limit),
		func(ctx context.Context, key types.DeadlineIndexKey) error {
			return k.v1ExpireSlowReceipt(ctx, key, height)
		},
		func(ctx context.Context, key types.DeadlineIndexKey, _ error) error {
			return k.v1NoteTaskQueueFailure(ctx, types.V1QueueKindV1_V1_QUEUE_KIND_V1_SLOW_RECEIPT, key, height)
		})
}

func (k Keeper) v1ExpireSlowReceipt(ctx context.Context, key types.DeadlineIndexKey, height uint64) error {
	taskKey := key.K2()
	if err := k.V1.SlowReceiptDue.Remove(ctx, key); err != nil {
		return err
	}
	if err := k.sortIfDue(ctx, taskKey); err != nil {
		return err
	}
	meta, err := k.V1.AuditMeta.Get(ctx, taskKey)
	if err != nil && !errIsNotFound(err) {
		return err
	}
	if err != nil || meta.BillingStatus != types.BillingCheckStatusV1_BILLING_CHECK_STATUS_V1_UNCHECKED_SLOW || meta.SlowDueHeight != key.K1() {
		// A stale row: the receipt was checked or the task is gone.
		return nil
	}
	params, err := k.ParamsForTask(ctx, taskKey)
	if err != nil {
		return err
	}
	clock, _, err := k.v1Clock(ctx)
	if err != nil {
		return err
	}
	if extension := v1WorkerSideExtension(&meta, clock, params.Verification.OutageExtensionMaxBlocks); extension > 0 {
		next, overflow := checkedHeightAdd(key.K1(), extension)
		if overflow {
			return errorsmod.Wrap(types.ErrInvariantBroken, "slow receipt check window overflows")
		}
		// The turn succeeded: the failure count starts afresh.
		meta.SlowDueHeight = next
		v1ResetQueueProgress(&meta)
		if err := k.V1.SlowReceiptDue.Set(ctx, types.NewDeadlineIndexKey(next, taskKey)); err != nil {
			return err
		}
		return k.V1.AuditMeta.Set(ctx, taskKey, meta)
	}
	if meta.ReceiptConfirmation == receiptPending {
		return k.v1RefundWaitingReceipt(ctx, taskKey, &meta, receiptLapsed, height)
	}
	meta.BillingStatus = types.BillingCheckStatusV1_BILLING_CHECK_STATUS_V1_PENDING
	meta.SlowDueHeight = 0
	v1ResetQueueProgress(&meta)
	if err := k.v1EnqueueDraw(ctx, taskKey, &meta, height); err != nil {
		return err
	}
	return k.V1.AuditMeta.Set(ctx, taskKey, meta)
}

// v1ExpireBillingHolds is the EndBlock step for settlements held for a
// missing Task Builder billing check: at expiry the whole reservation goes
// back to the user and the Worker is paid nothing for the task. It is no
// fault of the Worker's; the missing check is the operator's failure.
func (k Keeper) v1ExpireBillingHolds(ctx context.Context, height uint64, limit uint32) error {
	return sweepDueRows(ctx, k, k.V1.BillingHoldDue, dueBy(pairHeight[[]byte], height), height, int(limit),
		func(ctx context.Context, key types.DeadlineIndexKey) error {
			taskKey := key.K2()
			if err := k.sortIfDue(ctx, taskKey); err != nil {
				return err
			}
			meta, err := k.V1.AuditMeta.Get(ctx, taskKey)
			if err != nil && !errIsNotFound(err) {
				return err
			}
			if err != nil || !meta.SettlementHeldForBilling || meta.HoldExpireHeight != key.K1() {
				return k.V1.BillingHoldDue.Remove(ctx, key)
			}
			v1ResetQueueProgress(&meta)
			if err := k.v1ReleaseBillingHold(ctx, taskKey, &meta, 0, height); err != nil {
				return err
			}
			return emitTypedEvent(ctx, &types.EventBillingHoldExpiredRefunded{
				TaskId: append([]byte(nil), taskKey...), Worker: meta.Worker, HoldExpireHeight: key.K1(),
			})
		},
		func(ctx context.Context, key types.DeadlineIndexKey, _ error) error {
			return k.v1NoteTaskQueueFailure(ctx, types.V1QueueKindV1_V1_QUEUE_KIND_V1_BILLING_HOLD, key, height)
		})
}
