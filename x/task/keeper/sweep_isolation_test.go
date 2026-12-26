package keeper

import (
	"bytes"
	"context"
	"math"
	"strconv"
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
			ref, isHeld, err := sweepRow(ctx, f.keeper, collections.Map[K, collections.NoValue](set), key, uint64(ctx.BlockHeight()))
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
		"worker batch payment": {func(t *testing.T, f *internalFixture) {
			putUnreadable(t, f, f.keeper.WorkerBatch, collections.Join(a[:20], uint64(1)))
			params, err := f.keeper.Params.Get(f.ctx)
			require.NoError(t, err)
			params.Verification.BatchSettlementMaxWorkersPerBlock = 8
			require.NoError(t, f.keeper.Params.Set(f.ctx, params))
		}, func(t *testing.T, f *internalFixture) func(sdk.Context, bool) {
			return addRows(t, f, f.keeper.WorkerBatchQueue, collections.Join3(uint64(5), a[:20], uint64(1)), collections.Join3(uint64(6), b[:20], uint64(1)))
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

// holdWaits are the blocks between the attempts at a row that keeps failing.
var holdWaits = []int64{7200, 14400, 28800, 57600, 57600, 57600, 57600}

// A row that carries money is tried again for as long as it fails.
func TestHeldMoneyRowIsRetriedForAsLongAsItFails(t *testing.T) {
	f := initInternalFixture(t)
	key := collections.Join(uint64(5), isolationID(1))
	putUnreadable(t, f, f.keeper.Stream, isolationID(1))
	require.NoError(t, f.keeper.SessionWithdrawIndex.Set(f.ctx, key))

	height := int64(10)
	for _, wait := range holdWaits {
		events := eventsOf(f.endBlockAt(t, height), EventTypeSweepRowHeld)
		require.Len(t, events, 1)
		require.Equal(t, "false", attribute(t, events[0], "stopped"))
		require.Empty(t, eventsOf(f.endBlockAt(t, height+wait-1), EventTypeSweepRowHeld), "not before its retry height")
		height += wait
	}
	failures, err := f.keeper.Sweep.FailureCounts.Get(f.ctx, "session_withdraw_index")
	require.NoError(t, err)
	require.Equal(t, uint64(len(holdWaits)), failures.K1())

	// Once the cause is gone the row needs nobody to release it.
	require.NoError(t, f.keeper.Stream.Remove(f.ctx, isolationID(1)))
	f.endBlockAt(t, height)
	has, err := f.keeper.SessionWithdrawIndex.Has(f.ctx, key)
	require.NoError(t, err)
	require.False(t, has)
}

// A row that only removes an old record is left alone in the end.
func TestHeldCleanupRowIsLeftAloneAfterAFewAttempts(t *testing.T) {
	f := initInternalFixture(t)
	key := types.NewDeadlineIndexKey(5, isolationID(1))
	putUnreadable(t, f, f.keeper.TaskTerminalSummary, isolationID(1))
	require.NoError(t, f.keeper.TaskTerminalSummaryPruneIndex.Set(f.ctx, key))
	height := int64(10)
	for attempt := 1; attempt <= maxCleanupAttempts; attempt++ {
		events := eventsOf(f.endBlockAt(t, height), EventTypeSweepRowHeld)
		require.Len(t, events, 1)
		require.Equal(t, strconv.FormatBool(attempt == maxCleanupAttempts), attribute(t, events[0], "stopped"))
		height += holdWaits[attempt-1]
	}
	require.Empty(t, eventsOf(f.endBlockAt(t, math.MaxInt64/2), EventTypeSweepRowHeld))
	require.NoError(t, f.keeper.TaskTerminalSummary.Remove(f.ctx, isolationID(1)))
	require.NoError(t, f.keeper.ReleaseSweepRowHolds(f.ctx))
	f.endBlockAt(t, height)
	has, err := f.keeper.TaskTerminalSummaryPruneIndex.Has(f.ctx, key)
	require.NoError(t, err)
	require.False(t, has)
}

// Held rows never hide the rows behind them, however many there are.
func TestRowsBehindManyHeldRowsAreProcessed(t *testing.T) {
	f := initInternalFixture(t)
	const held = 5*maxHeldRowsScanned/2 + 3
	set := f.keeper.SessionWithdrawIndex
	id := func(n int) []byte {
		return append(bytes.Repeat([]byte{7}, types.Hash32Len-4), byte(n>>24), byte(n>>16), byte(n>>8), byte(n))
	}
	for n := 0; n < held; n++ {
		key := collections.Join(uint64(5), id(n))
		require.NoError(t, set.Set(f.ctx, key))
		ref, _, err := sweepRow(f.ctx, f.keeper, collections.Map[types.SessionHeightIndexKey, collections.NoValue](set), key, 9)
		require.NoError(t, err)
		require.NoError(t, f.keeper.holdSweepRow(f.ctx, ref, 9, types.ErrInvariantBroken))
	}
	limitEvents := 0
	gone := func(key types.SessionHeightIndexKey, from, blocks int64) {
		t.Helper()
		for height := from; height < from+blocks; height++ {
			limitEvents += len(eventsOf(f.endBlockAt(t, height), EventTypeSweepScanLimit))
		}
		has, err := set.Has(f.ctx, key)
		require.NoError(t, err)
		require.False(t, has)
	}
	behind := collections.Join(uint64(6), isolationID(8))
	require.NoError(t, set.Set(f.ctx, behind))
	gone(behind, 10, 4)
	// A row that sorts before the place the lookup has reached is found too.
	before := collections.Join(uint64(4), isolationID(8))
	require.NoError(t, set.Set(f.ctx, before))
	gone(before, 20, 8)
	require.Equal(t, 1, limitEvents, "announced once, not in every block")

	// A queue that has work in every block still starts over.
	require.NoError(t, set.Set(f.ctx, before))
	for height := uint64(30); height < 38; height++ {
		require.NoError(t, set.Set(f.ctx, collections.Join(uint64(6), id(int(height)<<8))))
		rows, err := dueSweepRows(f.ctx, f.keeper, collections.Map[types.SessionHeightIndexKey, collections.NoValue](set), nil, dueBy(pairHeight[[]byte], height), height, 4)
		require.NoError(t, err)
		for _, row := range rows {
			require.NoError(t, set.Remove(f.ctx, row.key))
		}
	}
	has, err := set.Has(f.ctx, before)
	require.NoError(t, err)
	require.False(t, has)

	// When all of them are due again, a block tries a bounded number of the ones
	// that keep failing, and the row behind them is still processed.
	for n := 0; n < held; n++ {
		putUnreadable(t, f, f.keeper.Stream, id(n))
	}
	require.NoError(t, set.Set(f.ctx, behind))
	require.Len(t, eventsOf(f.endBlockAt(t, 9+7200), EventTypeSweepRowHeld), maxFailedRetriesPerBlock)
	gone(behind, 9+7201, 8)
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

// The evidence cleanup moves a task it cannot clean up and goes on with the next.
func TestUncleanableTaskIsPutOffAlone(t *testing.T) {
	f := initInternalFixture(t)
	bad, next := isolationID(1), isolationID(2)
	putUnreadable(t, f, f.keeper.TaskCleanupCursor, bad)
	putUnreadable(t, f, f.keeper.TaskCleanupCursor, next)
	require.NoError(t, addDeadlineIndex(f.ctx, f.keeper.EvidenceCleanupIndex, bad, 5))
	require.NoError(t, addDeadlineIndex(f.ctx, f.keeper.EvidenceCleanupIndex, next, 6))
	ctx := f.endBlockAt(t, 10)
	require.Len(t, eventsOf(ctx, EventTypeSweepRowHeld), 2)
	require.Empty(t, eventsOf(ctx, EventTypeSweepStepFailed))
	for _, id := range [][]byte{bad, next} {
		has, err := f.keeper.EvidenceCleanupIndex.Has(ctx, types.NewDeadlineIndexKey(10+deadlineSweepFailureRetryBlocksV1, id))
		require.NoError(t, err)
		require.True(t, has)
	}
}

// One V1 queue item that panics, and one whose record cannot be read at all, do
// not keep the others from their turn.
func TestBadV1ItemDoesNotStopTheOthers(t *testing.T) {
	f := initInternalFixture(t)
	set := f.keeper.V1C3.AssignQueue
	panics, unreadable, good := isolationID(1), isolationID(2), isolationID(3)
	for i, id := range [][]byte{panics, unreadable, good} {
		require.NoError(t, set.Set(f.ctx, types.NewDeadlineIndexKey(uint64(5+i), id)))
	}
	ctx := sdk.UnwrapSDKContext(f.ctx).WithBlockHeight(10).WithEventManager(sdk.NewEventManager())
	require.NoError(t, sweepDueRows(ctx, f.keeper, set, dueBy(pairHeight[[]byte], 10), 10, 8,
		func(ctx context.Context, key types.DeadlineIndexKey) error {
			require.NoError(t, set.Remove(ctx, key))
			switch {
			case bytes.Equal(key.K2(), panics):
				panic("broken item")
			case bytes.Equal(key.K2(), unreadable):
				return types.ErrInvariantBroken
			}
			return nil
		},
		func(ctx context.Context, key types.DeadlineIndexKey, _ error) error {
			require.NoError(t, set.Remove(ctx, key))
			if bytes.Equal(key.K2(), unreadable) {
				return types.ErrInvariantBroken
			}
			return set.Set(ctx, types.NewDeadlineIndexKey(26, key.K2()))
		}))
	var left []uint64
	require.NoError(t, set.Walk(ctx, nil, func(key types.DeadlineIndexKey) (bool, error) {
		left = append(left, key.K1())
		return false, nil
	}))
	require.Equal(t, []uint64{6, 26}, left, "one is moved, the other is held in its place")
	require.Len(t, eventsOf(ctx, EventTypeSweepRowHeld), 2)
	rows, err := dueSweepRows(ctx, f.keeper, collections.Map[types.DeadlineIndexKey, collections.NoValue](set), nil, dueBy(pairHeight[[]byte], 11), 11, 8)
	require.NoError(t, err)
	require.Empty(t, rows)
}

// A batch publication, a panel deadline and a draw whose records do not decode
// are held; the queue itself does not fail.
func TestUnreadableV1RecordsAreHeld(t *testing.T) {
	f := initInternalFixture(t)
	task, worker := isolationID(1), isolationID(2)[:20]
	putUnreadable(t, f, f.keeper.WorkerBatch, collections.Join(worker, uint64(1)))
	require.NoError(t, f.keeper.V1C2.BatchPubDue.Set(f.ctx, collections.Join3(uint64(5), worker, uint64(1))))
	putUnreadable(t, f, f.keeper.V1C3.Panel, task)
	require.NoError(t, f.keeper.V1C3.PanelDue.Set(f.ctx, types.NewDeadlineIndexKey(5, task)))
	putUnreadable(t, f, f.keeper.V1.AuditMeta, task)
	putUnreadable(t, f, f.keeper.V1.DrawHeight, uint64(5))
	require.NoError(t, f.keeper.V1.PendingDraw.Set(f.ctx, types.NewDeadlineIndexKey(5, task)))
	require.NoError(t, f.keeper.V1.BillingHoldDue.Set(f.ctx, types.NewDeadlineIndexKey(5, task)))
	ctx := sdk.UnwrapSDKContext(f.ctx).WithBlockHeight(10).WithEventManager(sdk.NewEventManager())
	require.NoError(t, f.keeper.v1ProcessBatchPublications(ctx, 10, 8))
	require.NoError(t, f.keeper.v1RunPanelDue(ctx, 10))
	require.NoError(t, f.keeper.v1ProcessDraws(ctx, 10, 8))
	require.NoError(t, f.keeper.v1ExpireBillingHolds(ctx, 10, 8))
	events := eventsOf(ctx, EventTypeSweepRowHeld)
	require.Len(t, events, 4)
	for _, event := range events {
		require.Equal(t, "7210", attribute(t, event, "retry_height"))
	}
}

func TestHeldRowsCanBeReadFromTheRawStore(t *testing.T) {
	f := initInternalFixture(t)
	require.NoError(t, f.keeper.holdSweepRow(f.ctx, sweepRowRef{index: "some_index", key: []byte{1, 0, 2}}, 10, types.ErrInvariantBroken))
	raw, err := collections.EncodeKeyWithPrefix(f.keeper.Sweep.RowHolds.GetPrefix(), f.keeper.Sweep.RowHolds.KeyCodec(), collections.Join("some_index", []byte{1, 0, 2}))
	require.NoError(t, err)
	value, err := f.keeper.storeService.OpenKVStore(f.ctx).Get(raw)
	require.NoError(t, err)
	index, row, attempts, retry, err := DecodeSweepRowHold(raw, value)
	require.NoError(t, err)
	require.Equal(t, []any{"some_index", []byte{1, 0, 2}, uint64(1), uint64(7210)}, []any{index, row, attempts, retry})
	raw, err = collections.EncodeKeyWithPrefix(f.keeper.Sweep.FailureCounts.GetPrefix(), collections.StringKey, "some_index")
	require.NoError(t, err)
	value, err = f.keeper.storeService.OpenKVStore(f.ctx).Get(raw)
	require.NoError(t, err)
	name, failures, last, err := DecodeSweepFailureCount(raw, value)
	require.NoError(t, err)
	require.Equal(t, []any{"some_index", uint64(1), uint64(10)}, []any{name, failures, last})
}
