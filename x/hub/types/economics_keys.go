package types

import (
	"cosmossdk.io/collections"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// Tables of Hub parameter schema version 4. Nothing is written to them below it.
var (
	EconUnbondingMaturityTimeKey = MustVersionedStorePrefix("econ_unbonding_maturity_time", CurrentStoreSchemaVersion)
	EconAcceptedOrderModelKey    = MustVersionedStorePrefix("econ_accepted_order_model", CurrentStoreSchemaVersion)
	EconModelOpenOrdersKey       = MustVersionedStorePrefix("econ_model_open_orders", CurrentStoreSchemaVersion)
	EconUnattributedOrderKey     = MustVersionedStorePrefix("econ_unattributed_order", CurrentStoreSchemaVersion)
	EconDelistedModelKey         = MustVersionedStorePrefix("econ_delisted_model", CurrentStoreSchemaVersion)
	EconDelistedModelCursorKey   = MustVersionedStorePrefix("econ_delisted_model_cursor", CurrentStoreSchemaVersion)
	EconTreasurySpendRecordKey   = MustVersionedStorePrefix("econ_treasury_spend_record", CurrentStoreSchemaVersion)
	EconTreasurySpendYearKey     = MustVersionedStorePrefix("econ_treasury_spend_year", CurrentStoreSchemaVersion)
	EconTreasurySpendSequenceKey = MustVersionedStorePrefix("econ_treasury_spend_sequence", CurrentStoreSchemaVersion)
	EndBlockStepFailingTimeKey   = MustVersionedStorePrefix("endblock_step_failing_time", CurrentStoreSchemaVersion)
)

// UnbondingMaturityTimeKeyTriple is (mature_time, operator, unbonding_id).
type UnbondingMaturityTimeKeyTriple = collections.Triple[uint64, string, shared.Hash32Key]
