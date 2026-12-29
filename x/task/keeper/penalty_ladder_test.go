package keeper

import (
	"context"
	"math/rand"
	"slices"
	"testing"
	"time"

	"cosmossdk.io/collections"
	storetypes "cosmossdk.io/store/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	internaltypes "github.com/TrueOpen/node/x/task/internal/types"
	"github.com/TrueOpen/node/x/task/types"
)

const (
	kindCheat         = types.PendingCheatEffectKindV1_PENDING_CHEAT_EFFECT_KIND_V1_CHEAT
	kindEquivocation  = types.PendingCheatEffectKindV1_PENDING_CHEAT_EFFECT_KIND_V1_OUTPUT_EQUIVOCATION
	kindContradiction = types.PendingCheatEffectKindV1_PENDING_CHEAT_EFFECT_KIND_V1_DISPATCH_CONTRADICTION
	kindTimeout       = types.PendingCheatEffectKindV1_PENDING_CHEAT_EFFECT_KIND_V1_INFER_TIMEOUT

	actCancel = types.PendingCheatResolutionActionV1_PENDING_CHEAT_RESOLUTION_ACTION_V1_CANCEL
	actHold   = types.PendingCheatResolutionActionV1_PENDING_CHEAT_RESOLUTION_ACTION_V1_HOLD
	actApply  = types.PendingCheatResolutionActionV1_PENDING_CHEAT_RESOLUTION_ACTION_V1_APPLY
	actExtend = types.PendingCheatResolutionActionV1_PENDING_CHEAT_RESOLUTION_ACTION_V1_EXTEND

	testHold = uint64(1_000)
	testLock = uint64(5_000)
)

// newPenaltyFixture is the C2 fixture with the penalty rules that can be on.
func newPenaltyFixture(t *testing.T) *v1Fixture {
	t.Helper()
	f, _ := newV1C2Fixture(t)
	v := &f.v1Params.Verification
	v.ObjectiveFaultLadderKinds = 3
	v.WithdrawHoldMaxBlocks, v.PenaltyLockMaxBlocks = testHold, testLock
	v.CheatReviewAuthority = v1TestAddress(0xc7)
	v.InferTimeoutPauseFree, v.InferTimeoutPauseWindowBlocks, v.InferTimeoutPauseBlocks = 2, 500, 300
	require.NoError(t, f.v1Params.Validate())
	require.NoError(t, f.keeper.Params.Set(f.ctx, f.v1Params))
	return f
}

// newIdlePenaltyFixture is a Worker whose own order of the fixture is over and paid.
func newIdlePenaltyFixture(t *testing.T) *v1Fixture {
	t.Helper()
	f := newPenaltyFixture(t)
	f.endOrder(t)
	key := collections.Join(f.workerKey(t), f.fixturePeriod(t))
	batch, err := f.keeper.WorkerBatch.Get(f.ctx, key)
	require.NoError(t, err)
	batch.OpenTaskCount, batch.Status = 0, batchSettled
	require.NoError(t, f.keeper.WriteWorkerBatch(f.ctx, key, batch))
	return f
}

func (f *v1Fixture) fixturePeriod(t *testing.T) uint64 {
	t.Helper()
	member, err := f.keeper.WorkerBatchTask.Get(f.ctx, f.taskKey)
	require.NoError(t, err)
	return member.Period
}

// endOrder takes the fixture's order out of the open tasks and audits of the Worker.
func (f *v1Fixture) endOrder(t *testing.T) {
	t.Helper()
	f.closeFixtureAudit(t)
	require.NoError(t, f.keeper.WorkerActiveTaskIndex.Remove(f.ctx, collections.Join(f.workerKey(t), types.Hash32Key(f.taskKey))))
}

// branch gives a test case a state of its own; the Hub and the bank of the fixture
// are not in the store and are set back.
func (f *v1Fixture) branch(bond uint64) (restore func()) {
	ctx := f.ctx
	cached, _ := sdk.UnwrapSDKContext(ctx).CacheContext()
	f.ctx = sdk.WrapSDKContext(cached)
	f.st.c2 = newV1C2HubState()
	f.st.c2.bonds[f.worker] = bond
	f.bank.balances[v1ModuleAddr(hubtypes.ServiceBondModuleName)] = int64(bond)
	return func() { f.ctx = ctx }
}

func (f *v1Fixture) fault(t *testing.T, kind types.PendingCheatEffectKindV1, tag byte, behaviour, height uint64) {
	t.Helper()
	task := bytes32(tag)
	task[0] = 0xd7
	require.NoError(t, f.keeper.v1RecordObjectiveFault(f.at(int64(height)), f.v1Params, objectiveFault{
		kind: kind, worker: f.worker, taskID: task, modelID: f.modelID, period: c2SynthPeriod, behaviour: behaviour,
	}, height))
}

func (f *v1Fixture) resolve(height uint64, authority string, action types.PendingCheatResolutionActionV1, id uint64) error {
	_, err := f.server.ResolvePendingCheatEffect(f.at(int64(height)), &types.MsgResolvePendingCheatEffect{Authority: authority, EffectIds: []uint64{id}, Action: action, Reason: "test"})
	return err
}

// turn runs the two end-block steps of the pending effects at height.
func (f *v1Fixture) turn(t *testing.T, height uint64) {
	t.Helper()
	require.NoError(t, f.keeper.endPenaltyWaits(f.at(int64(height)), f.v1Params, height, 100))
	require.NoError(t, f.keeper.v1ProcessPendingEffects(f.at(int64(height)), height, 100))
}

func (f *v1Fixture) lockOf(t *testing.T, height uint64) (uint64, bool) {
	t.Helper()
	locked, blocked, err := f.keeper.WorkerWithdrawalLock(f.at(int64(height)), f.worker)
	require.NoError(t, err)
	return locked, blocked
}

// Verification item 4: a fault steps up only when the act came after the last
// confirmation. 1,000 random histories for each of the three positions.
func TestFaultStepsUpOnlyAfterTheLastConfirmation(t *testing.T) {
	f := newPenaltyFixture(t)
	r := rand.New(rand.NewSource(4))
	kinds := []types.PendingCheatEffectKindV1{kindEquivocation, kindContradiction}
	for name, offset := range map[string]int64{"before": -1, "same block": 0, "after": 1} {
		for i := 0; i < 1_000; i++ {
			restore := f.branch(c2Bond)
			first := 1_000 + uint64(r.Intn(10_000))
			f.fault(t, kinds[r.Intn(2)], 1, first-uint64(r.Intn(900)), first)
			behaviour := uint64(int64(first) + offset)
			if offset < 0 {
				behaviour = first - 1 - uint64(r.Intn(900))
			}
			f.fault(t, kinds[r.Intn(2)], 2, behaviour, first+1+uint64(r.Intn(5_000)))
			history := f.cheatHistory(t)
			if offset <= 0 {
				require.Len(t, history, 1, name)
			} else {
				require.Len(t, history, 2, name)
				require.Equal(t, uint32(2), history[1].Tier)
			}
			restore()
		}
	}
}

// One defect that made fifty faults, reported together, is one step; 100 batches.
func TestFiftyFaultsOfOneDefectAreOneStep(t *testing.T) {
	f := newPenaltyFixture(t)
	r := rand.New(rand.NewSource(5))
	for i := 0; i < 100; i++ {
		restore := f.branch(c2Bond)
		start := 2_000 + uint64(r.Intn(1_000))
		for n := 0; n < 50; n++ {
			f.fault(t, kindEquivocation, byte(n), start-1-uint64(r.Intn(1_000)), start+uint64(n))
		}
		effects := f.pendingEffects(t)
		require.Len(t, effects, 1)
		require.Equal(t, f.v1Params.Verification.TransitionCheatSlashTier1Bps, effects[0].SlashBps)
		f.turn(t, effects[0].ExecuteAtHeight)
		require.Equal(t, uint64(c2Bond)-uint64(c2Bond)*uint64(effects[0].SlashBps)/10_000, f.st.c2.bonds[f.worker])
		restore()
	}
}

// The height of an acceptance that is not known never steps up.
func TestFaultOfAnUnknownHeightIsAFirstStepOnly(t *testing.T) {
	f := newPenaltyFixture(t)
	f.fault(t, kindContradiction, 1, 0, 1_000)
	require.Equal(t, uint32(1), f.cheatHistory(t)[0].Tier)
	f.fault(t, kindContradiction, 2, 0, 5_000)
	require.Len(t, f.cheatHistory(t), 1)
}

func TestLadderIsSharedWithTheCheats(t *testing.T) {
	f := newPenaltyFixture(t)
	cheat := func(tag byte, recorded, height uint64) {
		task := bytes32(tag)
		require.NoError(t, f.keeper.WriteTaskAssignment(f.ctx, types.NewTaskKey(task), types.TaskAssignmentState{TaskId: task, RecordHeight: recorded, WinnerWorker: f.worker}))
		require.NoError(t, f.keeper.v1ConfirmCheat(f.at(int64(height)), f.v1Params, f.worker, f.modelID, c2SynthPeriod, types.NewTaskKey(task), height))
	}
	last := func() types.CheatHistoryEntryV1 { h := f.cheatHistory(t); return h[len(h)-1] }

	restore := f.branch(c2Bond)
	f.fault(t, kindEquivocation, 1, 990, 1_000)
	cheat(0x31, 995, 1_100)
	require.Equal(t, uint32(1), last().Tier, "the order was recorded before the first confirmation")
	require.Len(t, f.pendingEffects(t), 2)
	cheat(0x32, 1_200, 1_300)
	require.Equal(t, uint32(2), last().Tier, "one offence so far, so this is the second")
	f.fault(t, kindEquivocation, 2, 1_400, 1_500)
	require.Equal(t, uint32(3), last().Tier)
	restore()

	// Reporting itself does not get a Worker out of a hard reject.
	restore = f.branch(c2Bond)
	f.fault(t, kindEquivocation, 1, 990, 1_000)
	height, err := f.keeper.v1LastCheatConfirmedHeight(f.ctx, f.workerKey(t))
	require.NoError(t, err)
	require.Zero(t, height)
	restore()

	// A pending fault does not hide a cheat on the same task.
	restore = f.branch(c2Bond)
	require.NoError(t, f.keeper.v1RecordObjectiveFault(f.at(1_000), f.v1Params, objectiveFault{
		kind: kindEquivocation, worker: f.worker, taskID: bytes32(0x41), modelID: f.modelID, period: c2SynthPeriod, behaviour: 900,
	}, 1_000))
	cheat(0x41, 900, 1_050)
	require.Len(t, f.pendingEffects(t), 2)
	restore()
}

// Verification item 5: a withdrawn effect leaves nothing behind.
func TestCancelledFaultLeavesNoTrace(t *testing.T) {
	f := newIdlePenaltyFixture(t)
	r := rand.New(rand.NewSource(6))
	governance := f.authorityString(t)
	for i := 0; i < 500; i++ {
		restore := f.branch(c2Bond)
		height := 1_000 + uint64(r.Intn(1_000))
		f.fault(t, kindEquivocation, 1, height-1, height)
		effect := f.pendingEffects(t)[0]
		require.True(t, f.pausedFor(hubtypes.WorkerPauseReasonPendingCheat))
		held := r.Intn(2) == 0
		if held {
			require.NoError(t, f.resolve(height+1, governance, actHold, effect.EffectId))
		}
		require.NoError(t, f.resolve(height+2, governance, actCancel, effect.EffectId))
		f.turn(t, height+testHold+10)
		require.Empty(t, f.pendingEffects(t))
		require.Empty(t, f.cheatHistory(t))
		require.False(t, f.pausedFor(hubtypes.WorkerPauseReasonPendingCheat))
		require.Equal(t, uint64(c2Bond), f.st.c2.bonds[f.worker])
		locked, blocked := f.lockOf(t, height+testHold+10)
		require.False(t, blocked)
		require.Zero(t, locked)
		restore()
	}
}

// Verification item 5a: a hold nobody decides on ends with the effect withdrawn, once
// extended a period later, and is counted for the account that set it.
func TestExpiredHoldWithdrawsTheEffect(t *testing.T) {
	f := newIdlePenaltyFixture(t)
	r := rand.New(rand.NewSource(7))
	governance, review := f.authorityString(t), f.v1Params.Verification.CheatReviewAuthority
	for i := 0; i < 500; i++ {
		restore := f.branch(c2Bond)
		f.fault(t, kindEquivocation, 1, 999, 1_000)
		effect := f.pendingEffects(t)[0]
		at := 1_000 + uint64(r.Intn(int(effect.ExecuteAtHeight-1_000)))
		setter := []string{governance, review}[r.Intn(2)]
		require.NoError(t, f.resolve(at, setter, actHold, effect.EffectId))
		require.Error(t, f.resolve(at, review, actExtend, effect.EffectId), "only governance extends")
		end := at + testHold
		if r.Intn(2) == 0 {
			require.NoError(t, f.resolve(at+uint64(r.Intn(int(testHold))), governance, actExtend, effect.EffectId))
			require.Error(t, f.resolve(at+1, governance, actExtend, effect.EffectId), "once")
			f.turn(t, end)
			require.Len(t, f.pendingEffects(t), 1)
			end += testHold
		}
		f.turn(t, end-1)
		require.Len(t, f.pendingEffects(t), 1, "a held effect is never executed")
		_, blocked := f.lockOf(t, end-1)
		require.True(t, blocked)
		f.turn(t, end)
		require.Empty(t, f.pendingEffects(t))
		require.Equal(t, uint64(c2Bond), f.st.c2.bonds[f.worker])
		count, err := f.keeper.Penalty.ExpiredHolds.Get(f.ctx, setter)
		require.NoError(t, err)
		require.Equal(t, uint64(1), count)
		restore()
	}
	// The one that is penalized cannot hold it.
	f.v1Params.Verification.CheatReviewAuthority = f.worker
	require.NoError(t, f.keeper.Params.Set(f.ctx, f.v1Params))
	f.fault(t, kindEquivocation, 1, 999, 1_000)
	id := f.pendingEffects(t)[0].EffectId
	for _, action := range []types.PendingCheatResolutionActionV1{actHold, actCancel} {
		require.Equal(t, codes.PermissionDenied, status.Code(f.resolve(1_001, f.worker, action, id)), action)
	}
	require.Len(t, f.pendingEffects(t), 1)
	// Without the limits it could, and still can.
	f.v1Params.Verification.WithdrawHoldMaxBlocks, f.v1Params.Verification.PenaltyLockMaxBlocks = 0, 0
	require.NoError(t, f.keeper.Params.Set(f.ctx, f.v1Params))
	require.NoError(t, f.resolve(1_001, f.worker, actCancel, id))
}

// A cheat holds the batch it was found in, which is not paid before the decision. The
// freeze of the model then lets go of the bond all the same, with the batch unpaid.
func TestUnpaidBatchOfAFrozenCheatLetsTheBondGo(t *testing.T) {
	const income = int64(4_321)
	for _, end := range []string{"applied", "withdrawn"} {
		t.Run(end, func(t *testing.T) {
			f := newPenaltyFixture(t)
			key := f.batchWithOtherIncome(t, income, v1PeriodBlocks)
			f.endOrder(t)
			batch := func() types.WorkerBatchState {
				batch, err := f.keeper.WorkerBatch.Get(f.ctx, key)
				require.NoError(t, err)
				return batch
			}
			height := batch().PublicationEndHeight + 1
			require.NoError(t, f.keeper.v1ConfirmCheat(f.at(int64(height)), f.v1Params, f.worker, f.modelID, key.K2(), types.NewTaskKey(bytes32(0x71)), height))
			effect := f.pendingEffects(t)[0]
			require.True(t, effect.BatchHoldApplied)
			effect.BrakeWithheld = true
			require.NoError(t, f.keeper.V1C2.PendingEffect.Set(f.ctx, effect.EffectId, effect))
			start := effect.ExecuteAtHeight
			f.turn(t, start)
			letGo := start + testHold
			_, blocked := f.lockOf(t, letGo-1)
			require.True(t, blocked)
			f.turn(t, letGo)
			_, blocked = f.lockOf(t, letGo)
			require.True(t, blocked, "an order of the batch is not finished")

			state := batch()
			state.OpenTaskCount = 0
			require.NoError(t, f.keeper.WriteWorkerBatch(f.ctx, key, state))
			fixed, err := shared.ParseAmount(*effect.FixedAmount)
			require.NoError(t, err)
			require.NotZero(t, fixed)
			locked, blocked := f.lockOf(t, letGo)
			require.False(t, blocked)
			require.Equal(t, fixed, locked)
			for name, change := range map[string]func(*types.WorkerBatchState){
				"held by another effect":  func(b *types.WorkerBatchState) { b.PendingCheatHoldCount++ },
				"marked for a forfeiture": func(b *types.WorkerBatchState) { b.ForfeitingTaskId = bytes32(9) },
				"still published":         func(b *types.WorkerBatchState) { b.Status = batchPublishing },
			} {
				other := state
				change(&other)
				require.NoError(t, f.keeper.WriteWorkerBatch(f.ctx, key, other))
				_, blocked = f.lockOf(t, letGo)
				require.True(t, blocked, name)
			}
			require.NoError(t, f.keeper.WriteWorkerBatch(f.ctx, key, state))

			// Everything that may leave does.
			f.st.c2.bonds[f.worker] = locked
			require.Equal(t, batchClosing, batch().Status, "and the batch is not paid")
			if end == "applied" {
				require.NoError(t, f.resolve(letGo+1, f.authorityString(t), actApply, effect.EffectId))
				require.Zero(t, f.st.c2.bonds[f.worker])
				require.Equal(t, batchForfeitedCheat, batch().Status)
				require.Equal(t, shared.NewAmount(uint64(income)), batch().ForfeitedAmount)
				return
			}
			require.NoError(t, f.resolve(letGo+1, f.authorityString(t), actCancel, effect.EffectId))
			require.Equal(t, locked, f.st.c2.bonds[f.worker])
			before := f.st.earnings[f.worker]
			_, err = f.keeper.processWorkerBatchQueue(f.at(int64(letGo+2)), letGo+2, 16)
			require.NoError(t, err)
			require.Equal(t, before+uint64(income), f.st.earnings[f.worker])
		})
	}
}

// Two outputs signed for one place and a cheat that came before the first of the two
// confirmations are one offence. Whichever is confirmed first, and whether the second
// comes before or after the first is executed, the Worker loses the same.
func TestOffenceIsPaidOnceInEitherOrder(t *testing.T) {
	type loss struct {
		Bond, Jail uint64
		Days       []uint64
		Forfeited  []types.WorkerBatchStatusV1
		NextTier   uint32
	}
	for _, limits := range []bool{true, false} {
		for _, late := range []bool{false, true} {
			for step := uint32(1); step <= 3; step++ {
				var losses []loss
				for _, cheatFirst := range []bool{false, true} {
					f := newPenaltyFixture(t)
					if !limits {
						f.v1Params.Verification.WithdrawHoldMaxBlocks, f.v1Params.Verification.PenaltyLockMaxBlocks = 0, 0
						require.NoError(t, f.keeper.Params.Set(f.ctx, f.v1Params))
					}
					for n := uint32(1); n < step; n++ {
						require.NoError(t, f.keeper.V1C2.CheatHistory.Set(f.ctx, f.workerKey(t), types.MinerCheatHistoryState{Worker: f.worker, Entries: append(f.cheatHistory(t), types.CheatHistoryEntryV1{EffectId: uint64(900 + n), Height: uint64(100 * n), Tier: n})}))
					}
					ledger := &forfeitLedger{}
					hooks := f.keeper.econHooks()
					hooks.Ledger = ledger
					f.keeper.econHookSlot.hooks = hooks
					batchKey := collections.Join(f.workerKey(t), c2SynthPeriod)
					require.NoError(t, f.keeper.WriteWorkerBatch(f.ctx, batchKey, types.WorkerBatchState{
						OperatorAddress: f.worker, Period: c2SynthPeriod, Status: batchClosing, WorkerDue: shared.NewAmount(0), ForfeitedAmount: shared.NewAmount(0),
					}))
					cheat := func(height uint64) {
						task := bytes32(0x31)
						key := types.NewTaskKey(task)
						require.NoError(t, f.keeper.WriteTaskAssignment(f.ctx, key, types.TaskAssignmentState{TaskId: task, RecordHeight: 950, WinnerWorker: f.worker}))
						zero := shared.NewAmount(0)
						require.NoError(t, f.keeper.WriteTaskSettlement(f.ctx, key, types.TaskSettlementState{
							TaskId: task, FeeRuleVersion: types.TaskFeeRuleVersionV5, EmissionDay: 20_001,
							WorkerGross: zero, WorkerMaintenance: zero, WorkerNet: zero, VerifierSlotGross: zero,
							MaintenanceFee: zero, RefundAmount: zero, OriginalReservedAmount: zero, GasReimbursedTotal: zero,
						}))
						require.NoError(t, f.keeper.v1ConfirmCheat(f.at(int64(height)), f.v1Params, f.worker, f.modelID, c2SynthPeriod, key, height))
					}
					own := func(height uint64) {
						require.NoError(t, f.keeper.v1RecordObjectiveFault(f.at(int64(height)), f.v1Params, objectiveFault{
							kind: kindEquivocation, worker: f.worker, taskID: bytes32(0x41), modelID: f.modelID, period: c2SynthPeriod, behaviour: 900, rewardDay: 20_002,
						}, height))
					}
					first, second := own, cheat
					if cheatFirst {
						first, second = cheat, own
					}
					first(1_000)
					at := uint64(1_001)
					if late {
						at = f.pendingEffects(t)[0].ExecuteAtHeight + 5
						f.turn(t, at-5)
						require.Empty(t, f.pendingEffects(t))
					}
					second(at)
					own(at + 1) // one more of the same changes nothing
					for _, effect := range f.pendingEffects(t) {
						require.Equal(t, step, effect.Tier)
						f.turn(t, effect.ExecuteAtHeight)
					}
					require.Empty(t, f.pendingEffects(t))
					jail, err := f.keeper.V1C2.Jail.Get(f.ctx, f.workerKey(t))
					if step == 3 {
						require.True(t, f.st.c2.tombstoned[f.worker])
					} else {
						require.NoError(t, err)
					}
					batch, err := f.keeper.WorkerBatch.Get(f.ctx, batchKey)
					require.NoError(t, err)
					slices.Sort(ledger.days)
					losses = append(losses, loss{
						Bond: f.st.c2.bonds[f.worker], Jail: jail, Days: ledger.days, Forfeited: []types.WorkerBatchStatusV1{batch.Status},
						NextTier: v1LadderSteps(f.cheatHistory(t)) + 1,
					})
				}
				require.Equal(t, losses[0], losses[1], "limits %t late %t step %d", limits, late, step)
				bps := map[uint32]uint64{1: uint64(types.RecommendedTransitionCheatSlashTier1Bps), 2: uint64(types.RecommendedTransitionCheatSlashTier2Bps), 3: 10_000}[step]
				require.Equal(t, uint64(c2Bond)-uint64(c2Bond)*bps/10_000, losses[0].Bond)
				require.Equal(t, []uint64{20_001, 20_002}, losses[0].Days)
				require.Equal(t, batchForfeitedCheat, losses[0].Forfeited[0])
				require.Equal(t, step+1, losses[0].NextTier)
			}
		}
	}
}

// When the effect that was executed first is not there to pay, the other one does.
func TestWithdrawnFaultLeavesTheOtherOneWhole(t *testing.T) {
	for _, withdrawn := range []int{0, 1} {
		f := newPenaltyFixture(t)
		task := bytes32(0x31)
		require.NoError(t, f.keeper.WriteTaskAssignment(f.ctx, types.NewTaskKey(task), types.TaskAssignmentState{TaskId: task, RecordHeight: 950, WinnerWorker: f.worker}))
		f.fault(t, kindEquivocation, 1, 900, 1_000)
		require.NoError(t, f.keeper.v1ConfirmCheat(f.at(1_001), f.v1Params, f.worker, f.modelID, c2SynthPeriod, types.NewTaskKey(task), 1_001))
		effects := f.pendingEffects(t)
		require.Len(t, effects, 2)
		require.NoError(t, f.resolve(1_002, f.authorityString(t), actCancel, effects[withdrawn].EffectId))
		f.turn(t, effects[1].ExecuteAtHeight)
		require.Empty(t, f.pendingEffects(t))
		require.Equal(t, uint64(c2Bond)-uint64(c2Bond)*uint64(types.RecommendedTransitionCheatSlashTier1Bps)/10_000, f.st.c2.bonds[f.worker])
	}
}

// Verification item 5b: an effect that cannot be executed keeps its amount only, or
// all of the bond for a limited time, and takes exactly the amount of its confirmation
// afterwards. Every step, a freeze and a failure.
func TestUnexecutedPenaltyKeepsItsAmountOnly(t *testing.T) {
	f := newIdlePenaltyFixture(t)
	r := rand.New(rand.NewSource(8))
	governance := f.authorityString(t)
	for i := 0; i < 1_500; i++ {
		bond := 10_000 + uint64(r.Intn(1_000_000))
		restore := f.branch(bond)
		step, frozen, extended := uint32(i%3+1), r.Intn(2) == 0, r.Intn(2) == 0
		height := uint64(1_000)
		for n := uint32(1); n < step; n++ {
			// Earlier offences without an effect of their own.
			require.NoError(t, f.keeper.V1C2.CheatHistory.Set(f.ctx, f.workerKey(t), types.MinerCheatHistoryState{Worker: f.worker, Entries: append(f.cheatHistory(t), types.CheatHistoryEntryV1{EffectId: uint64(900 + n), Height: uint64(n), Tier: n})}))
		}
		if frozen {
			require.NoError(t, f.keeper.v1ConfirmCheat(f.at(int64(height)), f.v1Params, f.worker, f.modelID, c2SynthPeriod, types.NewTaskKey(bytes32(0x71)), height))
		} else {
			f.fault(t, kindEquivocation, 1, height-1, height)
		}
		effect := f.pendingEffects(t)[0]
		require.Equal(t, step, effect.Tier)
		fixed, err := shared.ParseAmount(*effect.FixedAmount)
		require.NoError(t, err)
		require.Equal(t, bond*uint64(effect.SlashBps)/10_000, fixed)
		if frozen {
			effect.BrakeWithheld = true
			require.NoError(t, f.keeper.V1C2.PendingEffect.Set(f.ctx, effect.EffectId, effect))
		} else {
			f.bank.balances[v1ModuleAddr(hubtypes.ServiceBondModuleName)] = 0
		}
		start := effect.ExecuteAtHeight
		f.turn(t, start)
		effect = f.pendingEffects(t)[0]
		require.Equal(t, start, effect.WaitingSinceHeight)
		require.Equal(t, !frozen, effect.ExecutionFailed)
		_, blocked := f.lockOf(t, start+testHold-1)
		require.True(t, blocked)

		whole, end := step == 3, start+testHold
		if whole {
			end = start + testLock
			if extended {
				require.NoError(t, f.resolve(start+5, governance, actExtend, effect.EffectId))
				f.turn(t, end)
				_, blocked = f.lockOf(t, end)
				require.True(t, blocked)
				end += testLock
			}
		} else {
			require.Error(t, f.resolve(start+5, governance, actExtend, effect.EffectId))
		}
		f.turn(t, end)
		require.Len(t, f.pendingEffects(t), 1, "it is not withdrawn")
		require.True(t, f.pausedFor(hubtypes.WorkerPauseReasonPendingCheat))
		locked, blocked := f.lockOf(t, end)
		require.False(t, blocked)
		if whole {
			require.Zero(t, locked)
		} else {
			require.Equal(t, fixed, locked)
		}
		// Everything that may leave does.
		if !whole {
			f.st.c2.bonds[f.worker] = locked
		}
		f.bank.balances[v1ModuleAddr(hubtypes.ServiceBondModuleName)] = int64(bond)
		before := f.st.c2.bonds[f.worker]
		require.NoError(t, f.resolve(end+7, governance, actApply, effect.EffectId))
		require.Equal(t, fixed, before-f.st.c2.bonds[f.worker], "what was confirmed, to the unit")
		require.Empty(t, f.pendingEffects(t))
		restore()
	}
}

// The limits are set after the confirmation and taken away during the wait.
func TestPenaltyIsFixedWhenItsWaitOutlivesTheLimits(t *testing.T) {
	f := newIdlePenaltyFixture(t)
	restore := f.branch(c2Bond)
	defer restore()
	limits := f.v1Params
	set := func(hold, lock uint64) {
		f.v1Params.Verification.WithdrawHoldMaxBlocks, f.v1Params.Verification.PenaltyLockMaxBlocks = hold, lock
		require.NoError(t, f.keeper.Params.Set(f.ctx, f.v1Params))
	}
	set(0, 0)
	require.NoError(t, f.keeper.v1ConfirmCheat(f.at(1_000), f.v1Params, f.worker, f.modelID, c2SynthPeriod, types.NewTaskKey(bytes32(0x71)), 1_000))
	effect := f.pendingEffects(t)[0]
	require.Nil(t, effect.FixedAmount)
	effect.BrakeWithheld = true
	require.NoError(t, f.keeper.V1C2.PendingEffect.Set(f.ctx, effect.EffectId, effect))

	set(testHold, testLock)
	f.turn(t, effect.ExecuteAtHeight)
	require.Equal(t, effect.ExecuteAtHeight, f.pendingEffects(t)[0].WaitingSinceHeight)
	set(0, 0)
	end := effect.ExecuteAtHeight + types.RecommendedWithdrawHoldMaxBlocks
	f.turn(t, end)
	got := f.pendingEffects(t)[0]
	require.True(t, got.LockReduced)
	require.NotNil(t, got.FixedAmount)
	fixed := uint64(c2Bond) * uint64(got.SlashBps) / 10_000
	require.Equal(t, shared.NewAmount(fixed), *got.FixedAmount)

	f.v1Params = limits
	require.NoError(t, f.keeper.Params.Set(f.ctx, limits))
	locked, blocked := f.lockOf(t, end+1)
	require.False(t, blocked)
	require.Equal(t, fixed, locked)
}

// A failed execution is tried again each day and leaves nothing behind until it works.
func TestFailedPenaltyIsRetried(t *testing.T) {
	f := newPenaltyFixture(t)
	f.v1Params.Verification.WithdrawHoldMaxBlocks, f.v1Params.Verification.PenaltyLockMaxBlocks = types.RecommendedWithdrawHoldMaxBlocks, types.RecommendedPenaltyLockMaxBlocks
	require.NoError(t, f.keeper.Params.Set(f.ctx, f.v1Params))
	f.fault(t, kindEquivocation, 1, 999, 1_000)
	f.bank.balances[v1ModuleAddr(hubtypes.ServiceBondModuleName)] = 0
	due := f.pendingEffects(t)[0].ExecuteAtHeight
	for try := uint64(0); try < 5; try++ {
		f.st.c2.replays = map[string]bool{} // the stub's rows are not in the store
		f.turn(t, due+try*penaltyRetryBlocks)
		effect := f.pendingEffects(t)[0]
		require.True(t, effect.ExecutionFailed)
		require.Equal(t, due, effect.WaitingSinceHeight)
		require.Equal(t, due+(try+1)*penaltyRetryBlocks, effect.ExecuteAtHeight)
	}
	f.st.c2.replays = map[string]bool{}
	f.bank.balances[v1ModuleAddr(hubtypes.ServiceBondModuleName)] = int64(c2Bond)
	f.turn(t, due+5*penaltyRetryBlocks)
	require.Empty(t, f.pendingEffects(t))
	require.Equal(t, uint64(c2Bond)-uint64(c2Bond)*uint64(f.v1Params.Verification.TransitionCheatSlashTier1Bps)/10_000, f.st.c2.bonds[f.worker])
}

// An additional audit or a gray review stops keeping the bond after the same time.
func TestLongReviewsLetTheBondGo(t *testing.T) {
	f := newIdlePenaltyFixture(t)
	escalation := f.openEscalation(t, 1, 100)
	require.Equal(t, uint64(100), escalation.StartedHeight)
	_, blocked := f.lockOf(t, 100+testHold-1)
	require.True(t, blocked)
	_, blocked = f.lockOf(t, 100+testHold)
	require.False(t, blocked)
	require.True(t, f.c2Obligations(t), "everything else still sees it")
}

type forfeitLedger struct {
	types.OrderLedgerKeeper
	days []uint64
}

func (l *forfeitLedger) ForfeitDayReward(_ context.Context, day uint64, _ sdk.AccAddress, checker bool) error {
	if !checker {
		l.days = append(l.days, day)
	}
	return nil
}

// The reward of the day of the order, or of the acceptance, is taken; of no other day.
func TestFaultForfeitsTheDayOfTheOrder(t *testing.T) {
	f := newPenaltyFixture(t)
	ledger := &forfeitLedger{}
	hooks := f.keeper.econHooks()
	hooks.Ledger = ledger
	f.keeper.econHookSlot.hooks = hooks

	day := func(height uint64, unix int64) context.Context {
		return sdk.WrapSDKContext(sdk.UnwrapSDKContext(f.at(int64(height))).WithBlockTime(time.Unix(unix, 0)))
	}
	for d := uint64(0); d < 60; d++ {
		require.NoError(t, f.keeper.notePenaltyDay(day(100+d*50, int64(20_000+d)*86_400), f.v1Params, 100+d*50))
		require.NoError(t, f.keeper.notePenaltyDay(day(120+d*50, int64(20_000+d)*86_400+5), f.v1Params, 120+d*50))
	}
	for height, want := range map[uint64]uint64{100: 0, 799: 0, 850: 20_015, 899: 20_015, 900: 20_016, 3_050: 20_059, 9_000: 20_059} {
		got, err := f.keeper.penaltyDayOf(f.ctx, height)
		require.NoError(t, err)
		require.Equal(t, want, got, height)
	}
	claim := types.DispatchCompensationClaimState{WorkerOperatorAddress: f.worker, TaskId: bytes32(0x77), EarliestSubmitHeight: 2_990, AcceptHeight: 3_000}
	require.NoError(t, f.keeper.recordDispatchContradiction(f.at(4_000), f.v1Params, claim, 4_000))
	effect := f.pendingEffects(t)[0]
	require.Equal(t, uint64(20_058), effect.RewardDay)
	require.Empty(t, ledger.days, "not before the execution")
	f.turn(t, effect.ExecuteAtHeight)
	require.Equal(t, []uint64{20_058}, ledger.days)

	// An acceptance the chain cannot date costs no reward.
	restore := f.branch(c2Bond)
	require.NoError(t, f.keeper.V1C2.CheatHistory.Clear(f.ctx, nil))
	claim.EarliestSubmitHeight, claim.AcceptHeight = 90, 95
	require.NoError(t, f.keeper.recordDispatchContradiction(f.at(4_000), f.v1Params, claim, 4_000))
	effect = f.pendingEffects(t)[0]
	require.Zero(t, effect.RewardDay)
	f.turn(t, effect.ExecuteAtHeight)
	require.Len(t, ledger.days, 1)
	restore()

	// Switched off, the days are dropped.
	off := f.v1Params
	off.Verification.ObjectiveFaultLadderKinds = 1
	require.NoError(t, f.keeper.notePenaltyDay(day(4_000, 20_070*86_400), off, 4_000))
	got, err := f.keeper.penaltyDayOf(f.ctx, 3_050)
	require.NoError(t, err)
	require.Zero(t, got)
}

// Unfinished orders stop a Worker for a while, but not those of one gateway alone.
func TestUnfinishedOrdersPauseAWorker(t *testing.T) {
	f := newPenaltyFixture(t)
	core, err := f.keeper.TaskCore.Get(f.ctx, f.taskKey)
	require.NoError(t, err)
	var last context.Context
	miss := func(height uint64, gateway string) {
		last = f.at(int64(height))
		address, err := f.keeper.sessionAddressToStore("gateway", gateway)
		require.NoError(t, err)
		require.NoError(t, f.keeper.DispatchRecord.Set(f.ctx, f.taskKey, internaltypes.DispatchRecordStoreState{TaskId: append([]byte(nil), f.taskID...), BuilderAddress: address, EarliestSubmitHeight: 4}))
		require.NoError(t, f.keeper.noteInferTimeout(last, f.v1Params, core, f.worker, height))
	}
	a, b := f.builders[0], v1TestAddress(0xb7)
	for i := uint64(0); i < 40; i++ {
		miss(1_000+i, a)
	}
	require.False(t, f.pausedFor(hubtypes.WorkerPauseReasonTimeout), "one gateway alone cannot stop it")
	miss(1_050, b)
	require.True(t, f.pausedFor(hubtypes.WorkerPauseReasonTimeout))
	require.Equal(t, &types.EventInferTimeoutPaused{
		WorkerAddress: f.worker, Height: 1_050, PausedUntilHeight: 1_350,
		Timeouts: []types.InferTimeoutEntryV1{
			{Height: 1_037, GatewayAddress: a, TaskId: f.taskID}, {Height: 1_038, GatewayAddress: a, TaskId: f.taskID},
			{Height: 1_039, GatewayAddress: a, TaskId: f.taskID}, {Height: 1_050, GatewayAddress: b, TaskId: f.taskID},
		},
	}, lastTypedEvent(t, last, &types.EventInferTimeoutPaused{}))
	require.Equal(t, uint64(c2Bond), f.st.c2.bonds[f.worker], "no money is taken")
	require.Empty(t, f.cheatHistory(t))
	require.NoError(t, f.keeper.endInferTimeoutPauses(f.at(1_349), 1_349, 10))
	require.True(t, f.pausedFor(hubtypes.WorkerPauseReasonTimeout))
	require.NoError(t, f.keeper.endInferTimeoutPauses(f.at(1_350), 1_350, 10))
	require.False(t, f.pausedFor(hubtypes.WorkerPauseReasonTimeout))
	// Outside the window they are forgotten.
	miss(2_000, a)
	miss(2_001, b)
	miss(2_501, a)
	require.False(t, f.pausedFor(hubtypes.WorkerPauseReasonTimeout))
	miss(2_502, b)
	miss(2_503, b)
	require.True(t, f.pausedFor(hubtypes.WorkerPauseReasonTimeout))
	require.False(t, f.pausedFor(hubtypes.WorkerPauseReasonPendingCheat), "no penalty waits")
}

// A stop after unfinished orders and a pending penalty end each on its own.
func TestTimeoutPauseAndPendingPenaltyAreApart(t *testing.T) {
	f := newPenaltyFixture(t)
	stop := func(height, until uint64) {
		require.NoError(t, f.keeper.Penalty.InferTimeouts.Set(f.ctx, f.workerKey(t), types.InferTimeoutPauseState{WorkerAddress: f.worker, PausedUntilHeight: until}))
		require.NoError(t, f.keeper.Penalty.InferPauseDue.Set(f.ctx, collections.Join(until, f.workerKey(t))))
		require.NoError(t, f.keeper.refreshTimeoutPause(f.at(int64(height)), f.worker, f.workerKey(t), height))
	}
	pending, timeout := hubtypes.WorkerPauseReasonPendingCheat, hubtypes.WorkerPauseReasonTimeout
	governance := f.authorityString(t)

	stop(1_000, 1_020)
	require.Equal(t, []bool{false, true}, []bool{f.pausedFor(pending), f.pausedFor(timeout)})
	f.fault(t, kindEquivocation, 1, 1_000, 1_001)
	require.Equal(t, []bool{true, true}, []bool{f.pausedFor(pending), f.pausedFor(timeout)})
	require.NoError(t, f.keeper.endInferTimeoutPauses(f.at(1_020), 1_020, 10))
	require.Equal(t, []bool{true, false}, []bool{f.pausedFor(pending), f.pausedFor(timeout)})

	stop(1_021, 1_200)
	require.NoError(t, f.resolve(1_022, governance, actCancel, f.pendingEffects(t)[0].EffectId))
	require.Equal(t, []bool{false, true}, []bool{f.pausedFor(pending), f.pausedFor(timeout)})
}

// Every row of the rules survives an export and an import.
func TestPenaltyRowsSurviveGenesis(t *testing.T) {
	f := newPenaltyFixture(t)
	governance := f.authorityString(t)
	f.fault(t, kindEquivocation, 1, 999, 1_000)
	held := f.pendingEffects(t)[0]
	require.NoError(t, f.resolve(1_001, governance, actHold, held.EffectId))
	f.fault(t, kindContradiction, 2, 1_500, 1_600)
	require.NoError(t, f.keeper.notePenaltyDay(f.at(1_700), f.v1Params, 1_700))
	require.NoError(t, f.keeper.Penalty.ExpiredHolds.Set(f.ctx, governance, 3))
	require.NoError(t, f.keeper.Penalty.InferTimeouts.Set(f.ctx, f.workerKey(t), types.InferTimeoutPauseState{
		WorkerAddress: f.worker, Entries: []types.InferTimeoutEntryV1{{Height: 5, GatewayAddress: f.builders[0], TaskId: bytes32(0x51)}}, PausedUntilHeight: 2_000,
	}))
	var exported types.GenesisState
	exported.Params = f.v1Params
	require.NoError(t, f.keeper.exportV1Genesis(f.ctx, &exported))
	require.NoError(t, f.keeper.exportPenaltyGenesis(f.ctx, &exported))
	require.NoError(t, exported.PenaltyRules.Validate())
	raw, err := exported.Marshal()
	require.NoError(t, err)
	var restored types.GenesisState
	require.NoError(t, restored.Unmarshal(raw))

	g := newPenaltyFixture(t)
	require.NoError(t, g.keeper.initV1C2Genesis(g.ctx, restored))
	require.NoError(t, g.keeper.initPenaltyGenesis(g.ctx, restored.PenaltyRules))
	var again types.GenesisState
	require.NoError(t, g.keeper.exportPenaltyGenesis(g.ctx, &again))
	require.Equal(t, exported.PenaltyRules, again.PenaltyRules)
	require.Equal(t, f.pendingEffects(t), g.pendingEffects(t))
	require.Equal(t, f.cheatHistory(t), g.cheatHistory(t))
	// The derived indexes work again.
	paused, err := g.keeper.inferTimeoutPaused(g.ctx, g.workerKey(t), 1_999)
	require.NoError(t, err)
	require.True(t, paused)
	require.NoError(t, g.keeper.endInferTimeoutPauses(g.at(2_000), 2_000, 10))
	g.turn(t, 1_001+testHold)
	for _, effect := range g.pendingEffects(t) {
		require.NotEqual(t, held.EffectId, effect.EffectId)
	}
}

// With every field at zero nothing of this is written.
func TestPenaltyRulesOffWriteNothing(t *testing.T) {
	f, _ := newV1C2Fixture(t)
	require.NoError(t, f.keeper.v1ConfirmCheat(f.at(400), f.v1Params, f.worker, f.modelID, c2SynthPeriod, types.NewTaskKey(bytes32(0x61)), 400))
	effect := f.pendingEffects(t)[0]
	require.NoError(t, f.resolve(401, f.authorityString(t), actHold, effect.EffectId))
	require.Error(t, f.resolve(402, f.authorityString(t), actExtend, effect.EffectId))
	f.block(t, effect.ExecuteAtHeight)
	effect.ManualHold = true
	require.Equal(t, effect, f.pendingEffects(t)[0], "no field of the rules is set")
	var exported types.GenesisState
	require.NoError(t, f.keeper.exportPenaltyGenesis(f.ctx, &exported))
	require.Nil(t, exported.PenaltyRules)
}

// A timeout is not counted when an outage was in force at any time since the record.
func TestOutageSinceSeesAnOutageBetweenTwoGoodBlocks(t *testing.T) {
	f := newPenaltyFixture(t)
	clock := types.OutagePauseClockState{BitmapTipHeight: 1_000}
	v1BitmapSet(v1BitmapWords(&clock), 50) // height 950
	require.NoError(t, f.keeper.V1.OutageClock.Set(f.ctx, clock))
	for start, want := range map[uint64]bool{900: true, 950: true, 951: false, 1_000: false, 1_001: false, 1_001 - v1BitmapBits: true, 1_000 - v1BitmapBits: true} {
		got, err := f.keeper.v1OutageSince(f.ctx, start)
		require.NoError(t, err)
		require.Equal(t, want, got, "start %d", start)
	}
	clock.ManualOutageActive = true
	require.NoError(t, f.keeper.V1.OutageClock.Set(f.ctx, clock))
	got, err := f.keeper.v1OutageSince(f.ctx, 1_001)
	require.NoError(t, err)
	require.True(t, got)
}

// TestRulesOutOfForceCostNoGas checks that with the penalty parameters at zero the
// lookup of what a withdrawal waits for costs what the plain lookup does.
func TestRulesOutOfForceCostNoGas(t *testing.T) {
	f, _ := newV1C2Fixture(t)
	gas := func(run func(ctx context.Context) error) uint64 {
		meter := storetypes.NewGasMeter(100_000_000)
		require.NoError(t, run(sdk.UnwrapSDKContext(f.at(1_000)).WithGasMeter(meter)))
		return meter.GasConsumed()
	}
	for _, operator := range []string{f.worker, v1TestAddress(0x5e)} { // busy, and with nothing open
		before := gas(func(ctx context.Context) error {
			_, err := f.keeper.WorkerHasOpenObligations(ctx, operator)
			return err
		})
		require.NotZero(t, before)
		require.Equal(t, before, gas(func(ctx context.Context) error {
			_, _, err := f.keeper.WorkerWithdrawalLock(ctx, operator)
			return err
		}))
	}
}
