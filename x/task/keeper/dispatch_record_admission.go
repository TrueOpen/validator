package keeper

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// planDispatchRecord checks an entry against the state it would be recorded in. With
// afterRejected, for an order that counts on a refused one of its Session, it leaves out
// what counts on that one, and the plan is not to be applied.
func (k Keeper) planDispatchRecord(ctx context.Context, entry *types.DispatchEntryV1, authority hubtypes.DispatchBuilderAuthority, params types.TaskParamsV1, height uint64, identity [32]byte, afterRejected bool) (dispatchOrderAdmission, types.DispatchRecordState, hubtypes.FrozenFactLiabilityRequest, error) {
	var state types.DispatchRecordState
	var liability hubtypes.FrozenFactLiabilityRequest
	builder := authority.Binding.OperatorAddress
	admission, err := k.prepareDispatchOrder(ctx, *entry.SignedOrder, builder, params, height)
	if err != nil {
		return admission, state, liability, err
	}
	order, record, ticket, accept := admission.order, entry.Record, entry.WinnerTicket, entry.Accept
	if admission.stream.BoundBuilder != builder {
		return admission, state, liability, rejectDispatch(types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_BUILDER_NOT_BOUND, fmt.Errorf("session is bound to another Builder"))
	}
	if record.BuilderAddress != builder || ticket.BuilderAddress != builder || !bytes.Equal(record.TaskId, admission.taskID[:]) || !bytes.Equal(record.TaskHash, admission.taskHash[:]) || !bytes.Equal(record.SessionId, order.SessionId) || record.OrderSequence != order.OrderSequence || !bytes.Equal(ticket.InputHash, order.InputHash) {
		return admission, state, liability, invalidDispatchTicket("record or ticket differs from the signed order")
	}
	recordHash, err := k.verifyDispatchMaterial(ctx, dispatchRecordMessageName, record, &order.EarliestSubmitHeight, &ticket.BoundChangeHeight)
	if err != nil {
		return admission, state, liability, invalidDispatchTicket(err.Error())
	}
	ticketHash, err := k.verifyDispatchMaterial(ctx, dispatchTicketMessageName, ticket, &order.EarliestSubmitHeight, &ticket.BoundChangeHeight)
	if err != nil {
		return admission, state, liability, invalidDispatchTicket(err.Error())
	}
	if err := validateDispatchRecordStructure(record, ticket, ticketHash, params.Dispatch.MaxSkips, dispatchWalkRule(params.Dispatch.FullWalkHeight, order.EarliestSubmitHeight)); err != nil {
		return admission, state, liability, err
	}
	if err := validateDispatchSticky(admission.stream, order, ticket, params.Dispatch); err != nil && !(afterRejected && stickyMismatch(err)) {
		return admission, state, liability, err
	}
	pool, err := k.validateDispatchVrf(ctx, admission, ticket)
	if err != nil {
		return admission, state, liability, err
	}
	if err := validateDispatchPassMode(record, pool.StakelessAdmission, params.Verification.BatchSettlementPeriodBlocks); err != nil {
		return admission, state, liability, err
	}
	if !bytes.Equal(accept.TaskId, admission.taskID[:]) || !bytes.Equal(accept.TaskHash, admission.taskHash[:]) || !bytes.Equal(accept.DispatchTicketHash, ticketHash[:]) || !sameCandidateMember(accept.Member, ticket.Target) {
		return admission, state, liability, rejectDispatch(types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_ACCEPT_SIGNATURE_INVALID, fmt.Errorf("accept differs from the winner ticket"))
	}
	if _, err := k.verifyDispatchMaterial(ctx, dispatchAcceptMessageName, accept, &order.EarliestSubmitHeight, &ticket.BoundChangeHeight); err != nil {
		return admission, state, liability, rejectDispatch(types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_ACCEPT_SIGNATURE_INVALID, err)
	}
	if err := recordInputAttestation(params.Dispatch, order, ticket, accept, height, &admission.assignment); err != nil {
		return admission, state, liability, err
	}
	excludeUnbonding := params.Dispatch.UnbondingClaimExclusionOn(height)
	liability, err = k.dispatchWinnerLiability(ctx, &admission, ticket, pool, excludeUnbonding, params.Verification.TimeoutFaultsRecordedOnly(), height)
	if err != nil {
		if excludeUnbonding || refusedForPause(err) {
			err = k.onTimeWinnerRefusal(ctx, err, order, ticket, accept, height)
		}
		if refusedForPause(err) && accept.AcceptHeight > height {
			// Too early to say so: the stop can be over by then.
			err = acceptAheadOfTime()
		}
		return admission, state, liability, err
	}
	sessionParams, err := k.ParamsForSession(ctx, order.SessionId)
	if err != nil {
		return admission, state, liability, err
	}
	deadline, closeHeight, err := dispatchWindowBounds(order.EarliestSubmitHeight, ticket.BoundChangeHeight, sessionParams.Dispatch.RecordDeadlineBlocks, sessionParams.Dispatch.DispatchCompensationClaimWindowBlocks)
	if err != nil {
		return admission, state, liability, invalidDispatchTicket(err.Error())
	}
	if height > deadline {
		return admission, state, liability, rejectDispatch(types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_RECORD_LATE, fmt.Errorf("dispatch record is late"))
	}
	if accept.AcceptHeight != 0 && !sessionParams.Dispatch.AcceptWindowOn() {
		return admission, state, liability, rejectDispatch(types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_ACCEPT_SIGNATURE_INVALID, fmt.Errorf("accept_height needs a session frozen with an accept expiry"))
	}
	if accept.AcceptHeight > height {
		return admission, state, liability, acceptAheadOfTime()
	}
	if height > sessionParams.Dispatch.AcceptExpiryHeight(accept.AcceptHeight, deadline) {
		return admission, state, liability, rejectDispatch(types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_RECORD_LATE, fmt.Errorf("the accept has expired"))
	}
	if !afterRejected {
		if err := k.requireUnusedDispatchSequence(ctx, admission); err != nil {
			return admission, state, liability, err
		}
	}
	fee, err := shared.ParseAmount(order.MaxFee)
	if err != nil {
		return admission, state, liability, rejectDispatch(types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_ORDER_AMOUNT_INVALID, err)
	}
	balance, err := shared.ParseAmount(admission.stream.Balance)
	if err != nil {
		return admission, state, liability, err
	}
	frozen, err := shared.ParseAmount(admission.stream.FrozenTotal)
	if err != nil {
		return admission, state, liability, err
	}
	if frozen > balance {
		return admission, state, liability, fmt.Errorf("session reservation exceeds its balance")
	}
	if fee > balance-frozen {
		return admission, state, liability, rejectDispatch(types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_SESSION_BALANCE_INSUFFICIENT, fmt.Errorf("session available balance is below max_fee"))
	}
	inferDeadline, overflow := shared.CheckedHeightAddV1(height, admission.assignment.InferTimeoutBlocks)
	if overflow {
		return admission, state, liability, invalidDispatchTicket("inference deadline overflows")
	}
	admission.assignment.DispatchRecordHash = recordHash[:]
	admission.assignment.DispatchTicketHash = ticketHash[:]
	admission.assignment.WinnerWorker = ticket.Target.OperatorAddress
	admission.assignment.CandidatePoolSnapshotId = bytes.Clone(pool.SnapshotId)
	admission.assignment.CandidatePoolHash = bytes.Clone(pool.PoolHash)
	admission.assignment.InferDeadlineHeight = inferDeadline
	sticky := &types.DispatchStickySnapshotV1{AnchorSequence: admission.stream.StickyAnchorSequence, AnchorHeight: admission.stream.StickyAnchorHeight, RunCount: admission.stream.StickyRunCount}
	if admission.stream.XLastRecordWinner != nil {
		sticky.XLastRecordWinner = &types.DispatchStickySnapshotV1_LastRecordWinner{LastRecordWinner: admission.stream.GetLastRecordWinner()}
	}
	state = types.DispatchRecordState{TaskId: admission.taskID[:], DispatchRecordHash: recordHash[:], DispatchTicketHash: ticketHash[:], BuilderAddress: builder,
		ReferenceHeight: record.ReferenceHeight, CandidatePoolSnapshotId: bytes.Clone(pool.SnapshotId), VrfEpoch: record.VrfEpoch, EarliestSubmitHeight: order.EarliestSubmitHeight, ServiceAuthorizationNonce: record.ServiceAuthorizationNonce, BoundChangeHeight: record.BoundChangeHeight,
		VrfOutput: bytes.Clone(record.VrfOutput), VrfProof: bytes.Clone(record.VrfProof), RandomnessScheme: record.RandomnessScheme, Rounds: record.Rounds,
		WinnerRound: ticket.DispatchRound, StickyAnchorSequence: record.StickyAnchorSequence, StickyRunCount: record.StickyRunCount, StickyApplied: record.StickyApplied,
		StickySnapshot: sticky, Winner: ticket.Target, RecordedHeight: height, AcceptedEntryDigest: identity[:], ClaimWindowCloseHeight: closeHeight, AdmissionCheck: admission.admissionCheck}
	return admission, state, liability, nil
}

func acceptAheadOfTime() error {
	return rejectDispatch(types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_ACCEPT_SIGNATURE_INVALID, fmt.Errorf("accept_height is above the current height"))
}

func (k Keeper) dispatchWinnerLiability(ctx context.Context, admission *dispatchOrderAdmission, ticket *types.DispatchTicketV1, pool hubtypes.CandidatePoolSnapshotState, excludeUnbonding, excludePaused bool, height uint64) (hubtypes.FrozenFactLiabilityRequest, error) {
	var empty hubtypes.FrozenFactLiabilityRequest
	target := ticket.Target
	if target == nil {
		return empty, invalidDispatchTicket("winner member is absent")
	}
	member, binding, err := k.hubKeeper.ResolveCandidatePoolMember(ctx, pool.SnapshotId, target.Slot)
	if err != nil || member.SlotVersion != target.SlotVersion || member.OperatorAddress != target.OperatorAddress || binding.SlotVersion != target.SlotVersion || binding.OperatorAddress != target.OperatorAddress {
		return empty, rejectDispatch(types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_WINNER_NOT_ELIGIBLE, fmt.Errorf("winner is outside the referenced pool"))
	}
	inputs := member.WeightInputs
	if inputs == nil {
		return empty, fmt.Errorf("candidate snapshot weight inputs are missing")
	}
	var profile *hubtypes.CandidateProfileWeightInputV1
	for _, input := range inputs.Profiles {
		if input != nil && input.ProfileVersion == admission.order.ProfileVersion && bytes.Equal(input.ModelId, admission.order.ModelId) {
			profile = input
			break
		}
	}
	weight, err := hubtypes.FrozenWorkerCandidateWeight(pool, inputs, profile)
	if err != nil {
		return empty, err
	}
	if weight == 0 {
		if admission.admissionCheck, err = k.isAdmissionCheckOrder(ctx, admission.order.ModelId, target.OperatorAddress, pool, inputs, profile); err != nil {
			return empty, err
		}
	}
	if weight == 0 && !admission.admissionCheck {
		return empty, rejectDispatch(types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_WINNER_NOT_ELIGIBLE, fmt.Errorf("winner has no eligible frozen profile weight"))
	}
	current, err := k.hubKeeper.GetCurrentServiceKey(ctx, shared.ParticipantTypeCortexNode, target.OperatorAddress)
	if err != nil {
		return empty, rejectDispatch(types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_WINNER_NOT_ELIGIBLE, err)
	}
	if current.Status != hubtypes.ServiceKeyStatusActive {
		return empty, rejectDispatch(types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_WINNER_NOT_ELIGIBLE, fmt.Errorf("winner current service key is not active"))
	}
	raw, _, err := k.canonicalAddress("winner_operator", target.OperatorAddress)
	if err != nil {
		return empty, invalidDispatchTicket(err.Error())
	}
	orderValue, err := shared.ParseAmount(admission.core.OrderValue)
	if err != nil {
		return empty, err
	}
	stakeless := pool.StakelessAdmission
	bond, found := k.hubKeeper.GetServiceBond(sdkContextFrom(ctx), sdk.AccAddress(raw), orderValue, stakeless)
	if !found {
		return empty, fmt.Errorf("winner service bond authority is unavailable")
	}
	hubParams := k.hubKeeper.GetHubParams(sdkContextFrom(ctx))
	belowMultiple := func(bond hubtypes.ServiceBondSnapshot) error {
		return dispatchWinnerOrderMultipleRefusal(bond, orderValue, hubParams.WorkerQuota.BondOrderValueMultiple)
	}
	paused := !stakeless && (excludePaused && pausedWithoutFault(bond) || pausedByItself(bond))
	if err := belowMultiple(bond); err != nil {
		if excludeUnbonding && refusedForOwnUnbonding(bond, belowMultiple) {
			return empty, unbondingWinnerRefusal()
		}
		if paused {
			return empty, pausedWinnerRefusal()
		}
		return empty, rejectDispatch(types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_WINNER_NOT_ELIGIBLE, err)
	}
	reason := dispatchWinnerBondRefusal(bond, admission.profile.MinStake, stakeless, hubParams.DispatchWeight.UnstakedInflightCap)
	if reason != types.DispatchWinnerIneligibleReasonV1_DISPATCH_WINNER_INELIGIBLE_REASON_V1_UNSPECIFIED {
		if admission.admissionCheck {
			return empty, rejectDispatch(types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_WINNER_NOT_ELIGIBLE, fmt.Errorf("the Worker cannot take its check order: %s", reason))
		}
		if excludeUnbonding && bondRefusedForUnbonding(bond, admission.profile.MinStake, stakeless, hubParams.DispatchWeight.UnstakedInflightCap) {
			return empty, unbondingWinnerRefusal()
		}
		// Being at the in-flight cap is no fault of the Worker.
		full := reason == types.DispatchWinnerIneligibleReasonV1_DISPATCH_WINNER_INELIGIBLE_REASON_V1_UNSTAKED_INFLIGHT_FULL
		if hubParams.WaivedBond != 0 {
			full = full || refusedForOpenOrders(bond, admission.profile.MinStake, stakeless, hubParams.DispatchWeight.UnstakedInflightCap)
		}
		return empty, &dispatchWinnerIneligibleError{reason: reason, receiptOnly: full}
	}
	if !hubtypes.IsCandidateEligibleBondStatus(bond.Status) {
		return empty, rejectDispatch(types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_WINNER_NOT_ELIGIBLE, fmt.Errorf("winner bond cannot cover this task"))
	}
	// Under stakeless admission a pause does not refuse the winner. The pause is
	// read before the support row, which the same unbonding may have suspended.
	if excludeUnbonding && !stakeless && bond.PauseReasons&hubtypes.WorkerPauseReasonUnbonding != 0 {
		return empty, unbondingWinnerRefusal()
	}
	if paused {
		return empty, pausedWinnerRefusal()
	}
	epochLength := hubParams.EpochLengthBlocks
	if epochLength == 0 {
		return empty, fmt.Errorf("winner support epoch length is unavailable")
	}
	capability, support, serves := k.dispatchModelSupport(sdkContextFrom(ctx), sdk.AccAddress(raw), admission.order.ModelId, bond, stakeless, height/epochLength)
	if !serves {
		return empty, rejectDispatch(types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_WINNER_NOT_ELIGIBLE, fmt.Errorf("winner liability audit versions are unavailable"))
	}
	// With stakeless admission the quota only orders bonded Workers into
	// batches and the tier floor no longer gates; neither refuses a winner.
	if !stakeless {
		bondRules := func(bond hubtypes.ServiceBondSnapshot) error {
			return workerBondRuleRefusal(bond, hubParams.WorkerQuota, admission.profile.ResourceTier)
		}
		if err := bondRules(bond); err != nil {
			if excludeUnbonding && refusedForOwnUnbonding(bond, bondRules) {
				return empty, unbondingWinnerRefusal()
			}
			return empty, rejectDispatch(types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_WINNER_NOT_ELIGIBLE, err)
		}
	}
	return hubtypes.FrozenFactLiabilityRequest{TaskID: admission.taskID[:], CandidatePoolSnapshotID: pool.SnapshotId, OperatorAddress: target.OperatorAddress, Duty: shared.DutyWorker,
		OrderValue: orderValue, Slot: target.Slot, SlotVersion: target.SlotVersion, RequiredTaskLiability: bond.RequiredTaskLiability, ActiveBondSnapshot: bond.EffectiveActiveBond,
		AvailableBondSnapshot: bond.AvailableBond, MinStakeSnapshot: admission.profile.MinStake, BondVersionSnapshot: bond.BondVersion,
		CapabilityVersionSnapshot: capability.CapabilityVersion, SupportVersionSnapshot: support.SupportVersion, ModelID: admission.order.ModelId, ProfileVersion: admission.order.ProfileVersion, Height: height}, nil
}

// dispatchModelSupport reads the current capability and support of a Worker for a model
// and reports whether a record may name it.
func (k Keeper) dispatchModelSupport(ctx sdk.Context, worker sdk.AccAddress, modelID []byte, bond hubtypes.ServiceBondSnapshot, stakeless bool, epoch uint64) (hubtypes.ModelCapabilitySnapshot, hubtypes.ModelSupportSnapshot, bool) {
	capability, capable := k.hubKeeper.GetModelCapability(ctx, worker, modelID)
	support, supported := k.hubKeeper.GetModelSupport(ctx, worker, modelID)
	return capability, support, capable && supported && capability.InferenceCapability && capability.CapabilityVersion != 0 &&
		candidateModelSupportAllowed(k.hubKeeper.GetModelStatus(ctx, modelID), support, bond, stakeless) &&
		support.SupportVersion != 0 && support.SupportFreshUntilEpoch != 0 && epoch < support.SupportFreshUntilEpoch
}

func (k Keeper) applyDispatchRecord(ctx context.Context, admission dispatchOrderAdmission, state types.DispatchRecordState, liability hubtypes.FrozenFactLiabilityRequest, params types.TaskParamsV1, itemIndex uint32) error {
	height, taskKey := state.RecordedHeight, types.NewTaskKey(admission.taskID[:])
	created, err := k.hubKeeper.AcquireCandidatePoolTaskRef(ctx, admission.taskID[:], state.CandidatePoolSnapshotId, height)
	if err != nil {
		if errors.Is(err, hubtypes.ErrCandidatePoolUnavailable) {
			return rejectDispatch(types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_WINNER_NOT_ELIGIBLE, err)
		}
		return err
	}
	if !created {
		return fmt.Errorf("new dispatch already has a candidate-pool reference")
	}
	if _, err := k.hubKeeper.ReserveTaskLiabilityFromFrozenFact(ctx, liability); err != nil {
		return rejectDispatch(types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_LIABILITY_RESERVATION_FAILED, err)
	}
	pool, err := k.candidateSnapshotHeader(ctx, state.CandidatePoolSnapshotId)
	if err != nil {
		return err
	}
	if err := k.reserveWorkerQuota(ctx, liability.OperatorAddress, liability.OrderValue, height, params, pool.StakelessAdmission); err != nil {
		return err
	}
	created, err = k.hubKeeper.AcquireBuilderSetTaskRef(ctx, admission.taskID[:], admission.selection.BuilderSetId, admission.selection.BuilderSetHash, height)
	if err != nil {
		return err
	}
	if !created {
		return fmt.Errorf("new dispatch already has a BuilderSet reference")
	}
	if err := k.hubKeeper.AcquireParameterBucketTaskRef(ctx, shared.BucketKind_BUCKET_KIND_TIMEOUT, hubtypes.DefaultParameterBucketKey, admission.order.TimeoutBucketVersion, height); err != nil {
		return err
	}
	if err := k.TaskBucketRef.Set(ctx, types.NewTaskBucketRefKey(taskKey, int32(shared.BucketKind_BUCKET_KIND_TIMEOUT), hubtypes.DefaultParameterBucketKey), types.TaskBucketRefState{TaskId: admission.taskID[:], BucketKind: shared.BucketKind_BUCKET_KIND_TIMEOUT, BucketKey: hubtypes.DefaultParameterBucketKey, Version: admission.order.TimeoutBucketVersion, AcquiredHeight: height}); err != nil {
		return err
	}
	if err := k.TaskCore.Set(ctx, taskKey, admission.core); err != nil {
		return err
	}
	if err := k.PinTaskParams(ctx, taskKey); err != nil {
		return err
	}
	if err := k.WriteTaskAssignment(ctx, taskKey, admission.assignment); err != nil {
		return err
	}
	if err := k.joinWorkerBatch(ctx, taskKey, admission.assignment.WinnerWorker, height, params); err != nil {
		return err
	}
	if v1TaskEnabled(params) {
		// V1 protocol: every penalty is a share of the Worker's bond, so a
		// snapshot frozen under admission without a bond takes no V1 task.
		if pool.StakelessAdmission {
			return rejectDispatch(types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_WINNER_NOT_ELIGIBLE,
				fmt.Errorf("the V1 protocol does not admit a candidate pool frozen under stakeless admission"))
		}
		// C3: role, third-party validator separation, environment class
		// coverage and the (model, environment class) dispatch pause.
		if err := k.v1AdmitDispatch(ctx, taskKey, admission.assignment.WinnerWorker, admission.core.ModelId, admission.order.EarliestSubmitHeight, height, params); err != nil {
			return err
		}
		if err := k.v1AdmitModelAudit(ctx, admission.core.ModelId, admission.core.TaskType); err != nil {
			return err
		}
		if state.AdmissionCheck {
			hub, err := k.admissionCheckHub()
			if err != nil {
				return err
			}
			if err := hub.StartAdmissionCheck(ctx, state.Winner.OperatorAddress, admission.core.ModelId, admission.taskID[:], height); err != nil {
				return rejectDispatch(types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_WINNER_NOT_ELIGIBLE, err)
			}
		}
		if err := k.v1OnDispatchRecorded(ctx, taskKey, admission.assignment.WinnerWorker, admission.core.ModelId, height, params); err != nil {
			return err
		}
	} else if state.AdmissionCheck {
		return rejectDispatch(types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_WINNER_NOT_ELIGIBLE,
			fmt.Errorf("an admission check needs the V1 protocol"))
	}
	if err := k.StoreTaskBuilderSelection(ctx, taskKey, admission.selection); err != nil {
		return err
	}
	if err := k.acquireTaskBuilderEvidenceResponsibilities(ctx, admission.core, admission.selection); err != nil {
		return err
	}
	if admission.budget.FeeRuleVersion == types.TaskFeeRuleVersionV5 {
		if err := k.admitFeeRule5Task(ctx, &admission, state); err != nil {
			return err
		}
	}
	if err := k.TaskBudget.Set(ctx, taskKey, admission.budget); err != nil {
		return err
	}
	if err := k.openGatewayOrder(ctx, taskKey, state.BuilderAddress, admission.budget.QuotaDay); err != nil {
		return err
	}
	if err := k.consumeOrderSequence(ctx, admission.order.SessionId, admission.order.OrderSequence, admission.taskID[:]); err != nil {
		return err
	}
	stream, err := k.ReadStream(ctx, admission.order.SessionId)
	if err != nil {
		return err
	}
	frozen, err := shared.ParseAmount(stream.FrozenTotal)
	if err != nil {
		return err
	}
	fee, err := shared.ParseAmount(admission.order.MaxFee)
	if err != nil {
		return err
	}
	nextFrozen, overflow := checkedAddUint64(frozen, fee)
	if overflow {
		return fmt.Errorf("session frozen funds overflow")
	}
	stream.FrozenTotal = shared.NewAmount(nextFrozen)
	stream.LastRecordHeight = height
	if admission.delegated {
		stream.SessionKeySpent = shared.NewAmount(admission.nextSpent)
	}
	if state.StickyAnchorSequence == admission.order.OrderSequence && state.StickyRunCount == 1 {
		stream.StickyAnchorSequence = admission.order.OrderSequence
		stream.StickyAnchorHeight = height
	}
	stream.StickyRunCount = state.StickyRunCount
	stream.XLastRecordWinner = &types.StreamState_LastRecordWinner{LastRecordWinner: state.Winner.OperatorAddress}
	if err := k.WriteStream(ctx, admission.order.SessionId, stream); err != nil {
		return err
	}
	if err := k.writeDispatchRecord(ctx, state); err != nil {
		return err
	}
	prune, overflow := shared.CheckedHeightAddV1(height, params.Dispatch.DispatchRecordRetentionBlocks)
	if overflow {
		return fmt.Errorf("dispatch record retention height overflows")
	}
	if err := k.DispatchRecordPrune.Set(ctx, collections.Join(prune, admission.taskID[:])); err != nil {
		return err
	}
	if err := addDeadlineIndex(ctx, k.InferDeadlineIndex, taskKey, admission.assignment.InferDeadlineHeight); err != nil {
		return err
	}
	if err := k.AddWorkerActiveTaskIndex(ctx, state.Winner.OperatorAddress, admission.taskID[:]); err != nil {
		return err
	}
	if err := k.recordTaskGasReimbursementIntent(ctx, admission.taskID[:], itemIndex, types.TaskReimbursementKindV1_TASK_REIMBURSEMENT_KIND_V1_DISPATCH_RECORD); err != nil {
		return err
	}
	offDraw := admission.budget.FeeRuleVersion == types.TaskFeeRuleVersionV5 && !admission.followsDraw
	if !state.AdmissionCheck {
		k.recordDispatchPerformance(ctx, state, admission.order, liability.OrderValue, pool.StakelessAdmission, offDraw)
	}
	return emitTypedEvent(ctx, &types.EventDispatchRecorded{SessionId: admission.order.SessionId, TaskId: admission.taskID[:], OrderSequence: admission.order.OrderSequence, Builder: state.BuilderAddress, WinnerWorker: state.Winner.OperatorAddress, DispatchRecordHash: state.DispatchRecordHash, DispatchTicketHash: state.DispatchTicketHash, ReferenceHeight: state.ReferenceHeight, ReservedAmount: admission.order.MaxFee, InferDeadline: admission.assignment.InferDeadlineHeight})
}

// dispatchWinnerOrderMultipleRefusal refuses, without a fault, the record of
// a winner whose bond in force (the effective active bond of the current
// epoch) is below worker_bond_order_value_multiple times the order's value.
// Like the tier floor (workerBondRuleRefusal) it refuses this record and
// nothing else: the order goes to another Worker or fails without a charge.
// It is not a self-ineligibility, because an honest Worker cannot always
// know the figure the record height will see: a top-up raises the active
// bond at once but the effective bond only from the next epoch, a slash on
// another order lowers it between the ticket and the record, and the rule
// itself starts at an upgrade height. A tombstoned or unbonding winner is
// left to dispatchWinnerBondRefusal, which still treats it as ineligible.
func dispatchWinnerOrderMultipleRefusal(bond hubtypes.ServiceBondSnapshot, orderValue uint64, orderValueMultiple uint32) error {
	if bond.Status == hubtypes.ServiceBondStatusTombstoned || bond.Status == hubtypes.ServiceBondStatusUnbonding {
		return nil
	}
	if hubtypes.BondBelowOrderMultiple(bond.EffectiveActiveBond, orderValue, orderValueMultiple) {
		return fmt.Errorf("winner effective bond %d is below worker_bond_order_value_multiple %d x the order value %d", bond.EffectiveActiveBond, orderValueMultiple, orderValue)
	}
	return nil
}

// dispatchWinnerBondRefusal names why the winner's bond cannot take the duty
// under the admission mode of its snapshot, or UNSPECIFIED when it can. The
// order-value multiple is checked before it, without a fault
// (dispatchWinnerOrderMultipleRefusal).
func dispatchWinnerBondRefusal(bond hubtypes.ServiceBondSnapshot, minStake uint64, stakeless bool, inflightCap uint32) types.DispatchWinnerIneligibleReasonV1 {
	switch {
	case bond.Status == hubtypes.ServiceBondStatusTombstoned:
		return types.DispatchWinnerIneligibleReasonV1_DISPATCH_WINNER_INELIGIBLE_REASON_V1_TOMBSTONED
	case bond.Status == hubtypes.ServiceBondStatusUnbonding:
		return types.DispatchWinnerIneligibleReasonV1_DISPATCH_WINNER_INELIGIBLE_REASON_V1_UNBONDING
	case stakeless && bond.EffectiveActiveBond == 0:
		if bond.ActiveTaskLiabilityCount >= inflightCap {
			return types.DispatchWinnerIneligibleReasonV1_DISPATCH_WINNER_INELIGIBLE_REASON_V1_UNSTAKED_INFLIGHT_FULL
		}
	case !stakeless && bond.AvailableBond < minStake:
		return types.DispatchWinnerIneligibleReasonV1_DISPATCH_WINNER_INELIGIBLE_REASON_V1_BOND_INSUFFICIENT
	case bond.RequiredTaskLiability == 0 || bond.AvailableBond < bond.RequiredTaskLiability:
		return types.DispatchWinnerIneligibleReasonV1_DISPATCH_WINNER_INELIGIBLE_REASON_V1_LIABILITY_INSUFFICIENT
	}
	return types.DispatchWinnerIneligibleReasonV1_DISPATCH_WINNER_INELIGIBLE_REASON_V1_UNSPECIFIED
}

// refusedForOpenOrders reports whether a bond that dispatchWinnerBondRefusal refuses
// would cover the duty if none of it were reserved: only the Worker's open orders stand
// in the way. A bond too small in itself, unbonding or tombstoned is not such a case.
func refusedForOpenOrders(bond hubtypes.ServiceBondSnapshot, minStake uint64, stakeless bool, inflightCap uint32) bool {
	bond.AvailableBond = bond.EffectiveActiveBond
	return dispatchWinnerBondRefusal(bond, minStake, stakeless, inflightCap) == types.DispatchWinnerIneligibleReasonV1_DISPATCH_WINNER_INELIGIBLE_REASON_V1_UNSPECIFIED
}
