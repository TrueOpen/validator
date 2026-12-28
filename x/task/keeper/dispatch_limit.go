package keeper

import (
	"context"
	"errors"
	"slices"

	"cosmossdk.io/collections"
	errorsmod "cosmossdk.io/errors"
	sdk "github.com/cosmos/cosmos-sdk/types"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	"github.com/TrueOpen/node/x/task/types"
)

// This file keeps the Task part of the recent dispatch limits (x/hub
// worker_limit.go): how settlement periods were numbered, and which pauses of a
// (model, environment class) pair ended lately. Like the Hub part it is written
// only from worker_limit_history_start_height on, and it costs no gas.

// limitHistoryStart returns the height the history began at, false while it is off.
func (k Keeper) limitHistoryStart(ctx context.Context) (since, height uint64, on bool, err error) {
	since = k.hubKeeper.GetHubParams(sdkContextFrom(withoutGas(ctx))).WorkerLimitHistoryStartHeight
	if since == 0 {
		return 0, 0, false, nil
	}
	height = uint64(max(sdk.UnwrapSDKContext(ctx).BlockHeight(), 0))
	return since, height, height >= since, nil
}

func dispatchLimitHeight(row types.DispatchLimitTermsState) uint64 { return row.Height }

// dispatchLimitTerms takes the values out of params as they work now.
func (k Keeper) dispatchLimitTerms(ctx context.Context, params types.TaskParamsV1, height uint64) (types.DispatchLimitTermsState, error) {
	terms := types.DispatchLimitTermsState{
		Height: height, BatchSettlementPeriodBlocks: params.Verification.BatchSettlementPeriodBlocks,
		PausePropagationGraceBlocks: params.Verification.PausePropagationGraceBlocks,
	}
	if params.SchemaVersion < types.TaskParamsSchemaVersionV3 {
		return terms, nil
	}
	schedule, err := k.V1.PeriodBase.Get(ctx)
	if err != nil && !errIsNotFound(err) {
		return terms, err
	}
	terms.Scheduled = len(schedule.Epochs) != 0
	return terms, nil
}

// trackDispatchLimitTerms runs an update of the parameters and records a change of
// what they limit.
func (k Keeper) trackDispatchLimitTerms(ctx context.Context, current, next types.TaskParamsV1, update func() error) error {
	since, height, on, err := k.limitHistoryStart(ctx)
	if err != nil {
		return err
	}
	if !on {
		return update()
	}
	free := withoutGas(ctx)
	before, err := k.dispatchLimitTerms(free, current, since)
	if err != nil {
		return err
	}
	if err := update(); err != nil {
		return err
	}
	after, err := k.dispatchLimitTerms(free, next, height)
	if err != nil {
		return err
	}
	if same := after; same.BatchSettlementPeriodBlocks == before.BatchSettlementPeriodBlocks &&
		same.Scheduled == before.Scheduled && same.PausePropagationGraceBlocks == before.PausePropagationGraceBlocks {
		return nil
	}
	rows, err := k.storedDispatchLimitTerms(free)
	if err != nil {
		return err
	}
	if rows, err = hubtypes.AppendLimitTerms(rows, since, height, before, after, dispatchLimitHeight); err != nil {
		return errorsmod.Wrap(types.ErrInvariantBroken, err.Error())
	}
	return k.setDispatchLimitTerms(free, rows)
}

func (k Keeper) storedDispatchLimitTerms(ctx context.Context) ([]types.DispatchLimitTermsState, error) {
	iter, err := k.DispatchLimitTerms.Iterate(ctx, nil)
	if err != nil {
		return nil, err
	}
	return iter.Values()
}

func (k Keeper) setDispatchLimitTerms(ctx context.Context, rows []types.DispatchLimitTermsState) error {
	if err := k.DispatchLimitTerms.Clear(ctx, nil); err != nil {
		return err
	}
	for i, row := range rows {
		if err := k.DispatchLimitTerms.Set(ctx, uint64(i), row); err != nil {
			return err
		}
	}
	return nil
}

// dispatchLimitTermsSince returns the rows since the history began. Without a change
// there are none, and the parameters in force held all along.
func (k Keeper) dispatchLimitTermsSince(ctx context.Context, since uint64) ([]types.DispatchLimitTermsState, error) {
	rows, err := k.storedDispatchLimitTerms(ctx)
	if err != nil {
		return nil, err
	}
	for len(rows) > 0 && rows[0].Height < since {
		rows = rows[1:]
	}
	if len(rows) > 0 {
		return rows, nil
	}
	params, err := k.Params.Get(ctx)
	if err != nil {
		return nil, err
	}
	terms, err := k.dispatchLimitTerms(ctx, params, since)
	return []types.DispatchLimitTermsState{terms}, err
}

// SettlementPeriodStarts implements hubtypes.SettlementPeriodReader. A period that
// began before from is reported as starting at from.
func (k Keeper) SettlementPeriodStarts(ctx context.Context, since, from, to uint64) ([]hubtypes.SettlementPeriodStart, error) {
	rows, err := k.dispatchLimitTermsSince(ctx, since)
	if err != nil {
		return nil, err
	}
	schedule, err := k.V1.PeriodBase.Get(ctx)
	if err != nil && !errIsNotFound(err) {
		return nil, err
	}
	// What numbered the periods before a change is needed in its block too, so the
	// schedule is read without the segments that begin there.
	earlier := func(height uint64) types.SettlementPeriodBaseState {
		return types.SettlementPeriodBaseState{Epochs: slices.DeleteFunc(slices.Clone(schedule.Epochs), func(epoch types.SettlementPeriodEpochV1) bool {
			return epoch.BaseHeight >= height
		})}
	}
	var starts []hubtypes.SettlementPeriodStart
	rows = hubtypes.LimitTermsBetween(rows, from, to, dispatchLimitHeight)
	for i, row := range rows {
		begin, end, numbering := max(row.Height, from), to, schedule
		if i+1 < len(rows) {
			end = min(to, rows[i+1].Height)
			numbering = earlier(rows[i+1].Height)
		}
		for height, changed := begin, row.Height >= from && i > 0; height <= end; changed = false {
			start := hubtypes.SettlementPeriodStart{Height: height, Unset: true, Changed: changed}
			next := uint64(0)
			if row.BatchSettlementPeriodBlocks != 0 {
				period, closes, ok := uint64(0), uint64(0), false
				if row.Scheduled {
					period, closes, ok = v1ScheduledPeriod(numbering, height)
				}
				if !ok {
					period, closes, ok = v1LegacyPeriod(height, row.BatchSettlementPeriodBlocks)
				}
				start.Period, start.Unset, next = period, !ok, closes
			}
			starts = append(starts, start)
			if next <= height {
				break
			}
			height = next
		}
	}
	return starts, nil
}

// noteModelEnvPausesEnded keeps the pauses that next ends.
func (k Keeper) noteModelEnvPausesEnded(ctx context.Context, next types.ModelEnvVerifyBacklogState) error {
	_, height, on, err := k.limitHistoryStart(ctx)
	if err != nil || !on {
		return err
	}
	free := withoutGas(ctx)
	key := v1BacklogKey(next.ModelId, next.EnvClassId)
	current, err := k.V1C3.Backlog.Get(free, key)
	if errIsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var ended []types.ModelEnvPauseSpanState
	if current.PausedNewDispatch && !next.PausedNewDispatch {
		ended = append(ended, types.ModelEnvPauseSpanState{StartHeight: current.PausedAtHeight, EndHeight: height, Reason: types.V1BacklogPauseReasonReference})
	}
	if current.UncoveredSinceHeight != 0 && next.UncoveredSinceHeight == 0 {
		ended = append(ended, types.ModelEnvPauseSpanState{StartHeight: current.UncoveredSinceHeight, EndHeight: height, Reason: types.V1BacklogPauseReasonUncovered})
	}
	if len(ended) == 0 {
		return nil
	}
	row, err := k.ModelEnvPauses.Get(free, key)
	if err != nil && !errors.Is(err, collections.ErrNotFound) {
		return err
	}
	row.ModelId, row.EnvClassId = v1CloneBytes(next.ModelId), next.EnvClassId
	window := hubtypes.WorkerLimitWindowStart(height)
	row.Pauses = append(slices.DeleteFunc(row.Pauses, func(pause types.ModelEnvPauseSpanState) bool { return pause.EndHeight < window }), ended...)
	for len(row.Pauses) > types.MaxModelEnvPauses {
		row.Pauses[1].StartHeight = min(row.Pauses[0].StartHeight, row.Pauses[1].StartHeight)
		row.Pauses = slices.Delete(row.Pauses, 0, 1)
	}
	return k.ModelEnvPauses.Set(free, key, row)
}

// ModelEnvPausedForOrder reports whether an order with the given earliest submit
// height was held back by a pause of the pair at some height in [from, to]. known is
// false when the history does not cover them.
func (k Keeper) ModelEnvPausedForOrder(ctx context.Context, modelID []byte, env string, earliestSubmitHeight, from, to uint64) (paused, known bool, err error) {
	free := withoutGas(ctx)
	since, height, on, err := k.limitHistoryStart(free)
	if err != nil || !on || from > to || to > height || from < max(since, hubtypes.WorkerLimitWindowStart(height)) {
		return false, false, err
	}
	rows, err := k.dispatchLimitTermsSince(free, since)
	if err != nil {
		return false, false, err
	}
	rows = hubtypes.LimitTermsBetween(rows, from, to, dispatchLimitHeight)
	grace := rows[0].PausePropagationGraceBlocks
	for _, row := range rows[1:] {
		grace = min(grace, row.PausePropagationGraceBlocks)
	}
	held := func(start uint64) bool {
		last, overflow := checkedHeightAdd(start, grace)
		return start <= to && !overflow && earliestSubmitHeight > last
	}
	backlog, err := k.v1Backlog(free, modelID, env)
	if err != nil {
		return false, false, err
	}
	if backlog.PausedNewDispatch && held(backlog.PausedAtHeight) || backlog.UncoveredSinceHeight != 0 && held(backlog.UncoveredSinceHeight) {
		return true, true, nil
	}
	row, err := k.ModelEnvPauses.Get(free, v1BacklogKey(modelID, env))
	if err != nil && !errors.Is(err, collections.ErrNotFound) {
		return false, false, err
	}
	for _, pause := range row.Pauses {
		if pause.EndHeight >= from && held(pause.StartHeight) {
			return true, true, nil
		}
	}
	return false, true, nil
}

// WorkerOrderPaused reports whether an order of modelID to operator was held back by a
// pause at some height in [from, to]. Only the environment class declared last is kept,
// so when it was declared at from or later any class the model allows is read as the one
// the operator was in. known is false when the history does not cover the heights.
func (k Keeper) WorkerOrderPaused(ctx context.Context, modelID []byte, operator string, earliestSubmitHeight, from, to uint64) (paused, known bool, err error) {
	free := withoutGas(ctx)
	raw, err := k.addressCodec.StringToBytes(operator)
	if err != nil {
		return false, false, err
	}
	declared, err := k.V1C3.EnvClass.Get(free, raw)
	if err != nil && !errIsNotFound(err) {
		return false, false, err
	}
	envs := []string{declared.EnvClassId}
	if declared.DeclaredHeight >= from {
		hub, ok := k.v1Hub()
		if !ok {
			return false, false, nil
		}
		config, _, err := hub.GetModelAuditConfig(free, modelID)
		if err != nil {
			return false, false, err
		}
		envs = append(envs, config.AllowedEnvClassIds...)
	}
	for _, env := range envs {
		if paused, known, err = k.ModelEnvPausedForOrder(free, modelID, env, earliestSubmitHeight, from, to); err != nil || !known || paused {
			return paused, known, err
		}
	}
	return false, true, nil
}

func (k Keeper) exportDispatchLimits(ctx context.Context, genesis *types.GenesisState) (err error) {
	if genesis.DispatchLimitTerms, err = k.storedDispatchLimitTerms(ctx); err != nil {
		return err
	}
	genesis.ModelEnvPauseHistories, err = collectMapValues(ctx, k.ModelEnvPauses)
	return err
}

func (k Keeper) initDispatchLimits(ctx context.Context, genesis types.GenesisState) error {
	for _, row := range genesis.ModelEnvPauseHistories {
		if err := k.ModelEnvPauses.Set(ctx, v1BacklogKey(row.ModelId, row.EnvClassId), row); err != nil {
			return err
		}
	}
	return k.setDispatchLimitTerms(ctx, genesis.DispatchLimitTerms)
}
