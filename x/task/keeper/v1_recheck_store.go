package keeper

import (
	"cosmossdk.io/collections"
	"github.com/cosmos/cosmos-sdk/codec"

	"github.com/TrueOpen/node/x/task/types"
)

// v1RCStores are the stores of the rechecks of unpaid orders and of the forced
// audits. All of them are empty while no order froze parameters that set
// recheck_unpaid_orders or must_audit_orders.
type v1RCStores struct {
	// Trigger is one recheck, by the order whose material could not be had.
	// SelectQueue lists the ones waiting for their seed or picking orders,
	// CloseQueue those whose order's audit ended with holds left to settle, both
	// by (trigger_height, task). WorkerTrigger lists a Worker's rechecks.
	Trigger       collections.Map[types.TaskKey, types.RecheckTriggerState]
	SelectQueue   collections.KeySet[types.DeadlineIndexKey]
	CloseQueue    collections.KeySet[types.DeadlineIndexKey]
	WorkerTrigger collections.KeySet[collections.Pair[types.AddrKey, types.Hash32Key]]
	// Hold is (recheck, position) -> held order.
	Hold collections.Map[collections.Pair[types.Hash32Key, uint32], types.RecheckHoldState]
	// Order is an order that is, or was, part of a recheck. OrderDue indexes
	// its due_height and PlaceQueue the ones waiting for a place, by
	// (queued_height, task).
	Order      collections.Map[types.TaskKey, types.RecheckOrderState]
	OrderDue   collections.KeySet[types.DeadlineIndexKey]
	PlaceQueue collections.KeySet[types.DeadlineIndexKey]
	// Places counts the orders that hold a place (must_audit_network_max_open).
	Places collections.Item[uint64]
	// OrderSeq is (worker, period, dispatch_seq) -> task, for every order that
	// can be a candidate. Derived from the audit records.
	OrderSeq collections.Map[collections.Triple[types.AddrKey, uint64, uint64], types.TaskKey]
	// ReleaseWait lists (worker, period, task) of the orders to release once no
	// pending effect can still forfeit their batch; ReleaseCheck the
	// (worker, period) to look at again.
	ReleaseWait  collections.KeySet[collections.Triple[types.AddrKey, uint64, types.Hash32Key]]
	ReleaseCheck collections.KeySet[collections.Pair[types.AddrKey, uint64]]
	MustAudit    collections.Map[types.AddrKey, types.WorkerMustAuditState]
}

func newV1RCStores(sb *collections.SchemaBuilder, cdc codec.Codec) v1RCStores {
	heightTask := collections.PairKeyCodec(collections.Uint64Key, types.Hash32KeyCodec)
	return v1RCStores{
		Trigger:       collections.NewMap(sb, types.V1RCTriggerKey, "v1_recheck_trigger", types.Hash32KeyCodec, codec.CollValue[types.RecheckTriggerState](cdc)),
		SelectQueue:   collections.NewKeySet(sb, types.V1RCSelectQueueKey, "v1_recheck_select_queue", heightTask),
		CloseQueue:    collections.NewKeySet(sb, types.V1RCCloseQueueKey, "v1_recheck_close_queue", heightTask),
		WorkerTrigger: collections.NewKeySet(sb, types.V1RCWorkerTriggerKey, "v1_recheck_worker_trigger", collections.PairKeyCodec(types.AddrKeyCodec, types.Hash32KeyCodec)),
		Hold: collections.NewMap(sb, types.V1RCHoldKey, "v1_recheck_hold", collections.PairKeyCodec(types.Hash32KeyCodec, collections.Uint32Key),
			codec.CollValue[types.RecheckHoldState](cdc)),
		Order:      collections.NewMap(sb, types.V1RCOrderKey, "v1_recheck_order", types.Hash32KeyCodec, codec.CollValue[types.RecheckOrderState](cdc)),
		OrderDue:   collections.NewKeySet(sb, types.V1RCOrderDueKey, "v1_recheck_order_due", heightTask),
		PlaceQueue: collections.NewKeySet(sb, types.V1RCPlaceQueueKey, "v1_recheck_place_queue", heightTask),
		Places:     collections.NewItem(sb, types.V1RCPlacesKey, "v1_recheck_places", collections.Uint64Value),
		OrderSeq: collections.NewMap(sb, types.V1RCOrderSeqKey, "v1_recheck_order_seq",
			collections.TripleKeyCodec(types.AddrKeyCodec, collections.Uint64Key, collections.Uint64Key), collections.BytesValue),
		ReleaseWait: collections.NewKeySet(sb, types.V1RCReleaseWaitKey, "v1_recheck_release_wait",
			collections.TripleKeyCodec(types.AddrKeyCodec, collections.Uint64Key, types.Hash32KeyCodec)),
		ReleaseCheck: collections.NewKeySet(sb, types.V1RCReleaseCheckKey, "v1_recheck_release_check",
			collections.PairKeyCodec(types.AddrKeyCodec, collections.Uint64Key)),
		MustAudit: collections.NewMap(sb, types.V1RCMustAuditKey, "v1_worker_must_audit", types.AddrKeyCodec, codec.CollValue[types.WorkerMustAuditState](cdc)),
	}
}
