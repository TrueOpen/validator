package keeper

import (
	"context"

	"cosmossdk.io/collections"
	errorsmod "cosmossdk.io/errors"

	"github.com/TrueOpen/node/x/task/types"
)

// Orders that several rechecks picked, under freeze_rule 1. The first recheck to close
// audits the order. The others wait for the result, which counts for each of them:
// whether the Worker is cleared depends on every order they picked.
//
// A hold that waits stays in the list of its recheck and is entered in RecheckWaiting, by
// order. The recheck goes on past it and is gone once nothing waits.

func waitingHoldKey(hold types.RecheckHoldState) collections.Triple[types.Hash32Key, types.Hash32Key, uint32] {
	return collections.Join3(types.Hash32Key(types.NewTaskKey(hold.TaskId)), types.Hash32Key(types.NewTaskKey(hold.TriggerTaskId)), hold.Position)
}

// countEndedOrder counts an order of a recheck that ended with conclusion. Every end
// without the material counts against the Worker here, whoever is to blame for it.
func countEndedOrder(trigger *types.RecheckTriggerState, conclusion types.AuditConclusionV1) {
	trigger.EndedOrders++
	switch conclusion {
	case types.AuditConclusionV1_AUDIT_CONCLUSION_V1_HARD_REJECT,
		types.AuditConclusionV1_AUDIT_CONCLUSION_V1_MATERIAL_UNAVAILABLE:
		trigger.FailedOrders++
	}
}

// closeSharedHolds is the loop of v1RecheckCloseHolds under freeze_rule 1.
func (k Keeper) closeSharedHolds(ctx context.Context, due types.DeadlineIndexKey, trigger types.RecheckTriggerState, params types.TaskParamsV1, height uint64, budget *int) error {
	taskKey := types.NewTaskKey(trigger.TaskId)
	limit := min(rcClosesPerTrigger, *budget)
	holds, err := k.holdsToClose(ctx, taskKey, trigger.AuditOrders, limit+1)
	if err != nil {
		return err
	}
	more := len(holds) > limit
	if more {
		holds = holds[:limit]
	}
	for _, hold := range holds {
		*budget--
		if err := k.closeSharedHold(ctx, taskKey, &trigger, hold, params.Verification.RecheckUnpaidOrders, height); err != nil {
			return err
		}
	}
	if more {
		return k.V1RC.Trigger.Set(ctx, taskKey, trigger)
	}
	if err := k.V1RC.CloseQueue.Remove(ctx, due); err != nil {
		return err
	}
	trigger.Status = rcAuditing
	return k.v1RecheckSaveTrigger(ctx, taskKey, trigger, true)
}

// holdsToClose lists the first holds of a recheck that are still to be looked at. One
// that waits is left out as long as the recheck audits its orders.
func (k Keeper) holdsToClose(ctx context.Context, trigger types.TaskKey, audits bool, limit int) ([]types.RecheckHoldState, error) {
	iter, err := k.V1RC.Hold.Iterate(ctx, collections.NewPrefixedPairRange[types.Hash32Key, uint32](types.Hash32Key(trigger)))
	if err != nil {
		return nil, err
	}
	defer iter.Close()
	var holds []types.RecheckHoldState
	for ; iter.Valid() && len(holds) < limit; iter.Next() {
		hold, err := iter.Value()
		if err != nil {
			return nil, err
		}
		if audits {
			if waits, err := k.Freeze.RecheckWaiting.Has(ctx, waitingHoldKey(hold)); err != nil {
				return nil, err
			} else if waits {
				continue
			}
		}
		holds = append(holds, hold)
	}
	return holds, nil
}

func (k Keeper) closeSharedHold(ctx context.Context, taskKey types.TaskKey, trigger *types.RecheckTriggerState, hold types.RecheckHoldState, limit uint32, height uint64) error {
	orderKey := types.NewTaskKey(hold.TaskId)
	if trigger.AuditOrders {
		order, err := k.V1RC.Order.Get(ctx, orderKey)
		if err != nil {
			return errorsmod.Wrap(types.ErrInvariantBroken, "held order has no recheck row")
		}
		switch order.Status {
		case rcOrderHeld:
		case rcOrderAuditing, rcOrderQueued:
			return k.Freeze.RecheckWaiting.Set(ctx, waitingHoldKey(hold))
		default:
			meta, err := k.V1.AuditMeta.Get(ctx, orderKey)
			if err != nil {
				return err
			}
			countEndedOrder(trigger, meta.Conclusion)
		}
	} else if err := k.Freeze.RecheckWaiting.Remove(ctx, waitingHoldKey(hold)); err != nil {
		return err
	}
	return k.v1RecheckCloseHold(ctx, taskKey, trigger, hold, limit, height)
}

// takeWaitingHolds ends the holds that wait for the result of an order. The caller stores
// the order and counts the result with countWaitingHolds.
func (k Keeper) takeWaitingHolds(ctx context.Context, orderKey types.TaskKey, order *types.RecheckOrderState) ([]types.RecheckHoldState, error) {
	iter, err := k.Freeze.RecheckWaiting.Iterate(ctx, collections.NewPrefixedTripleRange[types.Hash32Key, types.Hash32Key, uint32](types.Hash32Key(orderKey)))
	if err != nil {
		return nil, err
	}
	keys, err := iter.Keys()
	if err != nil {
		return nil, err
	}
	holds := make([]types.RecheckHoldState, 0, len(keys))
	for _, key := range keys {
		if err := k.Freeze.RecheckWaiting.Remove(ctx, key); err != nil {
			return nil, err
		}
		if err := k.V1RC.Hold.Remove(ctx, collections.Join(key.K2(), key.K3())); err != nil {
			return nil, err
		}
		if order.Holds == 0 {
			return nil, errorsmod.Wrap(types.ErrInvariantBroken, "a recheck waits for an order that it does not hold")
		}
		order.Holds--
		holds = append(holds, types.RecheckHoldState{TriggerTaskId: v1CloneBytes(key.K2()), Position: key.K3(), TaskId: v1CloneBytes(orderKey)})
	}
	return holds, nil
}

func (k Keeper) countWaitingHolds(ctx context.Context, holds []types.RecheckHoldState, conclusion types.AuditConclusionV1) error {
	for _, hold := range holds {
		triggerKey := types.NewTaskKey(hold.TriggerTaskId)
		trigger, err := k.V1RC.Trigger.Get(ctx, triggerKey)
		if err != nil {
			return errorsmod.Wrap(types.ErrInvariantBroken, "a hold names no recheck")
		}
		countEndedOrder(&trigger, conclusion)
		if err := k.v1RecheckSaveTrigger(ctx, triggerKey, trigger, true); err != nil {
			return err
		}
	}
	return nil
}
