package keeper

import (
	"context"
	"errors"
	"fmt"

	"github.com/TrueOpen/node/x/task/types"
)

// workerLinkedError refuses a record to a Worker that too few Verifier entities of its
// (model, environment class) are apart from (v1WorkerCover). The cause is the Worker's own
// address set, and the Task Builder did what it owed, so the ticket is marked as one that
// no dispatch compensation is owed for. It is nobody's fault: nothing is counted against
// the Worker and the pair takes the orders of its other Workers.
type workerLinkedError struct{ apart, entities, required uint32 }

func (e *workerLinkedError) Error() string {
	return fmt.Sprintf("%d of the %d Verifier entities of the model and environment class are apart from the Worker, %d are needed",
		e.apart, e.entities, e.required)
}

func (e *workerLinkedError) Unwrap() error {
	return rejectDispatch(types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_WORKER_VERIFIERS_LINKED, errors.New(e.Error()))
}

func refusedForLink(err error) bool {
	var linked *workerLinkedError
	return errors.As(err, &linked)
}

// linkedRefusalOn reports a chain on which a record can be refused for the Worker's
// link to the Verifiers: the V1 protocol with force_reference_majority off.
func linkedRefusalOn(params types.TaskParamsV1) bool {
	return v1TaskEnabled(params) && !params.Verification.ForceReferenceMajority
}

// linkedBehindRejected reports whether an order that is refused for the one before it
// would have been refused for the Worker's link anyway. It runs the C3 admission on a
// context the caller drops, so nothing it writes is kept.
func (k Keeper) linkedBehindRejected(ctx context.Context, entry *types.DispatchEntryV1, params types.TaskParamsV1, height uint64) (error, error) {
	order := entry.SignedOrder.Order
	taskID, err := types.DeriveTaskIDFromRawSession(order.SessionId, order.OrderSequence)
	if err != nil {
		return nil, nil
	}
	err = k.v1AdmitDispatch(ctx, types.NewTaskKey(taskID[:]), entry.WinnerTicket.Target.OperatorAddress, order.ModelId, order.EarliestSubmitHeight, height, params)
	if err == nil || refusedForLink(err) {
		return err, nil
	}
	if _, business := dispatchRejectionCode(err); business {
		return nil, nil
	}
	return nil, err
}
