package keeper

import (
	"context"
	"testing"

	errorsmod "cosmossdk.io/errors"
	"github.com/stretchr/testify/require"

	"cosmossdk.io/collections"
	"github.com/TrueOpen/node/x/task/types"
)

// No panel enters the reference stage any more, but a task may still be in it, and its
// messages are still served. The tests of those handlers put the task there.

// v1PanelToReference puts a panel into the reference stage: the reference window runs
// from the material lock, and every in-flight slot is released.
func (k Keeper) v1PanelToReference(ctx context.Context, panel *types.V1PanelAssignmentState, reason types.ReferenceArbReasonV1, params types.TaskParamsV1, height uint64) error {
	panel.Stage, panel.AwaitingReferenceArb, panel.ReferenceArbReason = types.V1PanelStageV1_V1_PANEL_STAGE_V1_REFERENCE, true, reason
	// No substitute is woken with the reference group: release them.
	if err := k.v1SyncSubstituteIndex(ctx, *panel); err != nil {
		return err
	}
	panel.ReferenceRequestedHeight, panel.NextDueHeight = height, 0
	if v1StepSeedPending(*panel) {
		// The reference window runs from the step seed (v1PanelSeedDue).
		panel.ReferenceArbDeadlineHeight, panel.NextDueHeight = 0, v1StepSeedPollHeight(*panel, height)
	} else if panel.MaterialLockedHeight != 0 {
		deadline, overflow := checkedHeightAdd(height, params.Verification.ReferenceWindowBlocks)
		if overflow {
			return errorsmod.Wrap(types.ErrInvariantBroken, "reference window overflows")
		}
		panel.ReferenceArbDeadlineHeight, panel.NextDueHeight = deadline, deadline
	}
	votes, err := k.v1PanelVotes(ctx, panel.TaskId)
	if err != nil {
		return err
	}
	for _, vote := range votes {
		if vote.HoldsInflight {
			if err := k.v1ReleaseSeat(ctx, &vote); err != nil {
				return err
			}
			if err := k.v1SetVote(ctx, vote); err != nil {
				return err
			}
		}
	}
	if err := k.v1BacklogReferenceEnter(ctx, panel.ModelId, panel.RequiredEnvClassId, params, height); err != nil {
		return err
	}
	return emitTypedEvent(ctx, &types.EventV1ReferenceArbRequested{
		TaskId: v1CloneBytes(panel.TaskId), Reason: reason, DeadlineHeight: panel.ReferenceArbDeadlineHeight,
	})
}

// toReference puts the fixture task into the reference stage at height.
func (f *v1C3Fixture) toReference(t *testing.T, reason types.ReferenceArbReasonV1, height uint64) types.V1PanelAssignmentState {
	t.Helper()
	ctx := f.at(int64(height))
	panel := f.panel(t)
	oldDue := panel.NextDueHeight
	require.NoError(t, f.keeper.V1C3.AssignQueue.Remove(ctx, types.NewV1PanelQueueKey(panel)))
	if panel.ReferenceRequestedHeight != 0 {
		require.NoError(t, f.keeper.v1PanelWaitOver(ctx, &panel, f.v1Params, height))
	}
	if lock, err := f.keeper.V1C2.MaterialLock.Get(ctx, f.taskKey); err == nil && lock.Phase == types.V1MaterialPhaseV1_V1_MATERIAL_PHASE_V1_LOCKED {
		if panel.MaterialLockedHeight == 0 {
			panel.MaterialLockedHeight = height
		}
	}
	require.NoError(t, f.keeper.v1PanelToReference(ctx, &panel, reason, f.v1Params, height))
	require.NoError(t, f.keeper.v1SavePanel(ctx, panel, oldDue))
	return panel
}

// holdPanel keeps the votes of the panel from being counted, with a fourth open
// commitment, until the returned function is called.
func (f *v1C3Fixture) holdPanel(t *testing.T) func() {
	t.Helper()
	open := c3Addr(0x9f)
	raw, err := f.keeper.addressCodec.StringToBytes(open)
	require.NoError(t, err)
	require.NoError(t, f.keeper.v1SetVote(f.ctx, types.V1PanelVoteState{TaskId: f.taskID, Verifier: open, CommitHash: bytes32(0x9f)}))
	return func() {
		require.NoError(t, f.keeper.V1C3.Vote.Remove(f.ctx, collections.Join(types.Hash32Key(f.taskID), types.AddrKey(raw))))
	}
}

// revealToReference reveals the three votes and puts the task into the reference stage,
// as a panel whose votes did not agree once was.
func (f *v1C3Fixture) revealToReference(t *testing.T, primaries []string, results [3]c3Result, reason types.ReferenceArbReasonV1) {
	t.Helper()
	release := f.holdPanel(t)
	for i, verifier := range primaries {
		require.NoError(t, f.reveal(t, verifier, results[i], uint64(30+i)))
	}
	release()
	f.toReference(t, reason, 33)
}
