package keeper

import (
	"bytes"
	"context"
	"fmt"
	"testing"

	"github.com/TrueOpen/wire/dispatch"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

const (
	basisDrawn      = types.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_DRAWN
	basisRenewal    = types.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_RENEWAL
	basisCommercial = types.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_COMMERCIAL
)

func basisKind(t *testing.T, k Keeper, ctx context.Context, taskID []byte) types.DispatchBasisKindV1 {
	t.Helper()
	row, err := k.Econ.DispatchBasis.Get(ctx, taskID)
	require.NoError(t, err)
	require.NoError(t, types.ValidateDispatchBasis(row))
	return row.Kind
}

func pendingRevocations(t *testing.T, k Keeper, ctx context.Context) (heights []uint64) {
	t.Helper()
	iter, err := k.Econ.PendingRevocations.Iterate(ctx, nil)
	require.NoError(t, err)
	keys, err := iter.Keys()
	require.NoError(t, err)
	for _, key := range keys {
		heights = append(heights, key.K1())
	}
	return heights
}

// twoMemberPool adds a second member and returns the ranks the draw gives the
// Worker of the fixture and the other member.
func (f *dispatchFixture) twoMemberPool(t *testing.T, entry *types.DispatchEntryV1) (worker, other uint32) {
	t.Helper()
	extra := f.hub.member
	extra.Slot, extra.OperatorAddress, extra.BindingHash = 0, f.hub.builders[2], bytes32(0x68)
	f.hub.extraMembers = append(f.hub.extraMembers, extra)
	f.hub.pool.ActiveCount = 2
	core := types.TaskCoreState{ModelId: entry.SignedOrder.Order.ModelId, ProfileVersion: entry.SignedOrder.Order.ProfileVersion}
	record := types.DispatchRecordState{CandidatePoolSnapshotId: f.hub.pool.SnapshotId, VrfEpoch: 1, VrfOutput: entry.Record.VrfOutput, StickySnapshot: &types.DispatchStickySnapshotV1{}}
	pool, classes, err := f.keeper.frozenDispatchPool(f.ctx, record, core)
	require.NoError(t, err)
	params, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	order, _, err := dispatchExpectedOrder("dispatch-test", record, nil, pool, classes, params, entry.Record.OrderSequence)
	require.NoError(t, err)
	require.Len(t, order, 2)
	if order[0] == 1 {
		return 0, 1
	}
	return 1, 0
}

// A record is DRAWN only if the draw, done again on the chain, puts the Worker at
// the rank the gateway and the Worker signed for.
func TestDrawnNeedsTheDrawToAgree(t *testing.T) {
	for _, honest := range []bool{true, false} {
		t.Run(fmt.Sprint("honest=", honest), func(t *testing.T) {
			f, _ := newFeeRule5DispatchFixture(t)
			entry := f.entry(t, f.feeRule5Order(t, 0, 0), f.hub.builders[0])
			rank, other := f.twoMemberPool(t, entry)
			want := basisDrawn
			if !honest {
				rank, want = other, basisCommercial
			}
			entry.WinnerTicket.Rank, entry.Record.Rounds[0].Attempts[0].Rank = rank, rank
			f.resignEntry(t, entry)
			result, err := f.recordEntry(entry)
			require.NoError(t, err)
			require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, result.Status, "the order is served and paid either way")
			require.Equal(t, want, basisKind(t, f.keeper, f.ctx, entry.Record.TaskId))
		})
	}
	// The last winner wins again without a promotion: drawn if the plain draw puts it
	// where the record says, and not if it was moved forward without saying so.
	for _, moved := range []bool{false, true} {
		t.Run(fmt.Sprint("the last winner again, moved=", moved), func(t *testing.T) {
			f, _ := newFeeRule5DispatchFixture(t)
			first := f.entry(t, f.feeRule5Order(t, 0, 0), f.hub.builders[0])
			_, err := f.recordEntry(first)
			require.NoError(t, err)
			second := f.entry(t, f.feeRule5Order(t, 1, 0), f.hub.builders[0])
			rank, other := f.twoMemberPool(t, second)
			want := basisDrawn
			if moved {
				rank, want = other, basisCommercial
			}
			second.WinnerTicket.Rank, second.Record.Rounds[0].Attempts[0].Rank = rank, rank
			f.resignEntry(t, second)
			result, err := f.recordEntry(second)
			require.NoError(t, err)
			require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, result.Status)
			require.Equal(t, want, basisKind(t, f.keeper, f.ctx, second.Record.TaskId))
		})
	}
	t.Run("the pool cannot be read", func(t *testing.T) {
		f, _ := newFeeRule5DispatchFixture(t)
		f.hub.pool.ActiveCount = 5
		entry := f.entry(t, f.feeRule5Order(t, 0, 0), f.hub.builders[0])
		result, err := f.recordEntry(entry)
		require.NoError(t, err)
		require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, result.Status)
		require.Equal(t, basisCommercial, basisKind(t, f.keeper, f.ctx, entry.Record.TaskId))
	})
}

// The pool is read once for a message, whatever number of its orders use it.
func TestDrawCheckReadsThePoolOnce(t *testing.T) {
	f, _ := newFeeRule5DispatchFixture(t)
	record := types.DispatchRecordState{CandidatePoolSnapshotId: f.hub.pool.SnapshotId, VrfEpoch: 1}
	core := types.TaskCoreState{ModelId: f.entry(t, f.feeRule5Order(t, 0, 0), f.hub.builders[0]).SignedOrder.Order.ModelId, ProfileVersion: 1}
	pools := dispatchPools{}
	first, err := f.keeper.dispatchPoolOf(f.ctx, pools, record, core)
	require.NoError(t, err)
	require.Len(t, first.members, 1)
	f.hub.pool.ActiveCount = 9 // a second read would fail
	again, err := f.keeper.dispatchPoolOf(f.ctx, pools, record, core)
	require.NoError(t, err)
	require.Equal(t, first, again)
	core.ProfileVersion++
	_, err = f.keeper.dispatchPoolOf(f.ctx, pools, record, core)
	require.Error(t, err)
}

// An upheld challenge makes the order and its renewals commercial before they
// settle. A dismissed one changes nothing.
func TestUpheldChallengeOverturnsTheBasis(t *testing.T) {
	f, stub := newFeeRule5DispatchFixture(t)
	entry := f.entry(t, f.feeRule5Order(t, 0, 0), f.hub.builders[0])
	roster := f.committedRoster(t, entry, 1)
	result, err := f.recordEntry(entry)
	require.NoError(t, err)
	require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, result.Status)
	require.Equal(t, basisDrawn, basisKind(t, f.keeper, f.ctx, entry.Record.TaskId))

	second := f.entry(t, f.feeRule5Order(t, 1, 0), f.hub.builders[0])
	_, err = f.recordEntry(second)
	require.NoError(t, err)
	require.NoError(t, f.keeper.Econ.DispatchBasis.Set(f.ctx, second.Record.TaskId, types.TaskDispatchBasisState{
		TaskId: second.Record.TaskId, Kind: basisRenewal, AnchorTaskIdOrZero32: entry.Record.TaskId,
	}))

	// A challenge against another gateway's record has no effect.
	f.keeper.overturnDispatchBasis(f.ctx, entry.Record.TaskId, f.hub.builders[1])
	require.Equal(t, basisDrawn, basisKind(t, f.keeper, f.ctx, entry.Record.TaskId))
	require.Empty(t, pendingRevocations(t, f.keeper, f.ctx))

	response, err := NewMsgServerImpl(f.keeper).ChallengeDispatchDraw(f.ctx, &types.MsgChallengeDispatchDraw{TaskId: entry.Record.TaskId, Roster: roster, ChallengerAddress: f.owner})
	require.NoError(t, err)
	require.Equal(t, types.DispatchChallengeStatusV1_DISPATCH_CHALLENGE_STATUS_V1_UPHELD, response.Challenge.Status)
	require.Equal(t, basisCommercial, basisKind(t, f.keeper, f.ctx, entry.Record.TaskId))
	renewal, err := f.keeper.Econ.DispatchBasis.Get(f.ctx, second.Record.TaskId)
	require.NoError(t, err)
	overturned, err := f.keeper.anchorOverturned(f.ctx, renewal)
	require.NoError(t, err)
	require.True(t, overturned, "a renewal that settles before EndBlock counts for nothing")

	for range 2 {
		require.NoError(t, f.keeper.v1EndBlock(f.ctx))
	}
	require.Equal(t, basisCommercial, basisKind(t, f.keeper, f.ctx, second.Record.TaskId))
	require.Empty(t, pendingRevocations(t, f.keeper, f.ctx))
	require.NotContains(t, stub.calls, "RevokeOrderFlow", "nothing was recorded yet")
}

// What a settled order was recorded with is taken back exactly once: the same day,
// parties and amounts, without the Checkers. No payment moves.
func TestSettledFlowIsRevokedOnce(t *testing.T) {
	f, stub := newFeeRule5Fixture(t, 10_000_000_000, 0)
	settlement, _ := f.settleUnselected(t)
	require.Equal(t, econTestDay, settlement.EmissionDay)
	require.Len(t, stub.flows, 1)
	balances := f.balances()

	f.ctx = onEconDay(f.ctx, econTestDay+9)
	height := uint64(sdk.UnwrapSDKContext(f.ctx).BlockHeight())
	require.NoError(t, f.keeper.setBasisOverturned(f.ctx, f.taskKey))
	blocked, err := f.keeper.taskCleanupBlocked(f.ctx, f.taskKey)
	require.NoError(t, err)
	require.True(t, blocked, "the settlement is the only record of the amount")

	for _, how := range []string{"error", "panic"} {
		stub.fail["RevokeOrderFlow"] = how
		require.NoError(t, f.keeper.processRevocations(f.ctx, height))
		height += revocationRetryBlocks
		require.Equal(t, []uint64{height}, pendingRevocations(t, f.keeper, f.ctx), "tried again later")
		kept, err := f.keeper.ReadTaskSettlement(f.ctx, f.taskKey)
		require.NoError(t, err)
		require.Equal(t, settlement, kept)
		require.NoError(t, f.keeper.processRevocations(f.ctx, height-1))
		require.Equal(t, []uint64{height}, pendingRevocations(t, f.keeper, f.ctx), "not before it is due")
	}
	stub.fail["RevokeOrderFlow"] = "store"
	lost, _ := sdk.UnwrapSDKContext(f.ctx).CacheContext()
	require.PanicsWithValue(t, errStoreFault, func() { _ = f.keeper.processRevocations(lost, height) })
	delete(stub.fail, "RevokeOrderFlow")
	require.NoError(t, f.keeper.processRevocations(f.ctx, height))
	require.Empty(t, pendingRevocations(t, f.keeper, f.ctx))
	require.Len(t, stub.revoked, 1)
	want := stub.flows[0]
	want.CheckerFees = nil
	require.Equal(t, want, stub.revoked[0])
	require.Equal(t, want.Gateway, stub.atFault)

	after, err := f.keeper.ReadTaskSettlement(f.ctx, f.taskKey)
	require.NoError(t, err)
	require.NoError(t, types.ValidateTaskSettlementFeeRule(after))
	require.Equal(t, shared.NewAmount(0), after.EmissionAmount)
	require.Equal(t, types.EmissionExclusionReasonV1_EMISSION_EXCLUSION_REASON_V1_COMMERCIAL, after.EmissionExclusionReason)
	require.Equal(t, settlement.SettlementPlanHash, after.SettlementPlanHash)
	require.Equal(t, balances, f.balances())

	// Upheld again for another reason, or imported from genesis: nothing is left.
	require.NoError(t, f.keeper.queueRevocation(f.ctx, f.taskKey, height))
	require.NoError(t, f.keeper.processRevocations(f.ctx, height))
	require.Len(t, stub.revoked, 1)
	_, owed, err := f.keeper.revocationOwed(f.ctx, f.taskKey)
	require.NoError(t, err)
	require.False(t, owed)
}

// A ledger that can never take the amount back does not hold the task for ever.
func TestRevocationThatCannotSucceedEnds(t *testing.T) {
	f, stub := newFeeRule5Fixture(t, 10_000_000_000, 0)
	f.settleUnselected(t)
	require.NoError(t, f.keeper.setBasisOverturned(f.ctx, f.taskKey))
	stub.fail["RevokeOrderFlow"] = "final"
	ctx := sdk.UnwrapSDKContext(f.ctx).WithEventManager(sdk.NewEventManager())
	require.NoError(t, f.keeper.processRevocations(ctx, uint64(ctx.BlockHeight())))
	require.Empty(t, pendingRevocations(t, f.keeper, ctx))
	outcome := ""
	for _, event := range ctx.EventManager().Events() {
		if attribute, found := event.GetAttribute(types.AttributeKeyRevokedOutcome); event.Type == types.EventTypeOrderFlowRevoked && found {
			outcome = attribute.Value
		}
	}
	require.Equal(t, types.AttributeValueNotRevocable, outcome)
}

// Genesis carries what is needed to go on: the cash that is not booked yet, and the
// revocation that is still owed.
func TestFeeRule5GenesisCarriesUnfinishedWork(t *testing.T) {
	f, _ := newFeeRule5Fixture(t, v1Price, 0)
	require.NoError(t, f.keeper.Econ.UnbookedCash.Set(f.ctx, 77))
	require.NoError(t, f.keeper.setBasisOverturned(f.ctx, f.taskKey))
	var exported, again types.GenesisState
	require.NoError(t, f.keeper.exportFeeRule5Genesis(f.ctx, &exported))
	require.Equal(t, shared.NewAmount(77), exported.FeeRule_5.UnbookedValidatorCash)
	fresh := newV1FixtureUndispatched(t, false)
	require.NoError(t, fresh.keeper.initFeeRule5Genesis(fresh.ctx, exported))
	unbooked, err := fresh.keeper.Econ.UnbookedCash.Get(fresh.ctx)
	require.NoError(t, err)
	require.Equal(t, uint64(77), unbooked)
	require.Len(t, pendingRevocations(t, fresh.keeper, fresh.ctx), 1)
	require.NoError(t, fresh.keeper.exportFeeRule5Genesis(fresh.ctx, &again))
	require.Equal(t, exported, again)

	// Unbooked cash alone is exported too.
	alone := newV1FixtureUndispatched(t, false)
	require.NoError(t, alone.keeper.Econ.UnbookedCash.Set(alone.ctx, 5))
	var cash types.GenesisState
	require.NoError(t, alone.keeper.exportFeeRule5Genesis(alone.ctx, &cash))
	require.NotNil(t, cash.FeeRule_5)
}

// A hook the app forgot stops the binary: at the check it calls while it starts,
// and at the latest in the first block of a chain on fee rule 5.
func TestMissingEconHookFailsAtStart(t *testing.T) {
	f, stub := newFeeRule5DispatchFixture(t)
	require.NoError(t, f.keeper.CheckEconHooks())
	require.NoError(t, f.keeper.BeginBlocker(f.ctx))
	for name, remove := range map[string]func(*EconHooks){
		"Quota": func(h *EconHooks) { h.Quota = nil }, "Ledger": func(h *EconHooks) { h.Ledger = nil },
		"Policy": func(h *EconHooks) { h.Policy = nil }, "Gateway": func(h *EconHooks) { h.Gateway = nil },
		"Review": func(h *EconHooks) { h.Review = nil }, "KeepsV1On": func(h *EconHooks) { h.KeepsV1On = nil },
		"AllowsMaterialLockRule": func(h *EconHooks) { h.AllowsMaterialLockRule = nil },
	} {
		hooks := stub.hooks()
		remove(&hooks)
		f.keeper.SetEconHooks(hooks)
		require.ErrorContains(t, f.keeper.CheckEconHooks(), name)
		require.ErrorIs(t, f.keeper.BeginBlocker(f.ctx), types.ErrFeeRule5Unavailable)
		params, err := f.keeper.Params.Get(f.ctx)
		require.NoError(t, err)
		require.ErrorIs(t, f.keeper.initFeeRule5Genesis(f.ctx, types.GenesisState{Params: params}), types.ErrFeeRule5Unavailable)
		if name == "Gateway" {
			require.ErrorIs(t, f.keeper.requireGatewayStake(f.ctx, params, f.hub.builders[0]), types.ErrFeeRule5Unavailable)
		}
	}
	old := newV1FixtureUndispatched(t, false)
	require.NoError(t, old.keeper.BeginBlocker(old.ctx), "a chain on fee rule 3 needs none")
	require.NoError(t, old.keeper.initFeeRule5Genesis(old.ctx, types.GenesisState{Params: old.v1Params}))
}

// BenchmarkDrawCheck tells what checking one draw costs for a pool of 200 members,
// with the pool already read.
func BenchmarkDrawCheck(b *testing.B) {
	pool := make([]dispatch.RosterMember, 200)
	for i := range pool {
		pool[i] = dispatch.RosterMember{Slot: uint32(i), SlotVersion: 1, OperatorAddress: fmt.Sprint(i), CandidateWeight: uint64(i%7 + 1)}
	}
	record := types.DispatchRecordState{VrfOutput: bytes.Repeat([]byte{7}, 32), StickySnapshot: &types.DispatchStickySnapshotV1{}}
	params := types.DefaultTaskParams()
	for b.Loop() {
		if _, _, err := dispatchExpectedOrder("bench", record, nil, pool, dispatchClasses{}, params, 1); err != nil {
			b.Fatal(err)
		}
	}
}

// Executing a penalty for cheating forfeits the operator's reward of that role for
// the day the task was reported on. A penalty for anything else does not, and the
// penalty goes through whatever the ledger answers.
func TestCheatingForfeitsTheDayReward(t *testing.T) {
	setup := func(t *testing.T) (*v1Fixture, *econStub, string) {
		f, stub := newFeeRule5Fixture(t, 10_000_000_000, 0)
		settlement, _ := f.settleUnselected(t)
		f.ctx = onEconDay(f.ctx, econTestDay+2)
		return f, stub, settlement.GetWorkerOperatorAddress()
	}
	height := func(f *v1Fixture) uint64 { return uint64(sdk.UnwrapSDKContext(f.ctx).BlockHeight()) }
	cheat := func(f *v1Fixture, worker string, kind types.PendingCheatEffectKindV1) error {
		effect := types.PendingCheatEffectState{
			EffectId: 1, Worker: worker, ModelId: f.modelID, TriggerPeriod: 999, TriggerTaskId: f.taskID, ConfirmedHeight: height(f),
			ExecuteAtHeight: height(f), EffectKind: kind, SlashBps: 500, UnpaidRoutingFee: shared.NewAmount(0), UnpaidGasReimbursements: shared.NewAmount(0),
		}
		if err := f.keeper.V1C2.PendingEffect.Set(f.ctx, 1, effect); err != nil {
			return err
		}
		return f.keeper.v1ExecuteEffect(f.ctx, effect, height(f))
	}
	// The vote is judged on econTestDay+2 and the penalty executed three days later.
	vote := func(f *v1Fixture, kind types.V1VerifierFaultKindV1, between ...func()) error {
		id, err := f.keeper.v1QueuePenalty(f.ctx, f.verifiers[0], f.taskID, kind, 500, false, f.v1Params, height(f))
		if err != nil {
			return err
		}
		for _, step := range between {
			step()
		}
		f.ctx = onEconDay(f.ctx, econTestDay+5)
		return f.keeper.v1ExecutePenalty(f.ctx, id, height(f))
	}
	t.Run("Worker", func(t *testing.T) {
		f, stub, worker := setup(t)
		require.NoError(t, cheat(f, worker, types.PendingCheatEffectKindV1_PENDING_CHEAT_EFFECT_KIND_V1_CHEAT))
		require.Equal(t, []string{fmt.Sprint(econTestDay, " ", worker, " ", false)}, stub.forfeited)
	})
	t.Run("late material is not cheating", func(t *testing.T) {
		f, stub, worker := setup(t)
		require.NoError(t, cheat(f, worker, types.PendingCheatEffectKindV1_PENDING_CHEAT_EFFECT_KIND_V1_MATERIAL_EXPIRED))
		require.NotContains(t, stub.calls, "ForfeitDayReward")
	})
	for _, kind := range []types.V1VerifierFaultKindV1{
		types.V1VerifierFaultKindV1_V1_VERIFIER_FAULT_KIND_V1_WRONG_VOTE, types.V1VerifierFaultKindV1_V1_VERIFIER_FAULT_KIND_V1_UNREVEALED_AS_WRONG,
	} {
		for name, cleaned := range map[string]bool{"": false, " after the task was cleaned up": true} {
			t.Run("Checker "+kind.String()+name, func(t *testing.T) {
				f, stub, _ := setup(t)
				require.NoError(t, vote(f, kind, func() {
					if cleaned {
						require.NoError(t, f.keeper.TaskSettlement.Remove(f.ctx, f.taskKey))
						require.NoError(t, f.keeper.TaskBudget.Remove(f.ctx, f.taskKey))
					}
				}))
				require.Equal(t, []string{fmt.Sprint(econTestDay+2, " ", f.verifiers[0], " ", true)}, stub.forfeited)
				left, err := f.keeper.Econ.ForfeitDays.Iterate(f.ctx, nil)
				require.NoError(t, err)
				keys, err := left.Keys()
				require.NoError(t, err)
				require.Empty(t, keys, "the noted day goes with the penalty")
			})
		}
	}
	t.Run("Checker after an import", func(t *testing.T) {
		f, stub, _ := setup(t)
		require.NoError(t, vote(f, types.V1VerifierFaultKindV1_V1_VERIFIER_FAULT_KIND_V1_WRONG_VOTE, func() {
			require.NoError(t, f.keeper.Econ.ForfeitDays.Clear(f.ctx, nil))
		}))
		require.Equal(t, []string{fmt.Sprint(econTestDay, " ", f.verifiers[0], " ", true)}, stub.forfeited, "the settlement tells the day")
	})
	t.Run("a missed vote is not cheating", func(t *testing.T) {
		f, stub, _ := setup(t)
		require.NoError(t, vote(f, types.V1VerifierFaultKindV1_V1_VERIFIER_FAULT_KIND_V1_MISS))
		require.NotContains(t, stub.calls, "ForfeitDayReward")
	})
	for _, how := range []string{"error", "panic"} {
		t.Run("ledger "+how, func(t *testing.T) {
			f, stub, worker := setup(t)
			stub.fail["ForfeitDayReward"] = how
			ctx := sdk.UnwrapSDKContext(f.ctx).WithEventManager(sdk.NewEventManager())
			f.ctx = ctx
			require.NoError(t, cheat(f, worker, types.PendingCheatEffectKindV1_PENDING_CHEAT_EFFECT_KIND_V1_CHEAT))
			require.Equal(t, []string{"forfeit_day_reward"}, hookFailures(ctx.EventManager().Events()))
			has, err := f.keeper.V1C2.PendingEffect.Has(f.ctx, 1)
			require.NoError(t, err)
			require.False(t, has, "the penalty is executed")
		})
	}
	t.Run("a store fault is passed on", func(t *testing.T) {
		f, stub, worker := setup(t)
		stub.fail["ForfeitDayReward"] = "store"
		require.PanicsWithValue(t, errStoreFault, func() {
			_ = cheat(f, worker, types.PendingCheatEffectKindV1_PENDING_CHEAT_EFFECT_KIND_V1_CHEAT)
		})
	})
	t.Run("before fee rule 5", func(t *testing.T) {
		f := newV1FixtureUndispatched(t, false)
		stub := newEconStub()
		f.keeper.SetEconHooks(stub.hooks())
		settlement, _ := f.settleUnselected(t)
		ctx := sdk.UnwrapSDKContext(f.ctx).WithEventManager(sdk.NewEventManager())
		f.ctx = ctx
		require.NoError(t, cheat(f, settlement.GetWorkerOperatorAddress(), types.PendingCheatEffectKindV1_PENDING_CHEAT_EFFECT_KIND_V1_CHEAT))
		f.keeper.forfeitDayReward(f.ctx, bytes32(0x55), f.verifiers[0], true)
		require.Empty(t, stub.calls)
		require.Empty(t, hookFailures(ctx.EventManager().Events()))
	})
}
