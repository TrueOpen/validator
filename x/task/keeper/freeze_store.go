package keeper

import (
	"cosmossdk.io/collections"
	"github.com/cosmos/cosmos-sdk/codec"

	"github.com/TrueOpen/node/x/task/types"
)

// freezeStores are the stores of freeze_rule 1. All of them are empty while it is 0.
type freezeStores struct {
	// Clock is the clock freezes are measured with; NextID and NextPay are the next
	// freeze_id and place in the payment queue.
	Clock   collections.Item[types.FreezeClockState]
	NextID  collections.Item[uint64]
	NextPay collections.Item[uint64]
	// Row is the freeze of a Worker, Carry what is remembered of its earlier ones.
	Row   collections.Map[types.AddrKey, types.WorkerFreezeState]
	Carry collections.Map[types.AddrKey, types.WorkerFreezeCarryState]
	// Wake is (run_ms, Worker) of the next look at a freeze and WakeAt the run_ms by
	// Worker. Both are derived.
	Wake    collections.KeySet[collections.Pair[uint64, types.AddrKey]]
	WakeAt  collections.Map[types.AddrKey, uint64]
	Watched collections.Map[types.AddrKey, types.WorkerWatchedOrdersState]
	// PayQueue is a Worker with something to be paid; PayOrder, (sequence, Worker), is
	// derived from it. PayRetry is the height of the next try of a Worker whose payment
	// failed; it is not in the queue meanwhile. PayRetryDue is derived from that.
	PayQueue    collections.Map[types.AddrKey, types.WorkerPayQueueState]
	PayOrder    collections.KeySet[collections.Pair[uint64, types.AddrKey]]
	PayRetry    collections.Map[types.AddrKey, uint64]
	PayRetryDue collections.KeySet[collections.Pair[uint64, types.AddrKey]]
	// HeldPay is the pay of a settled order that is in no batch. HeldPayByWorker lists
	// the ones that are not final.
	HeldPay         collections.Map[types.TaskKey, types.HeldOrderPayState]
	HeldPayByWorker collections.KeySet[collections.Pair[types.AddrKey, types.Hash32Key]]
	// Derived from the batches, their members and HeldPay: the orders paid on their
	// own, the batches with money that is not at its end, and the batches ready to be
	// paid.
	LateDue     collections.KeySet[collections.Pair[types.AddrKey, types.Hash32Key]]
	FundsBatch  collections.KeySet[collections.Pair[types.AddrKey, uint64]]
	QueuedBatch collections.KeySet[collections.Pair[types.AddrKey, uint64]]
	// RefundOwed is a refund that could not be paid out yet; RefundOwedDue,
	// (next_attempt_height, order), is derived from it.
	RefundOwed    collections.Map[types.TaskKey, types.RefundOwedState]
	RefundOwedDue collections.KeySet[types.DeadlineIndexKey]
	// RecheckWaiting is (order, recheck, position) of a hold whose order another
	// recheck audits. Derived from the holds: one that is missing is entered again when
	// its recheck closes.
	RecheckWaiting collections.KeySet[collections.Triple[types.Hash32Key, types.Hash32Key, uint32]]
	// RecheckCloseAt is the position a closing recheck goes on from. Not exported: the
	// recheck begins again, which changes nothing.
	RecheckCloseAt collections.Map[types.Hash32Key, uint32]

	// Derived. Released is (Worker, order) of the orders that only a penalty holds; PayAge
	// is (Worker, created, order) of the HeldPay rows that a freeze can still sort;
	// Detached is (Worker, period, order) of the members that left the count of their
	// batch and are open (detachOpenOrder).
	Released collections.KeySet[collections.Pair[types.AddrKey, types.Hash32Key]]
	PayAge   collections.KeySet[collections.Triple[types.AddrKey, uint64, types.Hash32Key]]
	Detached collections.KeySet[collections.Triple[types.AddrKey, uint64, types.Hash32Key]]
	// SweepWork lists the Workers whose orders the sweeps can handle now (derived), and
	// LastSwept is the one they handled last.
	SweepWork collections.KeySet[types.AddrKey]
	LastSwept collections.Item[[]byte]
	// SortFailed is (Worker, sweep, order) of the orders that could not be sorted. The
	// freeze does not end before they are. Not exported: the sweep begins again.
	SortFailed collections.KeySet[collections.Triple[types.AddrKey, uint32, types.Hash32Key]]

	// The review cases (review_case.go). ReviewOrder is by (case, order).
	NextCase    collections.Item[uint64]
	Review      collections.Map[uint64, types.SettlementReviewCaseState]
	ReviewOrder collections.Map[collections.Pair[uint64, types.Hash32Key], types.SettlementReviewOrderState]
	// Derived: the cases of a Worker, those that are not closed, the next point in time
	// of a case, (run_ms, case), and (Worker, case, order) of the decisions that can be
	// carried out. ReviewFailed lists those that failed; they are tried again.
	WorkerReview collections.KeySet[collections.Pair[types.AddrKey, uint64]]
	OpenReview   collections.KeySet[collections.Pair[types.AddrKey, uint64]]
	ReviewWake   collections.KeySet[collections.Pair[uint64, uint64]]
	ReviewWakeAt collections.Map[uint64, uint64]
	ReviewDue    collections.KeySet[collections.Triple[types.AddrKey, uint64, types.Hash32Key]]
	ReviewFailed collections.KeySet[collections.Triple[types.AddrKey, uint64, types.Hash32Key]]

	// Forfeit is the penalty of a Worker that is executed now, and ForfeitedThrough what the
	// executed ones cover, for good (forfeit.go).
	Forfeit          collections.Map[types.AddrKey, types.WorkerForfeitState]
	ForfeitedThrough collections.Map[types.AddrKey, types.WorkerForfeitedThroughState]
}

func newFreezeStores(sb *collections.SchemaBuilder, cdc codec.Codec) freezeStores {
	workerTask := collections.PairKeyCodec(types.AddrKeyCodec, types.Hash32KeyCodec)
	workerPeriod := collections.PairKeyCodec(types.AddrKeyCodec, collections.Uint64Key)
	numberWorker := collections.PairKeyCodec(collections.Uint64Key, types.AddrKeyCodec)
	workerNumberTask := collections.TripleKeyCodec(types.AddrKeyCodec, collections.Uint64Key, types.Hash32KeyCodec)
	return freezeStores{
		Clock:           collections.NewItem(sb, types.FreezeClockKey, "freeze_clock", codec.CollValue[types.FreezeClockState](cdc)),
		NextID:          collections.NewItem(sb, types.FreezeNextIDKey, "freeze_next_id", collections.Uint64Value),
		NextPay:         collections.NewItem(sb, types.FreezeNextPayKey, "freeze_next_pay", collections.Uint64Value),
		Row:             collections.NewMap(sb, types.FreezeRowKey, "freeze_row", types.AddrKeyCodec, codec.CollValue[types.WorkerFreezeState](cdc)),
		Carry:           collections.NewMap(sb, types.FreezeCarryKey, "freeze_carry", types.AddrKeyCodec, codec.CollValue[types.WorkerFreezeCarryState](cdc)),
		Wake:            collections.NewKeySet(sb, types.FreezeWakeKey, "freeze_wake", numberWorker),
		WakeAt:          collections.NewMap(sb, types.FreezeWakeAtKey, "freeze_wake_at", types.AddrKeyCodec, collections.Uint64Value),
		Watched:         collections.NewMap(sb, types.FreezeWatchedKey, "freeze_watched", types.AddrKeyCodec, codec.CollValue[types.WorkerWatchedOrdersState](cdc)),
		PayQueue:        collections.NewMap(sb, types.FreezePayQueueKey, "freeze_pay_queue", types.AddrKeyCodec, codec.CollValue[types.WorkerPayQueueState](cdc)),
		PayOrder:        collections.NewKeySet(sb, types.FreezePayOrderKey, "freeze_pay_order", numberWorker),
		PayRetry:        collections.NewMap(sb, types.FreezePayRetryKey, "freeze_pay_retry", types.AddrKeyCodec, collections.Uint64Value),
		PayRetryDue:     collections.NewKeySet(sb, types.FreezePayRetryDueKey, "freeze_pay_retry_due", numberWorker),
		HeldPay:         collections.NewMap(sb, types.FreezeHeldPayKey, "freeze_held_pay", types.Hash32KeyCodec, codec.CollValue[types.HeldOrderPayState](cdc)),
		HeldPayByWorker: collections.NewKeySet(sb, types.FreezeHeldPayByWorker, "freeze_held_pay_by_worker", workerTask),
		LateDue:         collections.NewKeySet(sb, types.FreezeLateDueKey, "freeze_late_due", workerTask),
		FundsBatch:      collections.NewKeySet(sb, types.FreezeFundsBatchKey, "freeze_funds_batch", workerPeriod),
		QueuedBatch:     collections.NewKeySet(sb, types.FreezeQueuedBatchKey, "freeze_queued_batch", workerPeriod),
		RefundOwed:      collections.NewMap(sb, types.FreezeRefundOwedKey, "freeze_refund_owed", types.Hash32KeyCodec, codec.CollValue[types.RefundOwedState](cdc)),
		RefundOwedDue: collections.NewKeySet(sb, types.FreezeRefundOwedDueKey, "freeze_refund_owed_due",
			collections.PairKeyCodec(collections.Uint64Key, types.Hash32KeyCodec)),
		RecheckWaiting: collections.NewKeySet(sb, types.FreezeRecheckWaitingKey, "freeze_recheck_waiting",
			collections.TripleKeyCodec(types.Hash32KeyCodec, types.Hash32KeyCodec, collections.Uint32Key)),
		RecheckCloseAt: collections.NewMap(sb, types.FreezeRecheckCloseAtKey, "freeze_recheck_close_at", types.Hash32KeyCodec, collections.Uint32Value),
		Released:       collections.NewKeySet(sb, types.FreezeReleasedKey, "freeze_released", workerTask),
		PayAge:         collections.NewKeySet(sb, types.FreezePayAgeKey, "freeze_pay_age", workerNumberTask),
		Detached:       collections.NewKeySet(sb, types.FreezeDetachedKey, "freeze_detached", workerNumberTask),
		SweepWork:      collections.NewKeySet(sb, types.FreezeSweepWorkKey, "freeze_sweep_work", types.AddrKeyCodec),
		LastSwept:      collections.NewItem(sb, types.FreezeLastSweptKey, "freeze_last_swept", collections.BytesValue),
		SortFailed: collections.NewKeySet(sb, types.FreezeSortFailedKey, "freeze_sort_failed",
			collections.TripleKeyCodec(types.AddrKeyCodec, collections.Uint32Key, types.Hash32KeyCodec)),
		NextCase: collections.NewItem(sb, types.ReviewNextCaseKey, "review_next_case", collections.Uint64Value),
		Review:   collections.NewMap(sb, types.ReviewCaseKey, "review_case", collections.Uint64Key, codec.CollValue[types.SettlementReviewCaseState](cdc)),
		ReviewOrder: collections.NewMap(sb, types.ReviewOrderKey, "review_order",
			collections.PairKeyCodec(collections.Uint64Key, types.Hash32KeyCodec), codec.CollValue[types.SettlementReviewOrderState](cdc)),
		WorkerReview: collections.NewKeySet(sb, types.ReviewWorkerCaseKey, "review_worker_case", workerPeriod),
		OpenReview:   collections.NewKeySet(sb, types.ReviewOpenCaseKey, "review_open_case", workerPeriod),
		ReviewWake:   collections.NewKeySet(sb, types.ReviewWakeKey, "review_wake", collections.PairKeyCodec(collections.Uint64Key, collections.Uint64Key)),
		ReviewWakeAt: collections.NewMap(sb, types.ReviewWakeAtKey, "review_wake_at", collections.Uint64Key, collections.Uint64Value),
		ReviewDue:    collections.NewKeySet(sb, types.ReviewDueKey, "review_due", workerNumberTask),
		ReviewFailed: collections.NewKeySet(sb, types.ReviewFailedKey, "review_failed", workerNumberTask),
		Forfeit:      collections.NewMap(sb, types.FreezeForfeitKey, "freeze_forfeit", types.AddrKeyCodec, codec.CollValue[types.WorkerForfeitState](cdc)),
		ForfeitedThrough: collections.NewMap(sb, types.FreezeForfeitedThroughKey, "freeze_forfeited_through", types.AddrKeyCodec,
			codec.CollValue[types.WorkerForfeitedThroughState](cdc)),
	}
}
