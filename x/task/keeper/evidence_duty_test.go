package keeper

import (
	"context"
	"testing"

	"cosmossdk.io/collections"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// dutyHub keeps the evidence responsibilities the way the Hub does: only a
// Builder with an active service key takes one, and a missing row is not found.
type dutyHub struct {
	*dispatchTestHub
	held map[string]uint64
}

func (h *dutyHub) key(operator string, taskID []byte) string { return operator + string(taskID) }

func (h *dutyHub) AcquireBusObjectiveEvidenceResponsibility(ctx context.Context, locator shared.BusObjectiveEvidenceResponsibilityV1) (shared.BusObjectiveEvidenceResponsibilityReceiptV1, error) {
	binding, err := h.GetDispatchServiceProofKey(ctx, shared.ParticipantType_PARTICIPANT_TYPE_BUILDER, locator.BuilderOperator)
	if err != nil {
		return shared.BusObjectiveEvidenceResponsibilityReceiptV1{}, err
	}
	if binding.Status != hubtypes.ServiceKeyStatusActive {
		return shared.BusObjectiveEvidenceResponsibilityReceiptV1{}, hubtypes.ErrInvalidServiceProvider
	}
	h.held[h.key(locator.BuilderOperator, locator.TaskId)] = locator.ServiceAuthorizationNonce
	return stubBusObjectiveEvidenceResponsibilityReceipt(locator, true), nil
}

func (h *dutyHub) ReadBusObjectiveEvidenceResponsibility(_ context.Context, operator string, _, taskID []byte) (shared.BusObjectiveEvidenceResponsibilityReceiptV1, error) {
	nonce, found := h.held[h.key(operator, taskID)]
	if !found {
		return shared.BusObjectiveEvidenceResponsibilityReceiptV1{}, collections.ErrNotFound
	}
	return shared.BusObjectiveEvidenceResponsibilityReceiptV1{BuilderOperator: operator, TaskId: taskID, ServiceAuthorizationNonce: nonce, Active: true}, nil
}

func (h *dutyHub) ReleaseBusObjectiveEvidenceResponsibility(_ context.Context, locator shared.BusObjectiveEvidenceResponsibilityV1) (shared.BusObjectiveEvidenceResponsibilityReceiptV1, error) {
	delete(h.held, h.key(locator.BuilderOperator, locator.TaskId))
	return stubBusObjectiveEvidenceResponsibilityReceipt(locator, false), nil
}

func (h *dutyHub) setKeyStatus(t *testing.T, operator string, state hubtypes.ServiceKeyStatus) {
	t.Helper()
	if h.bindings == nil {
		h.bindings = map[string]hubtypes.CurrentServiceKeySnapshot{}
	}
	binding, err := h.GetCurrentServiceKey(context.Background(), shared.ParticipantTypeBuilder, operator)
	require.NoError(t, err)
	binding.Status = state
	h.bindings[operator] = binding
}

func TestEvidenceDutyFollowsTheServiceKeyAtAdmission(t *testing.T) {
	f := newDispatchFixture(t)
	hub := &dutyHub{dispatchTestHub: f.hub, held: map[string]uint64{}}
	f.keeper.hubKeeper = hub
	first, second, third := f.hub.builders[0], f.hub.builders[1], f.hub.builders[2]
	holds := func(builder string, taskID []byte) bool { return hub.held[hub.key(builder, taskID)] != 0 }
	acts := func(builder string, taskID []byte) error {
		_, err := f.keeper.taskBuilderOfSubmitter(f.ctx, types.NewTaskKey(taskID), taskID, builder)
		selection, loadErr := f.keeper.loadActiveTaskBuilderSelection(f.ctx, types.NewTaskKey(taskID), taskID)
		require.NoError(t, loadErr)
		_, authorizeErr := f.keeper.authorizeTaskBuilder(f.ctx, selection, builder)
		require.Equal(t, status.Code(err), status.Code(authorizeErr))
		return err
	}
	release := func(taskID []byte) {
		core, err := f.keeper.TaskCore.Get(f.ctx, types.NewTaskKey(taskID))
		require.NoError(t, err)
		selection, err := f.keeper.loadActiveTaskBuilderSelection(f.ctx, types.NewTaskKey(taskID), taskID)
		require.NoError(t, err)
		require.NoError(t, f.keeper.releaseTaskBuilderEvidenceResponsibilities(f.ctx, core, selection))
	}

	// Admitted while every key is active. A key that goes away later takes no
	// duty with it.
	before := f.entry(t, f.signedOrder(t, 0, f.ownerKey), first)
	f.record(t, before)
	hub.setKeyStatus(t, second, hubtypes.ServiceKeyStatusRevoked)
	require.True(t, holds(second, before.Record.TaskId))

	// Admitted without the second key: the order is recorded, and the other two
	// take the duty.
	during := f.entry(t, f.signedOrder(t, 1, f.ownerKey), first)
	f.record(t, during)
	require.True(t, holds(first, during.Record.TaskId))
	require.False(t, holds(second, during.Record.TaskId))
	require.True(t, holds(third, during.Record.TaskId))

	// With a key again it is back in the orders it has a duty for, and in the
	// next one, but has no part in the order it missed.
	hub.setKeyStatus(t, second, hubtypes.ServiceKeyStatusActive)
	after := f.entry(t, f.signedOrder(t, 2, f.ownerKey), first)
	f.record(t, after)
	require.NoError(t, acts(second, before.Record.TaskId))
	require.Equal(t, codes.PermissionDenied, status.Code(acts(second, during.Record.TaskId)))
	require.NoError(t, acts(third, during.Record.TaskId))
	require.NoError(t, acts(second, after.Record.TaskId))
	receipt := types.SignedMaterialReceiptV1{TaskId: during.Record.TaskId, ServiceAuthorizationNonce: 1}
	require.ErrorContains(t, f.keeper.v1VerifyMaterialReceiptSignature(f.ctx, types.NewTaskKey(during.Record.TaskId), second, receipt), "no active service key")

	// Cleanup releases what was taken, whatever the key is by then.
	hub.setKeyStatus(t, second, hubtypes.ServiceKeyStatusRevoked)
	for _, entry := range []*types.DispatchEntryV1{before, during, after} {
		release(entry.Record.TaskId)
	}
	require.Empty(t, hub.held)
}
