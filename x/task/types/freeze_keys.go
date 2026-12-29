package types

// Store prefixes of the pay freeze (v1_freeze.proto). Every store stays empty while
// freeze_rule is 0.
var (
	FreezeClockKey          = MustVersionedStorePrefix("freeze_clock", CurrentStoreSchemaVersion)
	FreezeNextIDKey         = MustVersionedStorePrefix("freeze_next_id", CurrentStoreSchemaVersion)
	FreezeNextPayKey        = MustVersionedStorePrefix("freeze_next_pay", CurrentStoreSchemaVersion)
	FreezeRowKey            = MustVersionedStorePrefix("freeze_row", CurrentStoreSchemaVersion)
	FreezeCarryKey          = MustVersionedStorePrefix("freeze_carry", CurrentStoreSchemaVersion)
	FreezeWakeKey           = MustVersionedStorePrefix("freeze_wake", CurrentStoreSchemaVersion)
	FreezeWakeAtKey         = MustVersionedStorePrefix("freeze_wake_at", CurrentStoreSchemaVersion)
	FreezeWatchedKey        = MustVersionedStorePrefix("freeze_watched", CurrentStoreSchemaVersion)
	FreezePayQueueKey       = MustVersionedStorePrefix("freeze_pay_queue", CurrentStoreSchemaVersion)
	FreezePayOrderKey       = MustVersionedStorePrefix("freeze_pay_order", CurrentStoreSchemaVersion)
	FreezePayRetryKey       = MustVersionedStorePrefix("freeze_pay_retry", CurrentStoreSchemaVersion)
	FreezePayRetryDueKey    = MustVersionedStorePrefix("freeze_pay_retry_due", CurrentStoreSchemaVersion)
	FreezeHeldPayKey        = MustVersionedStorePrefix("freeze_held_pay", CurrentStoreSchemaVersion)
	FreezeHeldPayByWorker   = MustVersionedStorePrefix("freeze_held_pay_by_worker", CurrentStoreSchemaVersion)
	FreezeLateDueKey        = MustVersionedStorePrefix("freeze_late_due", CurrentStoreSchemaVersion)
	FreezeFundsBatchKey     = MustVersionedStorePrefix("freeze_funds_batch", CurrentStoreSchemaVersion)
	FreezeQueuedBatchKey    = MustVersionedStorePrefix("freeze_queued_batch", CurrentStoreSchemaVersion)
	FreezeRefundOwedKey     = MustVersionedStorePrefix("freeze_refund_owed", CurrentStoreSchemaVersion)
	FreezeRefundOwedDueKey  = MustVersionedStorePrefix("freeze_refund_owed_due", CurrentStoreSchemaVersion)
	FreezeRecheckWaitingKey = MustVersionedStorePrefix("freeze_recheck_waiting", CurrentStoreSchemaVersion)
	FreezeRecheckCloseAtKey = MustVersionedStorePrefix("freeze_recheck_close_at", CurrentStoreSchemaVersion)
)
