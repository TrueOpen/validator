package keeper

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"math"
	"strconv"

	"cosmossdk.io/collections"
	collcodec "cosmossdk.io/collections/codec"
	errorsmod "cosmossdk.io/errors"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/internal/blockstep"
	"github.com/TrueOpen/node/x/task/types"
)

// One row that cannot be processed must not stop the chain or the rows behind
// it. A failing row stays in its index, so nothing is lost and every relation
// between the index and its record still holds, and is held: the queue passes
// over it until retry_height. A row that carries money or a penalty is tried
// again for as long as it fails; one that only removes old records is left alone
// after maxCleanupAttempts, until ReleaseSweepRowHolds. A failure that belongs to
// no row skips its queue for the block. Every failure is counted and has an
// event.

const (
	maxCleanupAttempts = 5
	// The wait doubles with every attempt, up to 7200 << 3 = 57600 blocks.
	maxSweepBackoffDoublings = 3
	// maxFailedRetriesPerBlock bounds how much of a block one index spends on
	// rows that failed before and fail again.
	maxFailedRetriesPerBlock = 10
	// maxHeldRowsScanned bounds how many held rows one lookup passes over. The
	// next lookup goes on from there, so held rows never hide the ones behind.
	maxHeldRowsScanned = 100
	// A step that fails in every block is reported in the first of them and then
	// once in this many.
	sweepStepReportInterval = 600

	EventTypeSweepRowHeld    = "task_sweep_row_held"
	EventTypeSweepStepFailed = "task_sweep_step_failed"
	EventTypeSweepScanLimit  = "task_sweep_held_rows_exceed_scan"
)

type (
	sweepRowHoldKey = collections.Pair[string, []byte]
	uint64Pair      = collections.Pair[uint64, uint64]
)

// sweepIsolationStores are working rows: genesis carries none, so an import
// tries every row again.
type sweepIsolationStores struct {
	// RowHolds is (index name, index key) -> (attempts, retry height).
	RowHolds collections.Map[sweepRowHoldKey, uint64Pair]
	// FailureCounts is index or step name -> (failures, height of the last).
	FailureCounts collections.Map[string, uint64Pair]
	// ScanCursors is index name -> the key at which a lookup stopped because it
	// had passed over maxHeldRowsScanned held rows.
	ScanCursors collections.Map[string, []byte]
	// FailedRetries is index name -> (height, rows that failed again in it).
	FailedRetries collections.Map[string, uint64Pair]
	// UnrefundedTasks is (close height, task) of the tasks closed in quarantine
	// whose refund could not be settled.
	UnrefundedTasks collections.KeySet[types.DeadlineIndexKey]
}

var (
	sweepHoldKeyCodec   = collections.PairKeyCodec(collections.StringKey, collections.BytesKey)
	sweepHoldValueCodec = collcodec.KeyToValueCodec(collections.PairKeyCodec(collections.Uint64Key, collections.Uint64Key))
)

// DecodeSweepRowHold reads a raw row of the RowHolds store, for operators.
func DecodeSweepRowHold(key, value []byte) (index string, row []byte, attempts, retry uint64, err error) {
	key, ok := bytes.CutPrefix(key, types.SweepRowHoldsKey)
	if !ok {
		return "", nil, 0, 0, errors.New("not a sweep row hold")
	}
	_, id, err := sweepHoldKeyCodec.Decode(key)
	if err != nil {
		return "", nil, 0, 0, err
	}
	hold, err := sweepHoldValueCodec.Decode(value)
	if err != nil {
		return "", nil, 0, 0, err
	}
	return id.K1(), id.K2(), hold.K1(), hold.K2(), nil
}

// DecodeSweepFailureCount reads a raw row of the FailureCounts store.
func DecodeSweepFailureCount(key, value []byte) (name string, failures, last uint64, err error) {
	raw, ok := bytes.CutPrefix(key, types.SweepFailureCountsKey)
	if !ok {
		return "", 0, 0, errors.New("not a sweep failure count")
	}
	count, err := sweepHoldValueCodec.Decode(value)
	if err != nil {
		return "", 0, 0, err
	}
	return string(raw), count.K1(), count.K2(), nil
}

func newSweepIsolationStores(sb *collections.SchemaBuilder) sweepIsolationStores {
	return sweepIsolationStores{
		RowHolds: collections.NewMap(sb, types.SweepRowHoldsKey, "sweep_row_holds",
			sweepHoldKeyCodec, sweepHoldValueCodec),
		FailureCounts: collections.NewMap(sb, types.SweepFailureCountsKey, "sweep_failure_counts", collections.StringKey, sweepHoldValueCodec),
		ScanCursors:   collections.NewMap(sb, types.SweepScanCursorsKey, "sweep_scan_cursors", collections.StringKey, collections.BytesValue),
		FailedRetries: collections.NewMap(sb, types.SweepFailedRetriesKey, "sweep_failed_retries", collections.StringKey, sweepHoldValueCodec),
		UnrefundedTasks: collections.NewKeySet(sb, types.UnrefundedTasksKey, "unrefunded_tasks",
			collections.PairKeyCodec(collections.Uint64Key, collections.BytesKey)),
	}
}

// sweepRowRef names one index row.
type sweepRowRef struct {
	index string
	key   []byte
	// attempts is how often the row failed before.
	attempts uint64
}

func (r sweepRowRef) holdKey() sweepRowHoldKey { return collections.Join(r.index, r.key) }

func encodeSweepKey[K, V any](index collections.Map[K, V], key K) ([]byte, error) {
	keyCodec := index.KeyCodec()
	raw := make([]byte, keyCodec.Size(key))
	_, err := keyCodec.Encode(raw, key)
	return raw, err
}

// sweepRow returns the reference of an index row and whether it is held at height.
func sweepRow[K, V any](ctx context.Context, k Keeper, index collections.Map[K, V], key K, height uint64) (ref sweepRowRef, held bool, err error) {
	raw, err := encodeSweepKey(index, key)
	if err != nil {
		return sweepRowRef{}, false, err
	}
	ref = sweepRowRef{index: index.GetName(), key: raw}
	hold, err := k.Sweep.RowHolds.Get(ctx, ref.holdKey())
	if errIsNotFound(err) {
		return ref, false, nil
	}
	if err != nil {
		return sweepRowRef{}, false, err
	}
	ref.attempts = hold.K1()
	if hold.K2() > height {
		return ref, true, nil
	}
	failed, err := k.failedRetries(ctx, ref.index, height)
	return ref, failed >= maxFailedRetriesPerBlock, err
}

func (k Keeper) failedRetries(ctx context.Context, index string, height uint64) (uint64, error) {
	failed, err := k.Sweep.FailedRetries.Get(ctx, index)
	if errIsNotFound(err) || err == nil && failed.K1() != height {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return failed.K2(), nil
}

type dueSweepRow[K any] struct {
	key K
	ref sweepRowRef
}

// dueSweepRows returns, in key order, at most limit rows behind `after` that are
// not held. It ends at the first key that is not due.
func dueSweepRows[K, V any](ctx context.Context, k Keeper, index collections.Map[K, V], after *K, due func(K) bool, height uint64, limit int) ([]dueSweepRow[K], error) {
	name := index.GetName()
	cursor, err := k.Sweep.ScanCursors.Get(ctx, name)
	if err != nil && !errIsNotFound(err) {
		return nil, err
	}
	resumed := err == nil
	if resumed && after != nil {
		raw, err := encodeSweepKey(index, *after)
		if err != nil {
			return nil, err
		}
		resumed = bytes.Compare(raw, cursor) < 0
	}
	if resumed {
		_, key, err := index.KeyCodec().Decode(cursor)
		if err != nil {
			return nil, err
		}
		after = &key
	}
	rows := new(collections.Range[K])
	if after != nil {
		rows = rows.StartExclusive(*after)
	}
	iter, err := index.Iterate(ctx, rows)
	if err != nil {
		return nil, err
	}
	defer iter.Close()
	var found []dueSweepRow[K]
	for held := 0; iter.Valid() && len(found) < limit; iter.Next() {
		key, err := iter.Key()
		if err != nil {
			return nil, err
		}
		if !due(key) {
			break
		}
		ref, isHeld, err := sweepRow(ctx, k, index, key, height)
		if err != nil {
			return nil, err
		}
		if !isHeld {
			found = append(found, dueSweepRow[K]{key, ref})
			continue
		}
		if held++; held < maxHeldRowsScanned {
			continue
		}
		if len(found) != 0 {
			return found, nil
		}
		if err := k.Sweep.ScanCursors.Set(ctx, name, ref.key); err != nil {
			return nil, err
		}
		return nil, k.reportSweepScanLimit(ctx, name, height)
	}
	if len(found) < limit && resumed {
		// The end of the due rows: the next lookup starts from the front.
		return found, k.Sweep.ScanCursors.Remove(ctx, name)
	}
	return found, nil
}

// nextSweepRow returns the first row behind `after` that is due at height and
// not held. due reads the height of a key.
func nextSweepRow[K any](ctx context.Context, k Keeper, set collections.KeySet[K], after *K, due func(K) uint64, height uint64) (key K, ref sweepRowRef, found bool, err error) {
	rows, err := dueSweepRows(ctx, k, collections.Map[K, collections.NoValue](set), after, dueBy(due, height), height, 1)
	if err != nil || len(rows) == 0 {
		return key, sweepRowRef{}, false, err
	}
	return rows[0].key, rows[0].ref, true, nil
}

func dueBy[K any](due func(K) uint64, height uint64) func(K) bool {
	return func(key K) bool { return due(key) <= height }
}

// sweepDueRows runs each due row of a V1 deadline index on its own, at most limit
// of them. A row that fails is handed to putOff, which moves it to a later
// height or takes it out of the index. Without putOff, or when putOff fails as
// well because the row's record cannot be read, the row is held.
func sweepDueRows[K any](ctx context.Context, k Keeper, set collections.KeySet[K], due func(K) bool, height uint64, limit int,
	run func(context.Context, K) error, putOff func(context.Context, K, error) error,
) error {
	index := collections.Map[K, collections.NoValue](set)
	rows, err := dueSweepRows(ctx, k, index, nil, due, height, limit)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if err := runSweepRow(ctx, k, row, height, run, putOff); err != nil {
			return err
		}
	}
	return nil
}

// runSweepRow runs one due row, see sweepDueRows.
func runSweepRow[K any](ctx context.Context, k Keeper, row dueSweepRow[K], height uint64,
	run func(context.Context, K) error, putOff func(context.Context, K, error) error,
) error {
	cause := blockstep.Run(ctx, func(ctx context.Context) error { return run(ctx, row.key) })
	if cause != nil && putOff != nil {
		if err := blockstep.Run(ctx, func(ctx context.Context) error { return putOff(ctx, row.key, cause) }); err == nil {
			if err := k.reportSweepRow(ctx, row.ref.index, hex.EncodeToString(row.ref.key), 0, height, 0, cause); err != nil {
				return err
			}
			cause = nil
		}
	}
	if cause != nil {
		if err := k.holdSweepRow(ctx, row.ref, height, cause); err != nil {
			return err
		}
	} else if row.ref.attempts != 0 {
		if err := k.Sweep.RowHolds.Remove(ctx, row.ref.holdKey()); err != nil {
			return err
		}
	}
	return nil
}

// sweepIndexHead is the head lookup of a queue whose processor takes the first
// due row that is not held.
type sweepIndexHead[K any] struct {
	k   Keeper
	set collections.KeySet[K]
	due func(K) uint64
	id  func(K) []byte
	ref sweepRowRef
}

func (h *sweepIndexHead[K]) head(ctx context.Context, height uint64) (deadlineQueueHead, bool, error) {
	key, ref, found, err := nextSweepRow(ctx, h.k, h.set, nil, h.due, height)
	if err != nil || !found {
		return deadlineQueueHead{}, false, err
	}
	h.ref = ref
	return deadlineQueueHead{deadline: h.due(key), primaryID: h.id(key)}, true, nil
}

func (h *sweepIndexHead[K]) row() sweepRowRef { return h.ref }

func pairHeight[B any](key collections.Pair[uint64, B]) uint64 { return key.K1() }

func tripleHeight[B, C any](key collections.Triple[uint64, B, C]) uint64 { return key.K1() }

func pairSweepHead(k Keeper, set collections.KeySet[collections.Pair[uint64, []byte]]) *sweepIndexHead[collections.Pair[uint64, []byte]] {
	return &sweepIndexHead[collections.Pair[uint64, []byte]]{
		k: k, set: set, due: pairHeight[[]byte],
		id: func(key collections.Pair[uint64, []byte]) []byte { return key.K2() },
	}
}

func tripleSweepHead[C any](k Keeper, set collections.KeySet[collections.Triple[uint64, []byte, C]]) *sweepIndexHead[collections.Triple[uint64, []byte, C]] {
	return &sweepIndexHead[collections.Triple[uint64, []byte, C]]{
		k: k, set: set, due: tripleHeight[[]byte, C],
		id: func(key collections.Triple[uint64, []byte, C]) []byte { return key.K2() },
	}
}

func keySetName[K any](set collections.KeySet[K]) string {
	return collections.Map[K, collections.NoValue](set).GetName()
}

// isCleanupIndex tells whether the rows of an index only remove old records. No
// money and no penalty waits for them.
func (k Keeper) isCleanupIndex(name string) bool {
	switch name {
	case keySetName(k.ParamsHistoryPruneIndex), keySetName(k.TaskFailureClassWindowPruneIndex),
		keySetName(k.TaskTerminalSummaryPruneIndex), keySetName(k.SessionHistoryPruneIndex),
		keySetName(k.SessionTerminalSummaryPruneIndex), keySetName(k.DispatchRecordPrune),
		keySetName(k.DispatchClaimPrune), keySetName(k.DispatchChallengePrune),
		keySetName(k.DispatchWinnerIneligiblePrune), keySetName(k.TakeoverEntryReceiptPrune),
		keySetName(k.DispatchRoundAcceptorPrune), keySetName(k.V1C2.BatchPruneDue),
		keySetName(k.V1C2.PenaltyPruneDue), keySetName(k.V1C2.FaultLedgerPruneDue),
		keySetName(k.V1C2.ProbeRootPruneDue), keySetName(k.V1C5.ProbeRootHoldDue):
		return true
	}
	return false
}

// holdSweepRow records a failed attempt and when the row is tried again.
func (k Keeper) holdSweepRow(ctx context.Context, ref sweepRowRef, height uint64, cause error) error {
	attempts := ref.attempts + 1
	retry := uint64(math.MaxUint64)
	if attempts < maxCleanupAttempts || !k.isCleanupIndex(ref.index) {
		var overflow bool
		if retry, overflow = checkedAddUint64(height, deadlineSweepFailureRetryBlocksV1<<min(ref.attempts, maxSweepBackoffDoublings)); overflow {
			return errorsmod.Wrap(types.ErrInvariantBroken, "sweep row retry height overflow")
		}
	}
	if ref.attempts != 0 {
		failed, err := k.failedRetries(ctx, ref.index, height)
		if err != nil {
			return err
		}
		if err := k.Sweep.FailedRetries.Set(ctx, ref.index, collections.Join(height, failed+1)); err != nil {
			return err
		}
	}
	if err := k.Sweep.RowHolds.Set(ctx, ref.holdKey(), collections.Join(attempts, retry)); err != nil {
		return err
	}
	return k.reportSweepRow(ctx, ref.index, hex.EncodeToString(ref.key), attempts, height, retry, cause)
}

// reportSweepRow counts, logs and announces a row that failed and was put off.
// attempts is 0 for an index that moves the row and does not count its attempts;
// retry is 0 for a row whose own queue decides when it comes back.
func (k Keeper) reportSweepRow(ctx context.Context, index, key string, attempts, height, retry uint64, cause error) error {
	failures, _, err := k.countSweepFailure(ctx, index, height)
	if err != nil {
		return err
	}
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	sdkCtx.Logger().Error("a due row failed and was put off so that the block can proceed",
		"index", index, "key", key, "attempts", attempts, "height", height, "retry_height", retry,
		"stopped", retry == math.MaxUint64, "index_failures", failures, "error", cause.Error())
	sdkCtx.EventManager().EmitEvent(sdk.NewEvent(EventTypeSweepRowHeld,
		sdk.NewAttribute("index", index),
		sdk.NewAttribute("key", key),
		sdk.NewAttribute("attempts", strconv.FormatUint(attempts, 10)),
		sdk.NewAttribute("height", strconv.FormatUint(height, 10)),
		sdk.NewAttribute("retry_height", strconv.FormatUint(retry, 10)),
		sdk.NewAttribute("stopped", strconv.FormatBool(retry == math.MaxUint64)),
		sdk.NewAttribute("index_failures", strconv.FormatUint(failures, 10)),
		sdk.NewAttribute("error", cause.Error()),
	))
	return nil
}

// countSweepFailure returns the failures of name so far and whether the one at
// height does not follow one in the block before.
func (k Keeper) countSweepFailure(ctx context.Context, name string, height uint64) (failures uint64, first bool, err error) {
	previous, err := k.Sweep.FailureCounts.Get(ctx, name)
	if errIsNotFound(err) {
		previous, err = collections.Join(uint64(0), uint64(0)), nil
	}
	if err != nil {
		return 0, false, err
	}
	failures = previous.K1() + 1
	return failures, previous.K1() == 0 || previous.K2()+1 < height,
		k.Sweep.FailureCounts.Set(ctx, name, collections.Join(failures, height))
}

// reportSweepScanLimit announces that an index has more held rows than one lookup
// passes over: the first time, and then once in sweepStepReportInterval.
func (k Keeper) reportSweepScanLimit(ctx context.Context, index string, height uint64) error {
	stops, _, err := k.countSweepFailure(ctx, "held_scan_"+index, height)
	if err != nil || stops%sweepStepReportInterval != 1 {
		return err
	}
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	sdkCtx.Logger().Error("an index has many held rows; its queue is slowed down", "index", index, "height", height, "stops", stops)
	sdkCtx.EventManager().EmitEvent(sdk.NewEvent(EventTypeSweepScanLimit,
		sdk.NewAttribute("index", index),
		sdk.NewAttribute("height", strconv.FormatUint(height, 10)),
		sdk.NewAttribute("stops", strconv.FormatUint(stops, 10)),
	))
	return nil
}

// reportSweepStep counts a failure that belongs to no single row.
func (k Keeper) reportSweepStep(ctx context.Context, step string, height uint64, cause error) error {
	failures, first, err := k.countSweepFailure(ctx, step, height)
	if err != nil || (!first && failures%sweepStepReportInterval != 0) {
		return err
	}
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	sdkCtx.Logger().Error("a block step failed and was skipped for this block",
		"step", step, "height", height, "step_failures", failures, "error", cause.Error())
	sdkCtx.EventManager().EmitEvent(sdk.NewEvent(EventTypeSweepStepFailed,
		sdk.NewAttribute("step", step),
		sdk.NewAttribute("height", strconv.FormatUint(height, 10)),
		sdk.NewAttribute("step_failures", strconv.FormatUint(failures, 10)),
		sdk.NewAttribute("error", cause.Error()),
	))
	return nil
}

// runSweepStep runs step on its own and skips it when it fails.
func (k Keeper) runSweepStep(ctx context.Context, name string, height uint64, step func(context.Context) error) error {
	if err := blockstep.Run(ctx, step); err != nil {
		return k.reportSweepStep(ctx, name, height, err)
	}
	return nil
}

// ReleaseSweepRowHolds makes every held row due again. The upgrade that fixes the
// cause of a hold calls it.
func (k Keeper) ReleaseSweepRowHolds(ctx context.Context) error {
	return k.Sweep.RowHolds.Clear(ctx, nil)
}

var endBlockQueueNames = map[endBlockQueuePriority]string{
	endBlockPriorityVerifierWindowBuild:         "verifier_window_build",
	endBlockPriorityVerifierHandraiseClose:      "verifier_handraise_close",
	endBlockPriorityVerifierSelectionRandomness: "verifier_selection_randomness",
	endBlockPriorityAnchorSampling:              "anchor_sampling",
	endBlockPriorityWorkerBatchClose:            "worker_batch_close",
	endBlockPriorityWorkerBatchQueue:            "worker_batch_queue",
	endBlockPriorityDispatchClaim:               "dispatch_claim",
	endBlockPriorityDispatchChallenge:           "dispatch_challenge",
	endBlockPriorityDispatchPrune:               "dispatch_record_prune",
	endBlockPriorityDispatchPrune + 1:           "dispatch_claim_prune",
	endBlockPriorityDispatchPrune + 2:           "dispatch_challenge_prune",
	endBlockPriorityDispatchPrune + 3:           "dispatch_winner_prune",
	endBlockPriorityDispatchPrune + 4:           "dispatch_takeover_prune",
	endBlockPriorityDispatchPrune + 5:           "dispatch_round_acceptor_prune",
	endBlockPrioritySessionWithdraw:             "session_withdraw",
	endBlockPrioritySessionKeyChange:            "session_key_change",
	endBlockPriorityOrderCancel:                 "order_cancel",
	endBlockPriorityTakeoverActivation:          "takeover_activation",
	endBlockPriorityParamsHistoryPrune:          "params_history_prune",
	endBlockPriorityTaskFailurePrune:            "task_failure_prune",
	endBlockPriorityTaskSummaryPrune:            "task_summary_prune",
	endBlockPrioritySessionHistoryPrune:         "session_history_prune",
	endBlockPrioritySessionSummaryPrune:         "session_summary_prune",
}

// endBlockQueueName is the step name of a queue in counters and events.
func endBlockQueueName(priority endBlockQueuePriority) string {
	if name, ok := endBlockQueueNames[priority]; ok {
		return "queue_" + name
	}
	for kind := range types.DeadlineKindV1_name {
		if p, err := DeadlineKindPriority(types.DeadlineKindV1(kind)); err == nil && endBlockQueuePriority(p) == priority {
			return "queue_deadline_" + strconv.FormatInt(int64(kind), 10)
		}
	}
	return "queue_" + strconv.FormatUint(uint64(priority), 10)
}
