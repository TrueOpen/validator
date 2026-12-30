package keeper

import (
	"bytes"
	"context"
	"fmt"

	"cosmossdk.io/collections"
	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	internaltypes "github.com/TrueOpen/node/x/task/internal/types"
	"github.com/TrueOpen/node/x/task/types"
)

type dispatchWinnerIneligibleError struct {
	reason types.DispatchWinnerIneligibleReasonV1
	// receiptOnly keeps the exclusion receipt and leaves out the fault and the
	// performance count.
	receiptOnly bool
}

func (e *dispatchWinnerIneligibleError) Error() string {
	return "authenticated dispatch winner is ineligible: " + e.reason.String()
}
func (e *dispatchWinnerIneligibleError) Unwrap() error {
	return rejectDispatch(types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_WINNER_NOT_ELIGIBLE, fmt.Errorf("winner self-ineligibility"))
}

// recordDispatchWinnerIneligible is the sole rejected-entry write exception.
// The entry cache has already been discarded; the batch cache owns both this
// receipt and the count-only fault, so a later fatal error still rolls them back.
func (k Keeper) recordDispatchWinnerIneligible(ctx context.Context, entry *types.DispatchEntryV1, ineligible *dispatchWinnerIneligibleError, height uint64) error {
	ticket, order := entry.WinnerTicket, entry.SignedOrder.Order
	hash, added, err := k.excludeDispatchTicket(ctx, entry, ineligible.reason, height)
	if err != nil || !added || ineligible.receiptOnly {
		return err
	}
	if _, err = k.hubKeeper.ApplyTaskRoleFault(ctx, hubtypes.TaskRoleFaultFact{SessionID: order.SessionId, TaskID: ticket.TaskId, OperatorAddress: ticket.Target.OperatorAddress, Duty: shared.DutyWorker, FaultType: hubtypes.FaultTypeWorkerDispatchIneligible, ClassificationSource: shared.FailureClassificationSource_FAILURE_CLASSIFICATION_SOURCE_OBJECTIVE_EVIDENCE, EvidenceDigest: hash[:], SlashBps: 0, Height: height}); err != nil {
		return err
	}
	// A winner the chain refused counts as one dispatch and one reject.
	k.notePerformance(ctx, "ineligible winner", func(ctx context.Context) error {
		bucket, _, err := k.taskPerformanceBucket(ctx, order.ModelId, order.ProfileVersion)
		if err != nil {
			return err
		}
		return k.hubKeeper.RecordDispatchIneligible(ctx, ticket.Target.OperatorAddress, bucket, height)
	})
	return nil
}

// excludeDispatchTicket marks a ticket that no compensation is owed for. It reports
// false for one that is marked already.
func (k Keeper) excludeDispatchTicket(ctx context.Context, entry *types.DispatchEntryV1, reason types.DispatchWinnerIneligibleReasonV1, height uint64) ([32]byte, bool, error) {
	ticket, order := entry.WinnerTicket, entry.SignedOrder.Order
	hash, err := dispatchMaterialDigest(dispatchTicketMessageName, ticket)
	if err != nil {
		return hash, false, err
	}
	if old, err := k.DispatchWinnerIneligible.Get(ctx, hash[:]); err == nil {
		if !bytes.Equal(old.TaskId, ticket.TaskId) {
			return hash, false, fmt.Errorf("ineligible winner receipt scope conflict")
		}
		return hash, false, nil
	} else if !errIsNotFound(err) {
		return hash, false, err
	}
	params, err := k.ParamsForSession(ctx, order.SessionId)
	if err != nil {
		return hash, false, err
	}
	_, closeHeight, err := dispatchWindowBounds(order.EarliestSubmitHeight, ticket.BoundChangeHeight, params.Dispatch.RecordDeadlineBlocks, params.Dispatch.DispatchCompensationClaimWindowBlocks)
	if err != nil {
		return hash, false, err
	}
	row := types.DispatchWinnerIneligibleState{DispatchTicketHash: hash[:], TaskId: bytes.Clone(ticket.TaskId), WorkerOperatorAddress: ticket.Target.OperatorAddress, Reason: reason, RejectedHeight: height, ClaimWindowCloseHeight: closeHeight}
	if err := k.writeDispatchWinnerIneligible(ctx, row); err != nil {
		return hash, false, err
	}
	return hash, true, nil
}

func (k Keeper) writeDispatchWinnerIneligible(ctx context.Context, row types.DispatchWinnerIneligibleState) error {
	if err := types.ValidateDispatchWinnerIneligible(row); err != nil {
		return err
	}
	worker, err := k.sessionAddressToStore("ineligible Worker", row.WorkerOperatorAddress)
	if err != nil {
		return err
	}
	if err := k.DispatchWinnerIneligible.Set(ctx, row.DispatchTicketHash, internaltypes.DispatchWinnerIneligibleStoreState{DispatchTicketHash: bytes.Clone(row.DispatchTicketHash), TaskId: bytes.Clone(row.TaskId), WorkerOperatorAddress: worker, Reason: int32(row.Reason), RejectedHeight: row.RejectedHeight, ClaimWindowCloseHeight: row.ClaimWindowCloseHeight}); err != nil {
		return err
	}
	params, err := k.Params.Get(ctx)
	if err != nil {
		return err
	}
	prune, overflow := shared.CheckedHeightAddV1(row.RejectedHeight, params.Dispatch.DispatchRecordRetentionBlocks)
	if overflow {
		return fmt.Errorf("winner exclusion retention overflows")
	}
	return k.DispatchWinnerIneligiblePrune.Set(ctx, collections.Join(max(prune, row.ClaimWindowCloseHeight), row.DispatchTicketHash))
}

// ProjectDispatchWinnerIneligibleStore restores the public exclusion receipt.
func (k Keeper) ProjectDispatchWinnerIneligibleStore(state internaltypes.DispatchWinnerIneligibleStoreState) (types.DispatchWinnerIneligibleState, error) {
	worker, err := k.sessionAddressFromStore("ineligible Worker", state.WorkerOperatorAddress)
	if err != nil {
		return types.DispatchWinnerIneligibleState{}, err
	}
	row := types.DispatchWinnerIneligibleState{DispatchTicketHash: bytes.Clone(state.DispatchTicketHash), TaskId: bytes.Clone(state.TaskId), WorkerOperatorAddress: worker, Reason: types.DispatchWinnerIneligibleReasonV1(state.Reason), RejectedHeight: state.RejectedHeight, ClaimWindowCloseHeight: state.ClaimWindowCloseHeight}
	return row, types.ValidateDispatchWinnerIneligible(row)
}
