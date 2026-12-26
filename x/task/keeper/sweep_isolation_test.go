package keeper

import (
	"bytes"
	"context"
	"math"
	"testing"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/task/types"
)

func isolationID(tag byte) []byte { return bytes.Repeat([]byte{tag}, types.Hash32Len) }

// putUnreadable stores a value under key that does not decode.
func putUnreadable[K, V any](t *testing.T, f *internalFixture, m collections.Map[K, V], key K) {
	t.Helper()
	raw, err := collections.EncodeKeyWithPrefix(m.GetPrefix(), m.KeyCodec(), key)
	require.NoError(t, err)
	require.NoError(t, f.keeper.storeService.OpenKVStore(f.ctx).Set(raw, []byte{0xff, 0xff, 0xff}))
}

func (f *internalFixture) endBlockAt(t *testing.T, height int64) sdk.Context {
	t.Helper()
	ctx := sdk.UnwrapSDKContext(f.ctx).WithBlockHeight(height).WithEventManager(sdk.NewEventManager())
	_, err := f.keeper.RunEndBlockDeadlineSweeps(ctx, uint64(height), 64)
	require.NoError(t, err)
	return ctx
}

func eventsOf(ctx sdk.Context, kind string) []sdk.Event {
	var found []sdk.Event
	for _, event := range ctx.EventManager().Events() {
		if event.Type == kind {
			found = append(found, event)
		}
	}
	return found
}

func attribute(t *testing.T, event sdk.Event, key string) string {
	t.Helper()
	value, ok := event.GetAttribute(key)
	require.True(t, ok, key)
	return value.Value
}

// addRows puts a row that cannot be processed in front of another one. The
// second is processed (it is stale, so its row goes) or fails on its own.
func addRows[K any](t *testing.T, f *internalFixture, set collections.KeySet[K], bad, next K) func(ctx sdk.Context, nextFails bool) {
	t.Helper()
	require.NoError(t, set.Set(f.ctx, bad))
	require.NoError(t, set.Set(f.ctx, next))
	return func(ctx sdk.Context, nextFails bool) {
		t.Helper()
		check := func(key K, held bool) {
			ref, isHeld, err := sweepRow(ctx, f.keeper, set, key, uint64(ctx.BlockHeight()))
			require.NoError(t, err)
			require.Equal(t, held, isHeld)
			present, err := set.Has(ctx, key)
			require.NoError(t, err)
			require.Equal(t, held, present, "a held row keeps its place in the index")
			if held {
				require.Equal(t, uint64(1), ref.attempts)
			}
		}
		check(bad, true)
		check(next, nextFails)
	}
}

func TestOneBadRowDoesNotStopTheRowsBehindIt(t *testing.T) {
	a, b := isolationID(1), isolationID(2)
	badStream := func(t *testing.T, f *internalFixture) { putUnreadable(t, f, f.keeper.Stream, a) }
	pair := func(set func(Keeper) collections.KeySet[types.SessionHeightIndexKey]) func(*testing.T, *internalFixture) func(sdk.Context, bool) {
		return func(t *testing.T, f *internalFixture) func(sdk.Context, bool) {
			return addRows(t, f, set(f.keeper), collections.Join(uint64(5), a), collections.Join(uint64(6), b))
		}
	}
	cases := map[string]struct {
		corrupt func(*testing.T, *internalFixture)
		rows    func(*testing.T, *internalFixture) func(sdk.Context, bool)
		// nextFails: this queue has no stale rows, so the second row fails too,
		// which shows that it was tried.
		nextFails bool
	}{
		"session withdraw":   {badStream, pair(func(k Keeper) collections.KeySet[types.SessionHeightIndexKey] { return k.SessionWithdrawIndex }), false},
		"session key change": {badStream, pair(func(k Keeper) collections.KeySet[types.SessionHeightIndexKey] { return k.SessionKeyChangeIndex }), false},
		"session takeover":   {badStream, pair(func(k Keeper) collections.KeySet[types.SessionHeightIndexKey] { return k.SessionTakeoverIndex }), false},
		"session history":    {badStream, pair(func(k Keeper) collections.KeySet[types.SessionHeightIndexKey] { return k.SessionHistoryPruneIndex }), false},
		"order cancel": {badStream, func(t *testing.T, f *internalFixture) func(sdk.Context, bool) {
			return addRows(t, f, f.keeper.OrderCancelIndex, collections.Join3(uint64(5), a, uint64(0)), collections.Join3(uint64(6), b, uint64(0)))
		}, false},
		"session lifecycle": {badStream, func(t *testing.T, f *internalFixture) func(sdk.Context, bool) {
			idle := types.SessionLifecycleAction_SESSION_LIFECYCLE_ACTION_MARK_IDLE
			return addRows(t, f, f.keeper.SessionLifecycleIndex, types.NewSessionLifecycleIndexKey(5, a, idle), types.NewSessionLifecycleIndexKey(6, b, idle))
		}, false},
		"task terminal summary": {func(t *testing.T, f *internalFixture) { putUnreadable(t, f, f.keeper.TaskTerminalSummary, a) },
			pair(func(k Keeper) collections.KeySet[types.SessionHeightIndexKey] { return k.TaskTerminalSummaryPruneIndex }), false},
		"task failure class": {func(t *testing.T, f *internalFixture) {
			putUnreadable(t, f, f.keeper.TaskFailureClass, types.NewVerifyRoundKey(a, 1))
		}, func(t *testing.T, f *internalFixture) func(sdk.Context, bool) {
			return addRows(t, f, f.keeper.TaskFailureClassWindowPruneIndex, types.NewTaskFailureClassPruneKey(5, a, 1), types.NewTaskFailureClassPruneKey(6, b, 1))
		}, false},
		"worker batch close": {func(t *testing.T, f *internalFixture) {
			putUnreadable(t, f, f.keeper.WorkerBatch, collections.Join(a[:20], uint64(1)))
		}, func(t *testing.T, f *internalFixture) func(sdk.Context, bool) {
			return addRows(t, f, f.keeper.WorkerBatchCloseIndex, collections.Join3(uint64(5), a[:20], uint64(1)), collections.Join3(uint64(6), b[:20], uint64(1)))
		}, false},
		"params history": {func(t *testing.T, f *internalFixture) { putUnreadable(t, f, f.keeper.ParamsHistory, uint64(901)) },
			func(t *testing.T, f *internalFixture) func(sdk.Context, bool) {
				return addRows(t, f, f.keeper.ParamsHistoryPruneIndex, collections.Join(uint64(5), uint64(901)), collections.Join(uint64(6), uint64(902)))
			}, false},
	}
	// A dispatch row without its record is an error of its own.
	for name, set := range map[string]func(Keeper) collections.KeySet[types.SessionHeightIndexKey]{
		"dispatch claim maturity":       func(k Keeper) collections.KeySet[types.SessionHeightIndexKey] { return k.DispatchClaimRebuttal },
		"dispatch challenge maturity":   func(k Keeper) collections.KeySet[types.SessionHeightIndexKey] { return k.DispatchChallengeResponse },
		"dispatch record prune":         func(k Keeper) collections.KeySet[types.SessionHeightIndexKey] { return k.DispatchRecordPrune },
		"dispatch claim prune":          func(k Keeper) collections.KeySet[types.SessionHeightIndexKey] { return k.DispatchClaimPrune },
		"dispatch challenge prune":      func(k Keeper) collections.KeySet[types.SessionHeightIndexKey] { return k.DispatchChallengePrune },
		"dispatch winner prune":         func(k Keeper) collections.KeySet[types.SessionHeightIndexKey] { return k.DispatchWinnerIneligiblePrune },
		"dispatch takeover prune":       func(k Keeper) collections.KeySet[types.SessionHeightIndexKey] { return k.TakeoverEntryReceiptPrune },
		"dispatch round acceptor prune": func(k Keeper) collections.KeySet[types.SessionHeightIndexKey] { return k.DispatchRoundAcceptorPrune },
	} {
		entry := cases[name]
		entry.corrupt, entry.rows, entry.nextFails = func(*testing.T, *internalFixture) {}, pair(set), true
		cases[name] = entry
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := initInternalFixture(t)
			tc.corrupt(t, f)
			check := tc.rows(t, f)
			ctx := f.endBlockAt(t, 10)
			check(ctx, tc.nextFails)
			events := eventsOf(ctx, EventTypeSweepRowHeld)
			want := 1
			if tc.nextFails {
				want = 2
			}
			require.Len(t, events, want)
			require.Equal(t, "7210", attribute(t, events[0], "retry_height"))
			require.Empty(t, eventsOf(ctx, EventTypeSweepStepFailed))
		})
	}
}

func TestHeldRowIsRetriedAFewTimesAndThenLeftAlone(t *testing.T) {
	f := initInternalFixture(t)
	key := collections.Join(uint64(5), isolationID(1))
	putUnreadable(t, f, f.keeper.Stream, isolationID(1))
	require.NoError(t, f.keeper.SessionWithdrawIndex.Set(f.ctx, key))

	height := int64(10)
	for attempt := int64(1); attempt <= maxSweepRowAttempts; attempt++ {
		ctx := f.endBlockAt(t, height)
		events := eventsOf(ctx, EventTypeSweepRowHeld)
		require.Len(t, events, 1)
		require.Equal(t, []string{"false", "true"}[attempt/maxSweepRowAttempts], attribute(t, events[0], "stopped"))
		wait := int64(deadlineSweepFailureRetryBlocksV1) << (attempt - 1)
		require.Empty(t, eventsOf(f.endBlockAt(t, height+wait-1), EventTypeSweepRowHeld), "not before its retry height")
		height += wait
	}
	require.Empty(t, eventsOf(f.endBlockAt(t, math.MaxInt64/2), EventTypeSweepRowHeld))
	failures, err := f.keeper.Sweep.FailureCounts.Get(f.ctx, "session_withdraw_index")
	require.NoError(t, err)
	require.Equal(t, uint64(maxSweepRowAttempts), failures.K1())

	// After a fix the row is processed like any other and its hold is gone.
	require.NoError(t, f.keeper.Stream.Remove(f.ctx, isolationID(1)))
	require.NoError(t, f.keeper.ReleaseSweepRowHolds(f.ctx))
	f.endBlockAt(t, height)
	has, err := f.keeper.SessionWithdrawIndex.Has(f.ctx, key)
	require.NoError(t, err)
	require.False(t, has)
}

func TestSuccessfulRetryRemovesTheHold(t *testing.T) {
	f := initInternalFixture(t)
	putUnreadable(t, f, f.keeper.Stream, isolationID(1))
	require.NoError(t, f.keeper.SessionWithdrawIndex.Set(f.ctx, collections.Join(uint64(5), isolationID(1))))
	f.endBlockAt(t, 10)
	require.NoError(t, f.keeper.Stream.Remove(f.ctx, isolationID(1)))
	f.endBlockAt(t, 7210)
	iter, err := f.keeper.Sweep.RowHolds.Iterate(f.ctx, nil)
	require.NoError(t, err)
	defer iter.Close()
	require.False(t, iter.Valid())
}

// An index whose head cannot be read stops that queue only. It is counted in
// every block and reported in the first one.
func TestUnreadableHeadStopsOnlyItsQueue(t *testing.T) {
	f := initInternalFixture(t)
	for _, prefix := range [][]byte{
		collections.Map[types.DeadlineIndexKey, collections.NoValue](f.keeper.DispatchClaimRebuttal).GetPrefix(),
		collections.Map[types.DeadlineIndexKey, collections.NoValue](f.keeper.AnchorPanelDueIndex).GetPrefix(),
	} {
		require.NoError(t, f.keeper.storeService.OpenKVStore(f.ctx).Set(append(bytes.Clone(prefix), 0, 1), []byte{}))
	}
	stale := collections.Join(uint64(5), isolationID(2))
	require.NoError(t, f.keeper.SessionWithdrawIndex.Set(f.ctx, stale))

	events := eventsOf(f.endBlockAt(t, 10), EventTypeSweepStepFailed)
	require.Len(t, events, 2)
	require.Equal(t, "anchor_panel", attribute(t, events[0], "step"))
	require.Equal(t, "queue_dispatch_claim", attribute(t, events[1], "step"))
	has, err := f.keeper.SessionWithdrawIndex.Has(f.ctx, stale)
	require.NoError(t, err)
	require.False(t, has)

	require.Empty(t, eventsOf(f.endBlockAt(t, 11), EventTypeSweepStepFailed))
	failures, err := f.keeper.Sweep.FailureCounts.Get(f.ctx, "queue_dispatch_claim")
	require.NoError(t, err)
	require.Equal(t, collections.Join(uint64(2), uint64(11)), failures)
}

// The outage clock goes on when a declaration cannot be read.
func TestUnreadableDeclarationDoesNotStopTheOutageClock(t *testing.T) {
	f := initInternalFixture(t)
	declarer := isolationID(3)[:20]
	require.NoError(t, f.keeper.v1EnsureClock(f.ctx, 1))
	require.NoError(t, f.keeper.V1PB.OutageDeclDue.Set(f.ctx, collections.Join(uint64(5), declarer)))
	putUnreadable(t, f, f.keeper.V1PB.OutageDecl, declarer)

	ctx := sdk.UnwrapSDKContext(f.ctx).WithBlockHeight(10).WithEventManager(sdk.NewEventManager())
	require.NoError(t, f.keeper.BeginBlocker(ctx))
	clock, found, err := f.keeper.v1Clock(ctx)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, uint64(10), clock.BitmapTipHeight)
	events := eventsOf(ctx, EventTypeSweepStepFailed)
	require.Len(t, events, 1)
	require.Equal(t, "v1_expire_declarations", attribute(t, events[0], "step"))
}

// Rows that move themselves to a later height have the same event and counter.
func TestDeferredDeadlineRowIsCountedAndAnnounced(t *testing.T) {
	f := initInternalFixture(t)
	ctx := sdk.UnwrapSDKContext(f.ctx).WithBlockHeight(10).WithEventManager(sdk.NewEventManager())
	require.NoError(t, addDeadlineIndex(ctx, f.keeper.SettlementDeadlineIndex, isolationID(1), 5))
	require.NoError(t, f.keeper.deferFailedDeadlineRow(ctx, f.keeper.SettlementDeadlineIndex, isolationID(1), 5, 10, types.ErrInvariantBroken))
	events := eventsOf(ctx, EventTypeSweepRowHeld)
	require.Len(t, events, 1)
	require.Equal(t, "settlement_deadline_index", attribute(t, events[0], "index"))
	require.Equal(t, "1", attribute(t, events[0], "index_failures"))
}

// A handler that panics costs its own row only.
func TestPanickingDeadlineHandlerDefersItsRowOnly(t *testing.T) {
	f := initInternalFixture(t)
	set := f.keeper.SettlementDeadlineIndex
	bad, good := isolationID(1), isolationID(2)
	require.NoError(t, addDeadlineIndex(f.ctx, set, bad, 5))
	require.NoError(t, addDeadlineIndex(f.ctx, set, good, 6))
	usage, err := f.keeper.sweepExpiredTaskDeadlinesWithBudget(f.ctx, set, 10, 8, 1<<20,
		func(_ context.Context, taskID types.TaskKey, _ uint64) (deadlineSweepOutcome, uint64, error) {
			if bytes.Equal(taskID, bad) {
				panic("broken row")
			}
			return deadlineSweepStale, 0, nil
		})
	require.NoError(t, err)
	require.Equal(t, uint64(2), usage.visited)
	for key, want := range map[uint64]bool{5: false, 10 + deadlineSweepFailureRetryBlocksV1: true} {
		has, err := set.Has(f.ctx, types.NewDeadlineIndexKey(key, bad))
		require.NoError(t, err)
		require.Equal(t, want, has)
	}
	has, err := set.Has(f.ctx, types.NewDeadlineIndexKey(6, good))
	require.NoError(t, err)
	require.False(t, has)
}
