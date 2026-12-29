package types

// Store prefixes of the rechecks of unpaid orders and the forced audits
// (v1_recheck.proto). Every store stays empty while no order froze parameters
// that set recheck_unpaid_orders or must_audit_orders.
var (
	V1RCTriggerKey       = MustVersionedStorePrefix("v1_recheck_trigger", CurrentStoreSchemaVersion)
	V1RCSelectQueueKey   = MustVersionedStorePrefix("v1_recheck_select_queue", CurrentStoreSchemaVersion)
	V1RCCloseQueueKey    = MustVersionedStorePrefix("v1_recheck_close_queue", CurrentStoreSchemaVersion)
	V1RCWorkerTriggerKey = MustVersionedStorePrefix("v1_recheck_worker_trigger", CurrentStoreSchemaVersion)
	V1RCHoldKey          = MustVersionedStorePrefix("v1_recheck_hold", CurrentStoreSchemaVersion)
	V1RCOrderKey         = MustVersionedStorePrefix("v1_recheck_order", CurrentStoreSchemaVersion)
	V1RCOrderSeqKey      = MustVersionedStorePrefix("v1_recheck_order_seq", CurrentStoreSchemaVersion)
	V1RCOrderDueKey      = MustVersionedStorePrefix("v1_recheck_order_due", CurrentStoreSchemaVersion)
	V1RCPlaceQueueKey    = MustVersionedStorePrefix("v1_recheck_place_queue", CurrentStoreSchemaVersion)
	V1RCPlacesKey        = MustVersionedStorePrefix("v1_recheck_places", CurrentStoreSchemaVersion)
	V1RCReleaseWaitKey   = MustVersionedStorePrefix("v1_recheck_release_wait", CurrentStoreSchemaVersion)
	V1RCReleaseCheckKey  = MustVersionedStorePrefix("v1_recheck_release_check", CurrentStoreSchemaVersion)
	V1RCMustAuditKey     = MustVersionedStorePrefix("v1_worker_must_audit", CurrentStoreSchemaVersion)
)
