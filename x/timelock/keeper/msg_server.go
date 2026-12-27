package keeper

import (
	"bytes"
	"context"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/timelock/types"
)

type msgServer struct {
	types.UnimplementedMsgServer
	k Keeper
}

func NewMsgServerImpl(k Keeper) types.MsgServer { return &msgServer{k: k} }

func (k Keeper) requireAuthority(address string) error {
	got, err := k.addressCodec.StringToBytes(address)
	if err != nil || !bytes.Equal(got, k.authority) {
		return types.ErrInvalidAuthority.Wrapf("%q", address)
	}
	return nil
}

func (m *msgServer) QueueTimelocked(ctx context.Context, req *types.MsgQueueTimelocked) (*types.MsgQueueTimelockedResponse, error) {
	if err := m.k.requireAuthority(req.Authority); err != nil {
		return nil, err
	}
	operation, err := m.k.queueOperation(ctx, req.Messages)
	if err != nil {
		return nil, err
	}
	return &types.MsgQueueTimelockedResponse{OperationId: operation.Id, ExecutableTime: operation.ExecutableTime}, nil
}

func (m *msgServer) CancelTimelocked(ctx context.Context, req *types.MsgCancelTimelocked) (*types.MsgCancelTimelockedResponse, error) {
	if err := m.k.CancelTimelockedFor(ctx, req.CancellerAddress, req.OperationId, req.Reason); err != nil {
		return nil, err
	}
	return &types.MsgCancelTimelockedResponse{Status: shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED}, nil
}

func (m *msgServer) UpdateTimelockParams(ctx context.Context, req *types.MsgUpdateTimelockParams) (*types.MsgUpdateTimelockParamsResponse, error) {
	if err := m.k.requireAuthority(req.Authority); err != nil {
		return nil, err
	}
	meta, err := m.k.ParamsMeta.Get(ctx)
	if err != nil {
		return nil, err
	}
	if req.ExpectedVersion != meta.ParamsVersion {
		return nil, types.ErrParamsVersionMismatch.Wrapf("expected %d, current %d", req.ExpectedVersion, meta.ParamsVersion)
	}
	if err := m.k.checkParams(ctx, req.Params); err != nil {
		return nil, types.ErrInvalidParams.Wrap(err.Error())
	}
	if err := m.k.checkNewCanceller(ctx, req.Params.CancellerAddress); err != nil {
		return nil, err
	}
	version, overflow := shared.CheckedAddUint64(meta.ParamsVersion, 1)
	if overflow {
		return nil, types.ErrInvariantBroken.Wrap("params version overflow")
	}
	height, err := blockHeight(ctx)
	if err != nil {
		return nil, err
	}
	if err := m.k.Params.Set(ctx, req.Params); err != nil {
		return nil, err
	}
	if err := m.k.ParamsMeta.Set(ctx, types.TimelockParamsMetaState{ParamsVersion: version, UpdatedHeight: height}); err != nil {
		return nil, err
	}
	if err := emitTypedEvent(ctx, &types.EventTimelockParamsUpdated{OldVersion: meta.ParamsVersion, NewVersion: version}); err != nil {
		return nil, err
	}
	return &types.MsgUpdateTimelockParamsResponse{
		NewVersion: version, Status: shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED,
	}, nil
}

// checkNewCanceller refuses a canceller that this chain must not have. An update that
// leaves the canceller alone passes.
func (k Keeper) checkNewCanceller(ctx context.Context, address string) error {
	current, err := k.Params.Get(ctx)
	if err != nil || current.CancellerAddress == address {
		return err
	}
	if err := k.CheckWiring(); err != nil {
		return types.ErrInvariantBroken.Wrap(err.Error())
	}
	if err := k.late.checkCanceller(ctx, address); err != nil {
		return types.ErrInvalidParams.Wrapf("canceller_address: %s", err)
	}
	return nil
}
