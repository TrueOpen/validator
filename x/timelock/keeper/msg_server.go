package keeper

import (
	"bytes"
	"context"
	"errors"

	"cosmossdk.io/collections"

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
	next := req.Params
	if err := m.k.keepCanceller(ctx, &next); err != nil {
		return nil, err
	}
	version, err := m.k.storeParams(ctx, next)
	if err != nil {
		return nil, err
	}
	return &types.MsgUpdateTimelockParamsResponse{
		NewVersion: version, Status: shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED,
	}, nil
}

func (m *msgServer) AcceptTimelockCanceller(ctx context.Context, req *types.MsgAcceptTimelockCanceller) (*types.MsgAcceptTimelockCancellerResponse, error) {
	version, err := m.k.acceptCanceller(ctx, req.CancellerAddress)
	if err != nil {
		return nil, err
	}
	return &types.MsgAcceptTimelockCancellerResponse{
		NewVersion: version, Status: shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED,
	}, nil
}

func (m *msgServer) SignEmergencyUpgrade(ctx context.Context, req *types.MsgSignEmergencyUpgrade) (*types.MsgSignEmergencyUpgradeResponse, error) {
	changed, err := m.k.signEmergency(ctx, req)
	if err != nil {
		return nil, err
	}
	status := shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED
	if !changed {
		status = shared.MutationStatusV1_MUTATION_STATUS_V1_NOOP
	}
	return &types.MsgSignEmergencyUpgradeResponse{Status: status}, nil
}

// storeParams writes params, which the caller has checked, under the next version.
func (k Keeper) storeParams(ctx context.Context, params types.TimelockParamsV1) (uint64, error) {
	meta, err := k.ParamsMeta.Get(ctx)
	if err != nil {
		return 0, err
	}
	version, overflow := shared.CheckedAddUint64(meta.ParamsVersion, 1)
	if overflow {
		return 0, types.ErrInvariantBroken.Wrap("params version overflow")
	}
	height, err := blockHeight(ctx)
	if err != nil {
		return 0, err
	}
	if err := k.Params.Set(ctx, params); err != nil {
		return 0, err
	}
	if err := k.ParamsMeta.Set(ctx, types.TimelockParamsMetaState{ParamsVersion: version, UpdatedHeight: height}); err != nil {
		return 0, err
	}
	return version, emitTypedEvent(ctx, &types.EventTimelockParamsUpdated{OldVersion: meta.ParamsVersion, NewVersion: version})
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

// pendingCanceller returns the canceller governance named and that has not accepted, or
// an empty address.
func (k Keeper) pendingCanceller(ctx context.Context) (string, error) {
	address, err := k.PendingCanceller.Get(ctx)
	if errors.Is(err, collections.ErrNotFound) {
		return "", nil
	}
	return address, err
}

// keepCanceller changes params so that the present canceller stays in its seat while
// another one that they name has not accepted: a wrong address must not leave the chain
// without anyone who can cancel. Params that name the present canceller withdraw an
// earlier choice, and so do params without a canceller, which apply at once.
func (k Keeper) keepCanceller(ctx context.Context, params *types.TimelockParamsV1) error {
	current, err := k.Params.Get(ctx)
	if err != nil {
		return err
	}
	before, err := k.pendingCanceller(ctx)
	if err != nil {
		return err
	}
	named := params.CancellerAddress
	switch named {
	case "":
	case current.CancellerAddress:
		named = ""
	default:
		params.CancellerAddress = current.CancellerAddress
	}
	if named == before {
		return nil
	}
	if named == "" {
		err = k.PendingCanceller.Remove(ctx)
	} else {
		err = k.PendingCanceller.Set(ctx, named)
	}
	if err != nil {
		return err
	}
	return emitTypedEvent(ctx, &types.EventCancellerProposed{PendingCancellerAddress: named})
}

// AcceptCancellerFor gives address the seat of the canceller. x/custody calls it; the
// caller must have authenticated the address.
func (k Keeper) AcceptCancellerFor(ctx context.Context, address string) error {
	_, err := k.acceptCanceller(ctx, address)
	return err
}

func (k Keeper) acceptCanceller(ctx context.Context, address string) (uint64, error) {
	pending, err := k.pendingCanceller(ctx)
	if err != nil {
		return 0, err
	}
	if pending == "" || address != pending {
		return 0, types.ErrNotPendingCanceller.Wrapf("%q", address)
	}
	// What the account may do can have changed since it was named.
	if err := k.checkNewCanceller(ctx, pending); err != nil {
		return 0, err
	}
	params, err := k.Params.Get(ctx)
	if err != nil {
		return 0, err
	}
	old := params.CancellerAddress
	params.CancellerAddress = pending
	version, err := k.storeParams(ctx, params)
	if err != nil {
		return 0, err
	}
	if err := k.PendingCanceller.Remove(ctx); err != nil {
		return 0, err
	}
	return version, emitTypedEvent(ctx, &types.EventCancellerAccepted{OldCancellerAddress: old, NewCancellerAddress: pending})
}
