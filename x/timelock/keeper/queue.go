package keeper

import (
	"bytes"
	"context"
	"fmt"

	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	"github.com/cosmos/gogoproto/proto"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/timelock/types"
)

func emitTypedEvent(ctx context.Context, event proto.Message) error {
	return sdk.UnwrapSDKContext(ctx).EventManager().EmitTypedEvent(event)
}

func blockHeight(ctx context.Context) (uint64, error) {
	height := sdk.UnwrapSDKContext(ctx).BlockHeight()
	if height <= 0 {
		return 0, types.ErrInvariantBroken.Wrapf("block height is %d", height)
	}
	return uint64(height), nil
}

func blockUnix(ctx context.Context) (uint64, error) {
	seconds := sdk.UnwrapSDKContext(ctx).BlockTime().Unix()
	if seconds < 0 {
		return 0, types.ErrInvariantBroken.Wrapf("block time is %d", seconds)
	}
	return uint64(seconds), nil
}

// checkMessage applies the checks x/gov applies to a proposal message, and the
// two refusals the timelock adds. It returns the reason a message is refused.
func (k Keeper) checkMessage(msg sdk.Msg) error {
	switch msg.(type) {
	case *types.MsgQueueTimelocked:
		return fmt.Errorf("a timelocked operation cannot queue another one")
	case *govv1.MsgExecLegacyContent:
		return fmt.Errorf("a legacy proposal content only executes in the block its proposal passes in")
	}
	if validated, ok := msg.(sdk.HasValidateBasic); ok {
		if err := validated.ValidateBasic(); err != nil {
			return err
		}
	}
	signers, _, err := k.cdc.GetMsgV1Signers(msg)
	if err != nil {
		return err
	}
	if len(signers) != 1 || !bytes.Equal(signers[0], k.authority) {
		return fmt.Errorf("the governance authority must be the only signer")
	}
	if k.router.Handler(msg) == nil {
		return fmt.Errorf("no handler for %s", sdk.MsgTypeURL(msg))
	}
	return nil
}

// unpackMessages decodes the messages and checks each of them. On an error or a
// panic it returns the position of the message that was refused.
func (k Keeper) unpackMessages(ctx context.Context, packed []*codectypes.Any) ([]sdk.Msg, uint32, error) {
	messages := make([]sdk.Msg, len(packed))
	for i, message := range packed {
		if err := recovered(sdk.UnwrapSDKContext(ctx), "checking "+message.GetTypeUrl(), func() error {
			if err := k.cdc.UnpackAny(message, &messages[i]); err != nil {
				return err
			}
			if messages[i] == nil {
				return fmt.Errorf("empty message")
			}
			return k.checkMessage(messages[i])
		}); err != nil {
			return nil, uint32(i), err
		}
	}
	return messages, 0, nil
}

// onlyReplacesCanceller reports whether the operation is one parameter update
// that changes nothing but the canceller. The update has to name the version in
// force: one written against a later version could change more by the time it
// runs, and would still be out of the canceller's reach.
func (k Keeper) onlyReplacesCanceller(ctx context.Context, messages []sdk.Msg, current types.TimelockParamsV1) (bool, error) {
	if len(messages) != 1 {
		return false, nil
	}
	update, ok := messages[0].(*types.MsgUpdateTimelockParams)
	if !ok {
		return false, nil
	}
	meta, err := k.ParamsMeta.Get(ctx)
	if err != nil {
		return false, err
	}
	next := update.Params
	if update.ExpectedVersion != meta.ParamsVersion || next.CancellerAddress == current.CancellerAddress {
		return false, nil
	}
	next.CancellerAddress = current.CancellerAddress
	return next.Equal(&current), nil
}

// queueOperation stores the messages of a passed proposal until the delay is
// over. The delay is the one in force now; a later change does not move it.
func (k Keeper) queueOperation(ctx context.Context, packed []*codectypes.Any) (types.QueuedOperation, error) {
	none := types.QueuedOperation{}
	params, err := k.Params.Get(ctx)
	if err != nil {
		return none, err
	}
	if len(packed) == 0 || uint64(len(packed)) > uint64(params.MaxMessagesPerOperation) {
		return none, types.ErrInvalidOperation.Wrapf("%d messages, want 1-%d", len(packed), params.MaxMessagesPerOperation)
	}
	messages, index, err := k.unpackMessages(ctx, packed)
	if err != nil {
		return none, types.ErrInvalidOperation.Wrapf("message %d: %s", index, err)
	}
	if index, err = k.refuseUnimplemented(ctx, messages, params.MaxOperationGas); err != nil {
		return none, types.ErrInvalidOperation.Wrapf("message %d: %s", index, err)
	}
	protected, err := k.onlyReplacesCanceller(ctx, messages, params)
	if err != nil {
		return none, err
	}
	now, err := blockUnix(ctx)
	if err != nil {
		return none, err
	}
	executable, overflow := shared.CheckedAddUint64(now, params.DelaySeconds)
	if overflow {
		return none, types.ErrInvariantBroken.Wrap("executable time overflow")
	}
	height, err := blockHeight(ctx)
	if err != nil {
		return none, err
	}
	id, err := k.NextOperationID.Get(ctx)
	if err != nil {
		return none, err
	}
	next, overflow := shared.CheckedAddUint64(id, 1)
	if overflow {
		return none, types.ErrInvariantBroken.Wrap("operation id overflow")
	}
	operation := types.QueuedOperation{
		Id: id, Messages: packed, Status: types.OperationStatus_OPERATION_STATUS_QUEUED,
		QueuedTime: now, ExecutableTime: executable, QueuedHeight: height, NotCancellable: protected,
	}
	if err := k.NextOperationID.Set(ctx, next); err != nil {
		return none, err
	}
	if err := k.Operations.Set(ctx, id, operation); err != nil {
		return none, err
	}
	if err := k.Queue.Set(ctx, queueKeyOf(operation)); err != nil {
		return none, err
	}
	typeURLs := make([]string, len(packed))
	for i, message := range packed {
		typeURLs[i] = message.TypeUrl
	}
	return operation, emitTypedEvent(ctx, &types.EventOperationQueued{
		OperationId: id, ExecutableTime: executable, MessageTypeUrls: typeURLs,
	})
}

// checkCanceller refuses an address that is not the canceller_address in force. The
// caller must have authenticated it.
func (k Keeper) checkCanceller(ctx context.Context, address string) (string, error) {
	params, err := k.Params.Get(ctx)
	if err != nil {
		return "", err
	}
	if params.CancellerAddress == "" {
		return "", types.ErrInvalidCanceller.Wrap("there is no canceller")
	}
	want, err := k.addressCodec.StringToBytes(params.CancellerAddress)
	if err != nil {
		return "", types.ErrInvariantBroken.Wrapf("canceller_address: %s", err)
	}
	got, err := k.addressCodec.StringToBytes(address)
	if err != nil || !bytes.Equal(got, want) {
		return "", types.ErrInvalidCanceller.Wrapf("%q", address)
	}
	return params.CancellerAddress, nil
}

// queuedOperation returns an operation that still waits.
func (k Keeper) queuedOperation(ctx context.Context, id uint64) (types.QueuedOperation, error) {
	found, err := k.Operations.Has(ctx, id)
	if err != nil {
		return types.QueuedOperation{}, err
	}
	if !found {
		return types.QueuedOperation{}, types.ErrOperationNotFound.Wrapf("%d", id)
	}
	operation, err := k.Operations.Get(ctx, id)
	if err != nil {
		return operation, err
	}
	if operation.Status != types.OperationStatus_OPERATION_STATUS_QUEUED {
		return operation, types.ErrOperationNotQueued.Wrapf("%d is %s", id, operation.Status)
	}
	return operation, nil
}

// ExpediteUpgradeFor makes a queued software upgrade due now, in the name of
// canceller, which has to be the canceller_address in force. Every operation here
// comes from a proposal that passed, so this shortens a wait and replaces no vote.
// The operation then runs at the end of this block, which is why it works only
// once. x/custody is the only caller, so several people must have agreed; the caller
// must have authenticated the address.
func (k Keeper) ExpediteUpgradeFor(ctx context.Context, canceller string, operationID uint64, reason string) error {
	canceller, err := k.checkCanceller(ctx, canceller)
	if err != nil {
		return err
	}
	if err := types.ValidateCancelReason(reason); err != nil {
		return types.ErrInvalidReason.Wrap(err.Error())
	}
	operation, err := k.queuedOperation(ctx, operationID)
	if err != nil {
		return err
	}
	if !operation.IsSoftwareUpgrade() {
		return types.ErrNotExpeditable.Wrapf("%d is not one software upgrade", operationID)
	}
	now, err := blockUnix(ctx)
	if err != nil {
		return err
	}
	if operation.ExecutableTime <= now {
		return types.ErrNotExpeditable.Wrapf("%d is already due", operationID)
	}
	if err := k.Queue.Remove(ctx, queueKeyOf(operation)); err != nil {
		return err
	}
	before := operation.ExecutableTime
	operation.ExecutableTime = now
	operation.ExpeditedByAddress, operation.ExpediteReason = canceller, reason
	if operation.ExpeditedHeight, err = blockHeight(ctx); err != nil {
		return err
	}
	if err := k.Operations.Set(ctx, operationID, operation); err != nil {
		return err
	}
	if err := k.Queue.Set(ctx, queueKeyOf(operation)); err != nil {
		return err
	}
	return emitTypedEvent(ctx, &types.EventOperationExpedited{
		OperationId: operationID, ExpeditedByAddress: canceller, Reason: reason, PreviousExecutableTime: before,
	})
}

// CancelTimelockedFor cancels a queued operation in the name of canceller, which
// has to be the canceller_address in force. x/custody calls it when the canceller
// is a custody account; the caller must have authenticated the address. Nothing
// is written when it returns an error from a check.
func (k Keeper) CancelTimelockedFor(ctx context.Context, canceller string, operationID uint64, reason string) error {
	canceller, err := k.checkCanceller(ctx, canceller)
	if err != nil {
		return err
	}
	if err := types.ValidateCancelReason(reason); err != nil {
		return types.ErrInvalidReason.Wrap(err.Error())
	}
	operation, err := k.queuedOperation(ctx, operationID)
	if err != nil {
		return err
	}
	if operation.NotCancellable {
		return types.ErrOperationProtected.Wrapf("%d only replaces the canceller", operationID)
	}
	height, err := blockHeight(ctx)
	if err != nil {
		return err
	}
	operation.Status = types.OperationStatus_OPERATION_STATUS_CANCELLED
	operation.FinishedHeight = height
	operation.CancelledByAddress = canceller
	operation.CancelReason = reason
	if err := k.Queue.Remove(ctx, queueKeyOf(operation)); err != nil {
		return err
	}
	if err := k.Operations.Set(ctx, operationID, operation); err != nil {
		return err
	}
	return emitTypedEvent(ctx, &types.EventOperationCancelled{
		OperationId: operationID, CancelledByAddress: canceller, Reason: reason,
	})
}
