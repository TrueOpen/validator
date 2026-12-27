package keeper

import (
	"testing"

	"github.com/stretchr/testify/require"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// newLateUnsubmittedFixture is newV1C2Fixture with the task dispatched under
// late_unsubmitted_rule 1.
func newLateUnsubmittedFixture(t *testing.T, tune func(*types.VerificationParamsV1)) *v1Fixture {
	t.Helper()
	f := newV1FixtureUndispatched(t, false)
	params, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	params.Verification.AnchorLateWindowBlocks = c2LateWindow
	params.Verification.BatchPublicationWindowBlocks = c2PublishWindow
	params = params.WithRecommendedLateUnsubmitted()
	if tune != nil {
		tune(&params.Verification)
	}
	require.NoError(t, params.Validate())
	require.NoError(t, f.keeper.Params.Set(f.ctx, params))
	f.v1Params = params
	panel := &v1TestPanel{windows: V1MaterialWindows{Upload: c2UploadWindow, Reupload: c2ReuploadWindow, Verify: c2VerifyWindow, Reference: 20}}
	f.keeper = f.keeper.WithV1AuditHooks(v1C2CompleteHooks{NewV1ConsequenceHooks(f.keeper, panel)})
	require.NoError(t, f.keeper.MarkV1AuditWired())
	f.server = msgServer{k: f.keeper}
	f.bond(f.worker, c2Bond)
	f.dispatch(t, 5)
	return f
}

// expireMaterial samples the task and lets the upload and the late window run
// out; earlier is the number of undelivered materials already in the ledger.
func (f *v1Fixture) expireMaterial(t *testing.T, earlier int) uint64 {
	t.Helper()
	if earlier > 0 {
		ledger := types.WorkerV1LateLedgerState{Worker: f.worker}
		for i := 0; i < earlier; i++ {
			ledger.Unsubmitted = append(ledger.Unsubmitted, types.V1UnsubmittedEntryV1{EffectId: uint64(90 + i), Height: 1, TaskId: bytes32(byte(0x70 + i))})
		}
		require.NoError(t, f.keeper.V1C2.LateLedger.Set(f.ctx, f.workerKey(t), ledger))
	}
	f.sample(t)
	f.blocks(t, 14, f.lock(t).DueHeight)
	due := f.lock(t).DueHeight
	f.block(t, due)
	require.Equal(t, types.AuditConclusionV1_AUDIT_CONCLUSION_V1_WORKER_MATERIAL_EXPIRED, f.meta(t).Conclusion)
	return due
}

func TestLateUnsubmittedAtTheRecommendedValuesOnlyCounts(t *testing.T) {
	for _, earlier := range []int{0, 1, 5} {
		f := newLateUnsubmittedFixture(t, nil)
		escrow := f.bank.module(types.EscrowModuleName)
		f.expireMaterial(t, earlier)
		balance, frozen := f.sessionBalance(t)
		require.Zero(t, frozen)
		require.Equal(t, uint64(escrow), balance, "the user is refunded in full")
		require.Empty(t, f.pendingEffects(t))
		require.Zero(t, f.st.c2.pauses[f.worker], "dispatch goes on")
		require.Zero(t, f.batchOf(t, f.meta(t).DispatchPeriod).PendingCheatHoldCount)
		require.Equal(t, c2Bond, f.st.c2.bonds[f.worker])
		require.False(t, f.st.c2.tombstoned[f.worker])
		ledger, err := f.keeper.V1C2.LateLedger.Get(f.ctx, f.workerKey(t))
		require.NoError(t, err)
		require.Len(t, ledger.Unsubmitted, earlier+1)
		require.Zero(t, ledger.Unsubmitted[earlier].EffectId)
		f.requireC2Conserved(t)
	}
}

func TestLateUnsubmittedSlashWithoutForfeitureOrStop(t *testing.T) {
	f := newLateUnsubmittedFixture(t, func(v *types.VerificationParamsV1) {
		v.LateUnsubmittedSlashTier1Bps, v.LateUnsubmittedSlashTier2Bps = 100, 300
	})
	due := f.expireMaterial(t, 0)
	effects := f.pendingEffects(t)
	require.Len(t, effects, 1)
	effect := effects[0]
	require.Equal(t, uint32(100), effect.SlashBps)
	require.False(t, effect.Tombstone)
	require.True(t, effect.KeepBatch)
	require.False(t, effect.BatchHoldApplied)
	require.Zero(t, effect.JailBlocks)
	period := f.meta(t).DispatchPeriod
	require.Zero(t, f.batchOf(t, period).PendingCheatHoldCount)
	require.True(t, f.pausedFor(hubtypes.WorkerPauseReasonPendingCheat), "stopped while the slash is pending")
	require.Greater(t, effect.ExecuteAtHeight, due)
	f.block(t, effect.ExecuteAtHeight)
	require.Empty(t, f.pendingEffects(t))
	require.Equal(t, c2Bond-c2Bond/100, f.st.c2.bonds[f.worker])
	require.NotEqual(t, batchForfeitedTimeout, f.batchOf(t, period).Status)
	require.False(t, f.pausedFor(hubtypes.WorkerPauseReasonPendingCheat), "no stop outlasts the execution")
	require.False(t, f.st.c2.tombstoned[f.worker])
	f.requireC2Conserved(t)
}

func TestLateUnsubmittedTombstoneCount(t *testing.T) {
	tune := func(v *types.VerificationParamsV1) {
		v.LateUnsubmittedSlashTier1Bps, v.LateUnsubmittedSlashTier2Bps = 100, 300
		v.LateUnsubmittedTombstoneCount, v.LateUnsubmittedJailBlocks = 3, 5_000
	}
	second := newLateUnsubmittedFixture(t, tune)
	due := second.expireMaterial(t, 1)
	effect := second.pendingEffects(t)[0]
	require.Equal(t, uint32(300), effect.SlashBps)
	require.False(t, effect.Tombstone)
	second.block(t, effect.ExecuteAtHeight)
	require.False(t, second.st.c2.tombstoned[second.worker])
	if effect.ExecuteAtHeight < due+5_000 {
		require.True(t, second.pausedFor(hubtypes.WorkerPauseReasonPendingCheat))
		second.block(t, due+5_000)
	}
	require.False(t, second.pausedFor(hubtypes.WorkerPauseReasonPendingCheat), "the stop is its own parameter")

	third := newLateUnsubmittedFixture(t, tune)
	third.expireMaterial(t, 2)
	effect = third.pendingEffects(t)[0]
	require.True(t, effect.Tombstone)
	require.Equal(t, uint32(300), effect.SlashBps)
	third.block(t, effect.ExecuteAtHeight)
	require.True(t, third.st.c2.tombstoned[third.worker])
}

func TestLateUnsubmittedForfeitBatch(t *testing.T) {
	f := newLateUnsubmittedFixture(t, func(v *types.VerificationParamsV1) { v.LateUnsubmittedForfeitBatch = true })
	f.expireMaterial(t, 0)
	effect := f.pendingEffects(t)[0]
	require.Zero(t, effect.SlashBps)
	require.False(t, effect.KeepBatch)
	require.True(t, effect.BatchHoldApplied)
	period := f.meta(t).DispatchPeriod
	f.block(t, effect.ExecuteAtHeight)
	require.Equal(t, batchForfeitedTimeout, f.batchOf(t, period).Status)
	require.Equal(t, c2Bond, f.st.c2.bonds[f.worker], "a forfeiture without a slash")
	f.requireC2Conserved(t)
}

// What expires while everything is switched off never makes a later one the
// second, neither under the parameters nor under the fixed rule.
func TestLateUnsubmittedUncountedEntriesDoNotCountLater(t *testing.T) {
	off := newLateUnsubmittedFixture(t, nil)
	off.expireMaterial(t, 0)
	ledger, err := off.keeper.V1C2.LateLedger.Get(off.ctx, off.workerKey(t))
	require.NoError(t, err)
	require.True(t, ledger.Unsubmitted[0].Uncounted)

	params := newLateUnsubmittedFixture(t, func(v *types.VerificationParamsV1) {
		v.LateUnsubmittedSlashTier1Bps, v.LateUnsubmittedSlashTier2Bps, v.LateUnsubmittedTombstoneCount = 100, 300, 2
	})
	fixed, _ := newV1C2Fixture(t)
	for _, f := range []*v1Fixture{params, fixed} {
		require.NoError(t, f.keeper.V1C2.LateLedger.Set(f.ctx, f.workerKey(t), ledger))
		f.expireMaterial(t, 0)
		effect := f.pendingEffects(t)[0]
		require.Equal(t, uint32(1), effect.Tier)
		require.False(t, effect.Tombstone)
		require.Equal(t, f.v1Params.Verification.LateUnsubmittedSlashTier1Bps, effect.SlashBps)
		after, err := f.keeper.V1C2.LateLedger.Get(f.ctx, f.workerKey(t))
		require.NoError(t, err)
		require.Len(t, after.Unsubmitted, 2)
		require.False(t, after.Unsubmitted[1].Uncounted)
	}
}

func TestLateSubmissionSlashIsItsOwnParameter(t *testing.T) {
	for _, bps := range []uint32{0, 200} {
		f := newLateUnsubmittedFixture(t, func(v *types.VerificationParamsV1) { v.LateSubmissionSlashBps = bps })
		f.sample(t)
		// Two earlier late periods: the next one is beyond the free ones.
		require.NoError(t, f.keeper.V1C2.LateLedger.Set(f.ctx, f.workerKey(t), types.WorkerV1LateLedgerState{
			Worker: f.worker, LatePeriods: []types.V1LatePeriodEntryV1{{Period: 101, Height: 2}, {Period: 102, Height: 3}},
		}))
		due := f.lock(t).DueHeight
		f.blocks(t, 14, due)
		require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, f.attest(t, due+1, 0xb1, false))
		require.False(t, f.pausedFor(hubtypes.WorkerPauseReasonLateSubmission))
		require.Equal(t, c2Bond-c2Bond*uint64(bps)/10_000, f.st.c2.bonds[f.worker])
		ledger, err := f.keeper.V1C2.LateLedger.Get(f.ctx, f.workerKey(t))
		require.NoError(t, err)
		if bps == 0 {
			require.Len(t, ledger.LatePeriods, 2, "a free late submission is not booked")
			require.Empty(t, f.st.c2.penalties)
		} else {
			require.Len(t, ledger.LatePeriods, 3)
			require.Len(t, f.st.c2.penalties, 1)
		}
		f.requireC2Conserved(t)
	}
}
