package keeper

import (
	"context"
	"errors"
	"fmt"

	"cosmossdk.io/collections"
	storetypes "cosmossdk.io/store/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/TrueOpen/node/internal/blockstep"
	"github.com/TrueOpen/node/x/shared/modulekit"
	"github.com/TrueOpen/node/x/timelock/types"
)

// EndBlocker moves the emergency upgrade on and executes the operations that are due,
// oldest first, at most max_executions_per_block of them. The emergency upgrade is
// looked at again afterwards, because an operation can change the upgrade plan. It
// never returns an error: a failed operation is recorded as failed, and an internal
// fault leaves the operation queued for the next block.
func (k Keeper) EndBlocker(ctx context.Context) error {
	var (
		params types.TimelockParamsV1
		due    []queueKey
	)
	modulekit.RunSteps(ctx, []modulekit.Step{{Name: "advance the emergency upgrade", Run: k.advanceEmergency}, {Name: "read the queue", Run: func(ctx context.Context) (err error) {
		if params, err = k.Params.Get(ctx); err != nil {
			return err
		}
		due, err = k.dueOperations(ctx, params.MaxExecutionsPerBlock)
		return err
	}}}, reportFailure)

	steps := make([]modulekit.Step, len(due))
	for i, key := range due {
		steps[i] = modulekit.Step{
			Name: fmt.Sprintf("operation %d", key.K2()),
			Run:  func(ctx context.Context) error { return k.executeOperation(ctx, key, params.MaxOperationGas) },
		}
	}
	steps = append(steps, modulekit.Step{Name: "check the plan of the emergency upgrade", Run: k.reconcileEmergency})
	modulekit.RunSteps(ctx, steps, reportFailure)
	return nil
}

func reportFailure(ctx context.Context, step string, err error) {
	sdk.UnwrapSDKContext(ctx).Logger().Error("timelock step failed", "step", step, "error", err)
}

// dueOperations leaves out the ordinary upgrades while an emergency upgrade is planned.
func (k Keeper) dueOperations(ctx context.Context, limit uint32) ([]queueKey, error) {
	now, err := blockUnix(ctx)
	if err != nil {
		return nil, err
	}
	planned, err := k.emergencyPlanned(ctx)
	if err != nil {
		return nil, err
	}
	var due []queueKey
	err = k.Queue.Walk(ctx, collections.NewPrefixUntilPairRange[uint64, uint64](now), func(key queueKey) (bool, error) {
		if planned {
			// An upgrade would overwrite the emergency plan. It waits, takes no place in
			// the block, and what is behind it goes on. An operation that cannot be read
			// is executed, which records the failure.
			if operation, err := k.Operations.Get(ctx, key.K2()); err == nil && operation.SchedulesUpgrade() {
				return false, nil
			}
		}
		due = append(due, key)
		return uint64(len(due)) >= uint64(limit), nil
	})
	return due, err
}

// executeOperation runs one due operation and records the outcome. The error it
// returns is an internal fault, not a failed message.
func (k Keeper) executeOperation(ctx context.Context, key queueKey, gasLimit uint64) error {
	id := key.K2()
	if err := k.Queue.Remove(ctx, key); err != nil {
		return err
	}
	operation, err := k.Operations.Get(ctx, id)
	if errors.Is(err, collections.ErrNotFound) || errors.Is(err, collections.ErrEncoding) {
		// An unreadable row cannot be recorded as failed. Dropping it from the
		// queue keeps it from taking a slot in every block.
		reportFailure(ctx, fmt.Sprintf("operation %d", id), err)
		return emitTypedEvent(ctx, &types.EventOperationFailed{OperationId: id, FailureReason: "the operation cannot be read"})
	}
	if err != nil {
		return err
	}
	// An operation executed earlier in this block may have cancelled it.
	if operation.Status != types.OperationStatus_OPERATION_STATUS_QUEUED {
		return nil
	}
	if operation.FinishedHeight, err = blockHeight(ctx); err != nil {
		return err
	}
	// A message type this binary no longer knows would also make the row
	// impossible to export, so x/gov drops such messages, and so does this.
	unpack := func() error { return operation.UnpackInterfaces(k.cdc) }
	if err := recovered(sdk.UnwrapSDKContext(ctx), "decoding the messages", unpack); err != nil {
		reportFailure(ctx, fmt.Sprintf("operation %d", id), err)
		operation.Messages = nil
		return k.recordFailure(ctx, operation, 0, "the messages cannot be decoded")
	}

	// The final status is written before the messages run, so none of them can
	// cancel the operation it belongs to. A failure discards it with the rest.
	cacheCtx, write := sdk.UnwrapSDKContext(ctx).CacheContext()
	operation.Status = types.OperationStatus_OPERATION_STATUS_EXECUTED
	if err := k.Operations.Set(cacheCtx, id, operation); err != nil {
		return err
	}
	index, err := k.runMessages(cacheCtx.WithGasMeter(storetypes.NewGasMeter(gasLimit)), operation)
	if err != nil {
		return k.recordFailure(ctx, operation, index, err.Error())
	}
	write()
	return emitTypedEvent(ctx, &types.EventOperationExecuted{OperationId: id})
}

func (k Keeper) recordFailure(ctx context.Context, operation types.QueuedOperation, index uint32, reason string) error {
	operation.Status = types.OperationStatus_OPERATION_STATUS_FAILED
	operation.FailedMessageIndex = index
	operation.FailureReason = types.FailureReason(reason)
	if err := k.Operations.Set(ctx, operation.Id, operation); err != nil {
		return err
	}
	return emitTypedEvent(ctx, &types.EventOperationFailed{
		OperationId: operation.Id, FailedMessageIndex: index, FailureReason: operation.FailureReason,
	})
}

// runMessages checks the messages again, since the binary may have changed
// while they waited, and hands them to the same router x/gov uses.
func (k Keeper) runMessages(ctx sdk.Context, operation types.QueuedOperation) (uint32, error) {
	messages, index, err := k.unpackMessages(ctx, operation.Messages)
	if err != nil {
		return index, err
	}
	for i, msg := range messages {
		if err := k.runMessage(ctx, msg); err != nil {
			return uint32(i), err
		}
	}
	return 0, nil
}

// refuseUnimplemented refuses a message whose handler is not part of this binary,
// so that it does not wait only to fail. It tries every message in a cache it
// throws away and looks at nothing but the Unimplemented code: whatever else goes
// wrong now may be right when the operation is due.
func (k Keeper) refuseUnimplemented(ctx context.Context, messages []sdk.Msg, gasLimit uint64) (uint32, error) {
	meter := storetypes.NewGasMeter(gasLimit)
	for i, msg := range messages {
		cacheCtx, _ := sdk.UnwrapSDKContext(ctx).CacheContext()
		if err := k.runMessage(cacheCtx.WithGasMeter(meter), msg); status.Code(err) == codes.Unimplemented {
			return uint32(i), fmt.Errorf("%s is not implemented by this binary", sdk.MsgTypeURL(msg))
		}
	}
	return 0, nil
}

func (k Keeper) runMessage(ctx sdk.Context, msg sdk.Msg) error {
	return recovered(ctx, sdk.MsgTypeURL(msg), func() error {
		result, err := k.router.Handler(msg)(ctx, msg)
		if err != nil {
			return err
		}
		// The handler collects its events apart from the context it is given.
		ctx.EventManager().EmitEvents(result.GetEvents())
		return nil
	})
}

// recovered turns running out of gas, and a panic that blockstep.Call takes for a
// failure of run, into an error. All code that depends on the type of a queued
// message runs in it, so that a message that fails gives up its place in the
// queue. A panic that may be a fault of this node alone is passed on.
func recovered(ctx sdk.Context, what string, run func() error) (err error) {
	defer func() {
		if cause := recover(); cause != nil {
			if _, outOfGas := cause.(storetypes.ErrorOutOfGas); !outOfGas {
				panic(cause)
			}
			err = fmt.Errorf("out of gas: the operation limit is %d", ctx.GasMeter().Limit())
		}
	}()
	err = blockstep.Call(ctx, func(context.Context) error { return run() })
	if errors.Is(err, blockstep.ErrPanic) {
		// The reason is consensus state, so it is a fixed text. The log has the panic.
		return fmt.Errorf("%s panicked", what)
	}
	return err
}
