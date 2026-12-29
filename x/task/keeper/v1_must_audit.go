package keeper

import (
	"context"

	"github.com/TrueOpen/node/x/task/types"
)

// Forced audits (must_audit_orders). While one of the Worker's audits waits for
// material that cannot be had, every order of the Worker is audited. A recheck
// that counts adds must_audit_orders more, twice as many as the last time if it
// follows soon, up to must_audit_orders_max.

func (k Keeper) v1MustAudit(ctx context.Context, worker string) (types.AddrKey, types.WorkerMustAuditState, error) {
	key, err := k.v1WorkerKey(worker)
	if err != nil {
		return nil, types.WorkerMustAuditState{}, err
	}
	state, err := k.V1RC.MustAudit.Get(ctx, key)
	if errIsNotFound(err) {
		return key, types.WorkerMustAuditState{Worker: worker}, nil
	}
	return key, state, err
}

// v1SetMustAudit stores the row, or removes one that says nothing.
func (k Keeper) v1SetMustAudit(ctx context.Context, key types.AddrKey, state types.WorkerMustAuditState) error {
	if state.Level == 0 && state.Remaining == 0 && state.ActiveRechecks == 0 {
		return k.V1RC.MustAudit.Remove(ctx, key)
	}
	return k.V1RC.MustAudit.Set(ctx, key, state)
}

// v1TakeMustAudit is the draw's question: is this order audited whatever its
// coin says? An order drawn while a recheck is active does not use up one of the
// remaining audits.
func (k Keeper) v1TakeMustAudit(ctx context.Context, meta types.TaskAuditMetaState, params types.TaskParamsV1) (bool, error) {
	if !params.Verification.MustAuditOn() || meta.Worker == "" {
		return false, nil
	}
	key, state, err := k.v1MustAudit(ctx, meta.Worker)
	if err != nil {
		return false, err
	}
	if state.ActiveRechecks > 0 {
		return true, nil
	}
	if state.Remaining == 0 {
		return false, nil
	}
	state.Remaining--
	if err := k.v1SetMustAudit(ctx, key, state); err != nil {
		return false, err
	}
	if state.Remaining == 0 {
		return true, emitTypedEvent(ctx, &types.EventMustAuditChanged{Worker: meta.Worker, Level: state.Level})
	}
	return true, nil
}

// v1MustAuditRecheckActive adds (or takes back) one recheck that has every order
// of the Worker audited.
func (k Keeper) v1MustAuditRecheckActive(ctx context.Context, worker string, active bool) error {
	key, state, err := k.v1MustAudit(ctx, worker)
	if err != nil {
		return err
	}
	if active {
		state.ActiveRechecks++
	} else if state.ActiveRechecks > 0 {
		state.ActiveRechecks--
	}
	return k.v1SetMustAudit(ctx, key, state)
}

// v1CountMustAudit applies one counted recheck. The level starts again at
// must_audit_orders after must_audit_decay_blocks in which the Worker was paid
// for at least as many orders as the level; time alone is not enough.
func (k Keeper) v1CountMustAudit(ctx context.Context, worker string, trigger types.TaskKey, reason types.RecheckCountReasonV1, params types.TaskParamsV1, height uint64) error {
	v := params.Verification
	if !v.MustAuditOn() {
		return nil
	}
	key, state, err := k.v1MustAudit(ctx, worker)
	if err != nil {
		return err
	}
	decayed := height-min(height, state.LastCountedHeight) >= v.MustAuditDecayBlocks && state.Delivered >= state.Level
	if state.Level == 0 || decayed {
		state.Level = v.MustAuditOrders
	} else {
		state.Level = uint32(min(uint64(state.Level)*2, uint64(v.MustAuditOrdersMax)))
	}
	state.Remaining = max(state.Remaining, state.Level)
	state.LastCountedHeight, state.Delivered = height, 0
	if err := k.v1SetMustAudit(ctx, key, state); err != nil {
		return err
	}
	return emitTypedEvent(ctx, &types.EventMustAuditChanged{
		Worker: worker, Remaining: state.Remaining, Level: state.Level, CountReason: reason, TriggerTaskId: v1CloneBytes(trigger),
	})
}

// v1NoteMustAuditDelivery counts a paid order of a Worker with a level.
func (k Keeper) v1NoteMustAuditDelivery(ctx context.Context, meta types.TaskAuditMetaState, params types.TaskParamsV1) error {
	if !params.Verification.MustAuditOn() || meta.Worker == "" {
		return nil
	}
	switch meta.Conclusion {
	case types.AuditConclusionV1_AUDIT_CONCLUSION_V1_PASS, types.AuditConclusionV1_AUDIT_CONCLUSION_V1_UNSELECTED_PASS:
	default:
		return nil
	}
	key, state, err := k.v1MustAudit(ctx, meta.Worker)
	if err != nil || state.Level == 0 || state.Delivered == ^uint32(0) {
		return err
	}
	state.Delivered++
	return k.v1SetMustAudit(ctx, key, state)
}
