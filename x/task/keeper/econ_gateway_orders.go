package keeper

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"math"

	"cosmossdk.io/collections"
	errorsmod "cosmossdk.io/errors"
	storetypes "cosmossdk.io/store/types"
	sdk "github.com/cosmos/cosmos-sdk/types"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// The orders a gateway dispatched that are not final yet. A gateway gets its
// stake and its start-up funds back only when it has none, so a row left behind
// would lock them: every place that makes a task final calls closeGatewayOrder.
//
// The rows are kept on every chain with the native token, whatever its fee rule:
// a gateway stakes the native token. A chain without it keeps none. The rows are
// derived: genesis carries none, and InitGenesis, the fee rule 5 migration and the
// upgrade that adds x/stakebook build them from the tasks.
//
// The accept time of a row is the start of the UTC day the order was accepted on,
// in UNIX seconds. It is never later than the real time, so an order can hold a
// stake up to a day longer but never release it early. When the rows are built from
// the tasks, the day comes from the budget (quota_day). An order of an older fee rule
// has none there; its time is then 0 and it counts until it is final.
type gatewayOrderKey = collections.Triple[types.AddrKey, uint64, types.TaskKey]

// HasOpenGatewayOrders reports whether gateway has an order that is not final and
// that it accepted before acceptedBefore, in UNIX seconds; the largest uint64 asks
// for any open order. It reads one row. On a chain without the native token the rows are
// not kept and it returns an error, never a wrong "no".
func (k Keeper) HasOpenGatewayOrders(ctx context.Context, gateway sdk.AccAddress, acceptedBefore uint64) (bool, error) {
	if !k.keepsGatewayOrders(ctx) {
		return false, types.ErrFeeRule5Unavailable.Wrap("the open orders of a gateway are kept only with the native token")
	}
	iter, err := k.Econ.GatewayOpenOrders.Iterate(ctx, collections.NewPrefixedTripleRange[types.AddrKey, uint64, types.TaskKey](types.AddrKey(gateway)))
	if err != nil {
		return false, err
	}
	defer iter.Close()
	if !iter.Valid() {
		return false, nil
	}
	first, err := iter.Key()
	if err != nil {
		return false, err
	}
	return first.K2() < acceptedBefore, nil
}

// withoutGas is for bookkeeping that must not change what a transaction of an
// earlier fee rule costs, and for the reads that tell whether a rule is in force: a
// transaction costs the same gas as before while it is not.
func withoutGas(ctx context.Context) context.Context {
	return sdk.WrapSDKContext(sdk.UnwrapSDKContext(ctx).WithGasMeter(storetypes.NewInfiniteGasMeter()))
}

func (k Keeper) keepsGatewayOrders(ctx context.Context) bool {
	return k.hubKeeper.GetHubParams(sdkContextFrom(withoutGas(ctx))).NativeTokenEnabled
}

// openGatewayOrder records a task a gateway just dispatched. quotaDay is 0 for an
// order of an older fee rule, which has no day of its own.
func (k Keeper) openGatewayOrder(ctx context.Context, taskKey types.TaskKey, gateway string, quotaDay uint64) error {
	if !k.keepsGatewayOrders(ctx) {
		return nil
	}
	if quotaDay == 0 {
		quotaDay = econDay(ctx)
	}
	return k.setGatewayOrder(ctx, taskKey, gateway, quotaDay)
}

func (k Keeper) setGatewayOrder(ctx context.Context, taskKey types.TaskKey, gateway string, quotaDay uint64) error {
	key, err := k.gatewayOrderKey(taskKey, gateway, quotaDay)
	if err != nil {
		return err
	}
	ctx = withoutGas(ctx)
	if err := k.Econ.OpenOrderGateway.Set(ctx, taskKey, append(bytes.Clone(key.K1()), shared.Uint64BE(key.K2())...)); err != nil {
		return err
	}
	return k.Econ.GatewayOpenOrders.Set(ctx, key)
}

func (k Keeper) gatewayOrderKey(taskKey types.TaskKey, gateway string, quotaDay uint64) (gatewayOrderKey, error) {
	raw, _, err := k.canonicalAddress("gateway", gateway)
	if err != nil {
		return gatewayOrderKey{}, err
	}
	if quotaDay > math.MaxUint64/secondsPerDay {
		return gatewayOrderKey{}, fmt.Errorf("quota_day %d is out of range", quotaDay)
	}
	return collections.Join3(types.AddrKey(raw), quotaDay*secondsPerDay, taskKey), nil
}

// closeGatewayOrder removes the rows of a task that became final. It looks the
// gateway up by the task, so it needs nothing that cleanup may have removed.
func (k Keeper) closeGatewayOrder(ctx context.Context, taskKey types.TaskKey) error {
	ctx = withoutGas(ctx)
	row, err := k.Econ.OpenOrderGateway.Get(ctx, taskKey)
	if errIsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := k.Econ.OpenOrderGateway.Remove(ctx, taskKey); err != nil {
		return err
	}
	if len(row) <= 8 {
		return errorsmod.Wrap(types.ErrInvariantBroken, "open gateway order row is malformed")
	}
	split := len(row) - 8
	return k.Econ.GatewayOpenOrders.Remove(ctx, collections.Join3(types.AddrKey(row[:split]), binary.BigEndian.Uint64(row[split:]), taskKey))
}

// walkOpenGatewayOrders visits every dispatched task that is not final, with the
// gateway that recorded it and the day it was accepted on. A task force-closed in
// quarantine is left out even if its refund failed and it never became final: its
// gateway can do nothing more for it.
func (k Keeper) walkOpenGatewayOrders(ctx context.Context, visit func(key types.TaskKey, gateway string, quotaDay uint64) error) error {
	return k.TaskCore.Walk(ctx, nil, func(key types.TaskKey, core types.TaskCoreState) (bool, error) {
		if core.FinalityStatus == shared.TaskFinalityStatusV1_TASK_FINALITY_STATUS_V1_FINAL {
			return false, nil
		}
		meta, err := k.V1.AuditMeta.Get(ctx, key)
		if err != nil && !errIsNotFound(err) {
			return true, err
		}
		if err == nil && meta.ForceClosedHeight != 0 {
			return false, nil
		}
		gateway, day, err := k.taskGateway(ctx, key)
		if err != nil || gateway == "" {
			return err != nil, err
		}
		return false, visit(key, gateway, day)
	})
}

// taskGateway is the Builder that recorded a task: its budget names it from fee
// rule 3 on, the dispatch record before. Empty means nobody dispatched it.
func (k Keeper) taskGateway(ctx context.Context, taskKey types.TaskKey) (gateway string, quotaDay uint64, err error) {
	budget, err := k.TaskBudget.Get(ctx, taskKey)
	if err != nil && !errIsNotFound(err) {
		return "", 0, err
	}
	if err == nil && budget.RoutingFeePayee != "" {
		return budget.RoutingFeePayee, budget.QuotaDay, nil
	}
	record, err := k.readDispatchRecord(ctx, taskKey)
	if errIsNotFound(err) {
		return "", 0, nil
	}
	return record.BuilderAddress, 0, err
}

// RebuildGatewayOrders writes the missing rows of the open tasks. InitGenesis and the
// fee rule 5 migration call it. The upgrade that adds x/stakebook to a running chain
// with the native token must call it too, or the orders in flight do not count. A task
// that has its rows keeps them, so it is safe to call twice.
func (k Keeper) RebuildGatewayOrders(ctx context.Context) error {
	if !k.keepsGatewayOrders(ctx) {
		return nil
	}
	type order struct {
		task    types.TaskKey
		gateway string
		day     uint64
	}
	var open []order
	if err := k.walkOpenGatewayOrders(ctx, func(key types.TaskKey, gateway string, day uint64) error {
		has, err := k.Econ.OpenOrderGateway.Has(ctx, key)
		if err == nil && !has {
			open = append(open, order{bytes.Clone(key), gateway, day})
		}
		return err
	}); err != nil {
		return err
	}
	for _, row := range open {
		if err := k.setGatewayOrder(ctx, row.task, row.gateway, row.day); err != nil {
			return err
		}
	}
	return nil
}

// EnsureGatewayOrdersInvariant recounts the rows from the tasks: exactly the tasks
// that are not final have one, under the gateway that dispatched them, except those
// force-closed in quarantine.
func (k Keeper) EnsureGatewayOrdersInvariant(ctx context.Context) error {
	open := 0
	if k.keepsGatewayOrders(ctx) {
		if err := k.walkOpenGatewayOrders(ctx, func(key types.TaskKey, gateway string, day uint64) error {
			if stored, err := k.Econ.OpenOrderGateway.Get(ctx, key); err == nil && day == 0 && len(stored) > 8 {
				// The task has no day; the row alone tells it.
				day = binary.BigEndian.Uint64(stored[len(stored)-8:]) / secondsPerDay
			}
			row, err := k.gatewayOrderKey(key, gateway, day)
			if err != nil {
				return err
			}
			has, err := k.Econ.GatewayOpenOrders.Has(ctx, row)
			if err != nil {
				return err
			}
			if !has {
				return fmt.Errorf("open task %x has no row under its gateway", key)
			}
			open++
			return nil
		}); err != nil {
			return err
		}
	}
	rows, reverse := 0, 0
	if err := k.Econ.GatewayOpenOrders.Walk(ctx, nil, func(gatewayOrderKey) (bool, error) {
		rows++
		return false, nil
	}); err != nil {
		return err
	}
	if err := k.Econ.OpenOrderGateway.Walk(ctx, nil, func(types.TaskKey, []byte) (bool, error) {
		reverse++
		return false, nil
	}); err != nil {
		return err
	}
	if rows != open || reverse != open {
		return fmt.Errorf("%d open gateway orders, but %d rows by gateway and %d by task", open, rows, reverse)
	}
	return nil
}
