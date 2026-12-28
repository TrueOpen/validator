package keeper

import (
	"cosmossdk.io/collections"
	"github.com/cosmos/cosmos-sdk/codec"

	"github.com/TrueOpen/node/x/task/types"
)

// econStores are the stores of fee rule 5. All of them are empty on a chain
// whose fee rule is not 5.
type econStores struct {
	// DispatchBasis tells how each fee rule 5 task got its Worker. It is written
	// at admission and removed with the task.
	DispatchBasis collections.Map[types.TaskKey, types.TaskDispatchBasisState]
	// RenewalGroups counts each drawn task and its renewals; see econ_renewal.go.
	// A group is removed with its anchor. ImmediatePaid belongs to
	// econ_immediate.go.
	RenewalGroups collections.Map[types.TaskKey, types.RenewalGroupState]
	ImmediatePaid collections.Map[collections.Pair[types.AddrKey, uint64], types.ImmediatePaidState]
	// GatewayOpenOrders and OpenOrderGateway are derived from the tasks; see
	// econ_gateway_orders.go. OpenOrderGateway holds the gateway followed by the
	// 8-byte accept time.
	GatewayOpenOrders collections.KeySet[gatewayOrderKey]
	OpenOrderGateway  collections.Map[types.TaskKey, []byte]
	// UnbookedCash is validator cash that is already in the
	// validator_cash_pool account and that x/emission has not booked yet, because
	// CreditValidatorCash failed. The next settlement books it.
	UnbookedCash collections.Item[uint64]
	// PendingRevocations holds (due height, task) of the tasks whose dispatch basis
	// was overturned and EndBlock has not handled yet; see econ_revoke.go.
	PendingRevocations collections.KeySet[collections.Pair[uint64, types.TaskKey]]
	// BarredOrders holds (task, gateway) of the orders whose gateway was found to have
	// dispatched them twice before a record of them was on the chain; see
	// barFromEmission.
	BarredOrders collections.KeySet[collections.Pair[types.TaskKey, types.AddrKey]]
	// ForfeitDays holds the UTC day a pending Verifier penalty takes the reward of, by
	// penalty_id; see forfeitCheckerReward.
	ForfeitDays collections.Map[uint64, uint64]
	// UnreportedOrders holds the orders the day ledger did not take, and UnreportedDue
	// (next height, row) of each; see econ_unreported.go. UnreportedGroups holds
	// (anchor, task) of those that kept the Worker of an anchor.
	UnreportedOrders collections.Map[types.TaskKey, types.UnreportedOrderState]
	UnreportedDue    collections.KeySet[collections.Pair[uint64, types.TaskKey]]
	UnreportedGroups collections.KeySet[collections.Pair[types.TaskKey, types.TaskKey]]
}

func newEconStores(sb *collections.SchemaBuilder, cdc codec.Codec) econStores {
	return econStores{
		DispatchBasis:      collections.NewMap(sb, types.EconDispatchBasisKey, "econ_dispatch_basis", types.Hash32KeyCodec, codec.CollValue[types.TaskDispatchBasisState](cdc)),
		RenewalGroups:      collections.NewMap(sb, types.EconRenewalGroupKey, "econ_renewal_group", types.Hash32KeyCodec, codec.CollValue[types.RenewalGroupState](cdc)),
		ImmediatePaid:      collections.NewMap(sb, types.EconImmediatePaidKey, "econ_immediate_paid", collections.PairKeyCodec(types.AddrKeyCodec, collections.Uint64Key), codec.CollValue[types.ImmediatePaidState](cdc)),
		GatewayOpenOrders:  collections.NewKeySet(sb, types.EconGatewayOpenOrderKey, "econ_gateway_open_order", collections.TripleKeyCodec(types.AddrKeyCodec, collections.Uint64Key, types.Hash32KeyCodec)),
		OpenOrderGateway:   collections.NewMap(sb, types.EconOpenOrderGatewayKey, "econ_open_order_gateway", types.Hash32KeyCodec, collections.BytesValue),
		UnbookedCash:       collections.NewItem(sb, types.EconUnbookedCashKey, "econ_unbooked_cash", collections.Uint64Value),
		PendingRevocations: collections.NewKeySet(sb, types.EconPendingRevocationKey, "econ_pending_revocation", collections.PairKeyCodec(collections.Uint64Key, types.Hash32KeyCodec)),
		BarredOrders:       collections.NewKeySet(sb, types.EconBarredOrderKey, "econ_barred_order", collections.PairKeyCodec(types.Hash32KeyCodec, types.AddrKeyCodec)),
		ForfeitDays:        collections.NewMap(sb, types.EconForfeitDayKey, "econ_forfeit_day", collections.Uint64Key, collections.Uint64Value),
		UnreportedOrders:   collections.NewMap(sb, types.EconUnreportedOrderKey, "econ_unreported_order", types.Hash32KeyCodec, codec.CollValue[types.UnreportedOrderState](cdc)),
		UnreportedDue:      collections.NewKeySet(sb, types.EconUnreportedDueKey, "econ_unreported_due", collections.PairKeyCodec(collections.Uint64Key, types.Hash32KeyCodec)),
		UnreportedGroups:   collections.NewKeySet(sb, types.EconUnreportedGroupKey, "econ_unreported_group", collections.PairKeyCodec(types.Hash32KeyCodec, types.Hash32KeyCodec)),
	}
}
