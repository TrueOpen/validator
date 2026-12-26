package keeper

import (
	"context"
	"encoding/hex"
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
// over it until retry_height. After maxSweepRowAttempts it is not tried again
// until ReleaseSweepRowHolds. A failure that belongs to no row skips its queue
// for the block. Every failure is counted and has an event.

const (
	maxSweepRowAttempts = 5
	// maxHeldRowsScanned bounds how many held rows one lookup passes over.
	maxHeldRowsScanned = 1000
	// A step that fails in every block is reported in the first of them and then
	// once in this many.
	sweepStepReportInterval = 600

	EventTypeSweepRowHeld    = "task_sweep_row_held"
	EventTypeSweepStepFailed = "task_sweep_step_failed"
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
	// UnrefundedTasks is (close height, task) of the tasks closed in quarantine
	// whose refund could not be settled.
	UnrefundedTasks collections.KeySet[types.DeadlineIndexKey]
}

func newSweepIsolationStores(sb *collections.SchemaBuilder) sweepIsolationStores {
	pair := collcodec.KeyToValueCodec(collections.PairKeyCodec(collections.Uint64Key, collections.Uint64Key))
	return sweepIsolationStores{
		RowHolds: collections.NewMap(sb, types.SweepRowHoldsKey, "sweep_row_holds",
			collections.PairKeyCodec(collections.StringKey, collections.BytesKey), pair),
		FailureCounts: collections.NewMap(sb, types.SweepFailureCountsKey, "sweep_failure_counts", collections.StringKey, pair),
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

// sweepRow returns the reference of an index row and whether it is held at height.
func sweepRow[K any](ctx context.Context, k Keeper, set collections.KeySet[K], key K, height uint64) (ref sweepRowRef, held bool, err error) {
	keyCodec := set.KeyCodec()
	raw := make([]byte, keyCodec.Size(key))
	if _, err := keyCodec.Encode(raw, key); err != nil {
		return sweepRowRef{}, false, err
	}
	ref = sweepRowRef{index: collections.Map[K, collections.NoValue](set).GetName(), key: raw}
	hold, err := k.Sweep.RowHolds.Get(ctx, ref.holdKey())
	if errIsNotFound(err) {
		return ref, false, nil
	}
	if err != nil {
		return sweepRowRef{}, false, err
	}
	ref.attempts = hold.K1()
	return ref, hold.K2() > height, nil
}

// nextSweepRow returns the first row after `after` that is due at height and not
// held. due reads the height of a key.
func nextSweepRow[K any](ctx context.Context, k Keeper, set collections.KeySet[K], after *K, due func(K) uint64, height uint64) (key K, ref sweepRowRef, found bool, err error) {
	rows := new(collections.Range[K])
	if after != nil {
		rows = rows.StartExclusive(*after)
	}
	var none K
	iter, err := set.Iterate(ctx, rows)
	if err != nil {
		return none, sweepRowRef{}, false, err
	}
	defer iter.Close()
	for scanned := 0; iter.Valid() && scanned <= maxHeldRowsScanned; iter.Next() {
		key, err := iter.Key()
		if err != nil || due(key) > height {
			return none, sweepRowRef{}, false, err
		}
		ref, held, err := sweepRow(ctx, k, set, key, height)
		if err != nil {
			return none, sweepRowRef{}, false, err
		}
		if !held {
			return key, ref, true, nil
		}
		scanned++
	}
	return none, sweepRowRef{}, false, nil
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

// holdSweepRow records a failed attempt. The wait doubles with every attempt and
// the last one ends the retries.
func (k Keeper) holdSweepRow(ctx context.Context, ref sweepRowRef, height uint64, cause error) error {
	attempts := ref.attempts + 1
	retry := uint64(math.MaxUint64)
	if attempts < maxSweepRowAttempts {
		var overflow bool
		if retry, overflow = checkedAddUint64(height, deadlineSweepFailureRetryBlocksV1<<(attempts-1)); overflow {
			return errorsmod.Wrap(types.ErrInvariantBroken, "sweep row retry height overflow")
		}
	}
	if err := k.Sweep.RowHolds.Set(ctx, ref.holdKey(), collections.Join(attempts, retry)); err != nil {
		return err
	}
	return k.reportSweepRow(ctx, ref.index, hex.EncodeToString(ref.key), attempts, height, retry, cause)
}

// reportSweepRow counts, logs and announces a row that failed and was put off.
// attempts is 0 for an index that moves the row and does not count its attempts.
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
