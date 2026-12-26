package types

import (
	"cosmossdk.io/errors"
)

// Fee rule 5 store prefixes. Every store below stays empty on a chain whose fee
// rule is not 5.
var (
	EconDispatchBasisKey    = MustVersionedStorePrefix("econ_dispatch_basis", CurrentStoreSchemaVersion)
	EconRenewalGroupKey     = MustVersionedStorePrefix("econ_renewal_group", CurrentStoreSchemaVersion)
	EconImmediatePaidKey    = MustVersionedStorePrefix("econ_immediate_paid", CurrentStoreSchemaVersion)
	EconGatewayOpenOrderKey = MustVersionedStorePrefix("econ_gateway_open_order", CurrentStoreSchemaVersion)
	EconOpenOrderGatewayKey = MustVersionedStorePrefix("econ_open_order_gateway", CurrentStoreSchemaVersion)
	EconUnbookedCashKey     = MustVersionedStorePrefix("econ_unbooked_cash", CurrentStoreSchemaVersion)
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

var (
	ErrFeeRule5Unavailable = errors.Register(ModuleName, 1180, "ERR_FEE_RULE_5_UNAVAILABLE")
	ErrFeeRule5Rates       = errors.Register(ModuleName, 1181, "ERR_FEE_RULE_5_RATES")
)
