package types

import (
	"cosmossdk.io/errors"
)

// Fee rule 5 store prefixes. Every store below stays empty on a chain whose fee
// rule is not 5.
var (
	EconDispatchBasisKey     = MustVersionedStorePrefix("econ_dispatch_basis", CurrentStoreSchemaVersion)
	EconRenewalGroupKey      = MustVersionedStorePrefix("econ_renewal_group", CurrentStoreSchemaVersion)
	EconRenewalsKey          = MustVersionedStorePrefix("econ_renewals", CurrentStoreSchemaVersion)
	EconImmediatePaidKey     = MustVersionedStorePrefix("econ_immediate_paid", CurrentStoreSchemaVersion)
	EconGatewayOpenOrderKey  = MustVersionedStorePrefix("econ_gateway_open_order", CurrentStoreSchemaVersion)
	EconOpenOrderGatewayKey  = MustVersionedStorePrefix("econ_open_order_gateway", CurrentStoreSchemaVersion)
	EconUnbookedCashKey      = MustVersionedStorePrefix("econ_unbooked_cash", CurrentStoreSchemaVersion)
	EconPendingRevocationKey = MustVersionedStorePrefix("econ_pending_revocation", CurrentStoreSchemaVersion)
	EconBarredOrderKey       = MustVersionedStorePrefix("econ_barred_order", CurrentStoreSchemaVersion)
	EconForfeitDayKey        = MustVersionedStorePrefix("econ_forfeit_day", CurrentStoreSchemaVersion)
	EconUnreportedOrderKey   = MustVersionedStorePrefix("econ_unreported_order", CurrentStoreSchemaVersion)
	EconUnreportedDueKey     = MustVersionedStorePrefix("econ_unreported_due", CurrentStoreSchemaVersion)

	// Penalty rules; see keeper/penalty_store.go.
	PenaltyDayStartKey        = MustVersionedStorePrefix("penalty_day_start", CurrentStoreSchemaVersion)
	PenaltyInferTimeoutKey    = MustVersionedStorePrefix("penalty_infer_timeout", CurrentStoreSchemaVersion)
	PenaltyInferPauseDueKey   = MustVersionedStorePrefix("penalty_infer_pause_due", CurrentStoreSchemaVersion)
	PenaltyWaitDueKey         = MustVersionedStorePrefix("penalty_wait_due", CurrentStoreSchemaVersion)
	PenaltyVerifierWaitDueKey = MustVersionedStorePrefix("penalty_verifier_wait_due", CurrentStoreSchemaVersion)
	PenaltyExpiredHoldsKey    = MustVersionedStorePrefix("penalty_expired_holds", CurrentStoreSchemaVersion)
	PenaltyMaterialPauseKey   = MustVersionedStorePrefix("penalty_material_pause", CurrentStoreSchemaVersion)
	PenaltyMaterialPauseDue   = MustVersionedStorePrefix("penalty_material_pause_due", CurrentStoreSchemaVersion)

	PenaltyFaultPauseKey       = MustVersionedStorePrefix("penalty_fault_pause", CurrentStoreSchemaVersion)
	PenaltyFaultPauseDueKey    = MustVersionedStorePrefix("penalty_fault_pause_due", CurrentStoreSchemaVersion)
	PenaltyFaultPauseFaultsKey = MustVersionedStorePrefix("penalty_fault_pause_faults", CurrentStoreSchemaVersion)
)

// EventTypeEconHookFailed is emitted when a call into another economic module
// failed and the task went on without it.
const (
	EventTypeEconHookFailed        = "econ_hook_failed"
	AttributeKeyEconHook           = "hook"
	AttributeKeyEconHookTask       = "task_id"
	AttributeKeyEconHookFailure    = "failure"
	AttributeKeyEconHookUnbooked   = "unbooked_amount"
	AttributeValueEconHookError    = "error"
	AttributeValueEconHookPanicked = "panic"
)

// EventTypeOrderFlowRevoked is emitted when the emission recorded for an order was
// taken back after an upheld dispatch challenge.
const (
	EventTypeOrderFlowRevoked  = "order_flow_revoked"
	AttributeKeyRevokedDay     = "day"
	AttributeKeyRevokedAmount  = "amount"
	AttributeKeyRevokedOutcome = "outcome"
	AttributeValueRevoked      = "revoked"
	AttributeValueNotRevocable = "not_revocable"
)

// EventTypeOrderReportedLate is emitted when an order that the day ledger did not take
// at first was written to it, with the day and the amount it counts for, and
// EventTypeOrderReportGivenUp when the attempts ended.
const (
	EventTypeOrderReportedLate  = "order_reported_late"
	EventTypeOrderReportGivenUp = "order_report_given_up"
)

var (
	ErrFeeRule5Unavailable = errors.Register(ModuleName, 1180, "ERR_FEE_RULE_5_UNAVAILABLE")
	ErrFeeRule5Rates       = errors.Register(ModuleName, 1181, "ERR_FEE_RULE_5_RATES")
	// ErrFlowNotRevocable is what an OrderLedgerKeeper wraps when a revocation can
	// never succeed.
	ErrFlowNotRevocable = errors.Register(ModuleName, 1182, "ERR_FLOW_NOT_REVOCABLE")
)
