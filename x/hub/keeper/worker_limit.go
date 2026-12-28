package keeper

import (
	"context"
	"errors"
	"fmt"

	"cosmossdk.io/collections"
	storetypes "cosmossdk.io/store/types"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/hub/types"
)

// This file keeps WorkerLimitHistoryState. A bond row and a quota row each have one
// writer at run time, and both go through withWorkerLimits. What changes a limit
// without such a write is derived when the row is next written or read: the epoch
// a deposit comes into force in, the next settlement period and the parameters by
// height, the end of bootstrap funds by comparing them with the value last seen.
//
// It costs no gas. The work per write is bounded, and gas_used is part of the
// block results, so a protocol message costs the same whether a row is kept or not.

// SetSettlementPeriods is called once while the app is built. Without it no order
// quota counts as set.
func (k Keeper) SetSettlementPeriods(periods types.SettlementPeriodReader) {
	k.economics.periods = periods
}

func ungasedContext(ctx context.Context) context.Context {
	return sdk.WrapSDKContext(sdk.UnwrapSDKContext(ctx).WithGasMeter(storetypes.NewInfiniteGasMeter()))
}

// workerLimitStart returns the height the history began at, false while it is off.
func (k Keeper) workerLimitStart(ctx context.Context) (params types.HubParamsV2, height uint64, on bool, err error) {
	params, err = k.Params.Get(ctx)
	if errors.Is(err, collections.ErrNotFound) {
		return params, 0, false, nil
	}
	if err != nil {
		return params, 0, false, err
	}
	height = sdkContextHeight(sdk.UnwrapSDKContext(ctx))
	start := params.WorkerLimitHistoryStartHeight
	return params, height, start != 0 && height >= start, nil
}

// withWorkerLimits runs a write to the bond row or a quota row of operator and
// records the limits before and after it.
func (k Keeper) withWorkerLimits(ctx context.Context, operator string, write func() error) error {
	free := ungasedContext(ctx)
	params, height, on, err := k.workerLimitStart(free)
	if err != nil {
		return err
	}
	if !on {
		return write()
	}
	// The advanced row is stored before the write, because a write may lead to
	// another one of the same operator.
	row, _, err := k.advancedWorkerLimits(free, params, operator, height, true)
	if err != nil {
		return err
	}
	if err := k.WorkerLimitHistory.Set(free, operator, row); err != nil {
		return err
	}
	if err := write(); err != nil {
		return err
	}
	if row, err = k.WorkerLimitHistory.Get(free, operator); errors.Is(err, collections.ErrNotFound) {
		return nil
	} else if err != nil {
		return err
	}
	source, err := k.workerLimitSource(free, params, operator, height, height)
	if err != nil {
		return err
	}
	if !types.IsCandidateEligibleBondStatus(source.Bond.Status) && source.Bond.Status != types.ServiceBondStatusUnbonding {
		// The node left. Its bond row then says that it has no bond.
		return k.WorkerLimitHistory.Remove(free, operator)
	}
	if err := row.Observe(source, height); err != nil {
		return err
	}
	row.OperatorAddress = ""
	return k.WorkerLimitHistory.Set(free, operator, row)
}

// noteBootstrapRenewed is called when the bootstrap funds of operator changed, before
// the write that follows. Funds that are not less than before may have ended and come
// back since the last update, so they count as gone in between.
func (k Keeper) noteBootstrapRenewed(ctx context.Context, operator string) error {
	free := ungasedContext(ctx)
	params, _, on, err := k.workerLimitStart(free)
	if err != nil || !on {
		return err
	}
	row, err := k.WorkerLimitHistory.Get(free, operator)
	if errors.Is(err, collections.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	usable, err := k.usableBootstrap(free, operator)
	if err != nil || row.BootstrapValue == 0 || usable < row.BootstrapValue || row.SinceHeight != params.WorkerLimitHistoryStartHeight {
		return err
	}
	row.BootstrapValue = 0
	return k.WorkerLimitHistory.Set(free, operator, row)
}

// advancedWorkerLimits returns the row up to height, without storing it, and what
// holds now. writing says that a write to the operator follows.
func (k Keeper) advancedWorkerLimits(ctx context.Context, params types.HubParamsV2, operator string, height uint64, writing bool) (types.WorkerLimitHistoryState, types.WorkerLimitSource, error) {
	since := params.WorkerLimitHistoryStartHeight
	row, err := k.WorkerLimitHistory.Get(ctx, operator)
	missing := errors.Is(err, collections.ErrNotFound)
	if err != nil && !missing {
		return row, types.WorkerLimitSource{}, err
	}
	missing = missing || row.SinceHeight != since || row.UpdatedHeight > height
	source, err := k.workerLimitSource(ctx, params, operator, max(since, types.WorkerLimitWindowStart(height)), height)
	if err != nil {
		return row, source, err
	}
	now := source.Bootstrap
	if missing {
		row = types.NewWorkerLimitHistory("", since, height, source.Bond)
		if writing {
			// The funds may have changed just before this first write, and what they
			// were is not known. Without a write they are what they were all along.
			source.Bootstrap = 0
		}
	} else if now != 0 {
		source.Bootstrap = row.BootstrapValue
	}
	// Funds that are gone may have ended at any height since the last update, so they
	// count as gone all along. Any smaller change is part of a write in this block.
	if err := row.Advance(source, height); err != nil {
		return row, source, err
	}
	row.OperatorAddress = ""
	source.Bootstrap = now
	return row, source, nil
}

func (k Keeper) workerLimitSource(ctx context.Context, params types.HubParamsV2, operator string, from, to uint64) (types.WorkerLimitSource, error) {
	source := types.WorkerLimitSource{Used: func(period uint64) (uint64, error) {
		row, _, err := k.readWorkerQuota(ctx, operator, period)
		if err != nil {
			return 0, err
		}
		return saturatingAdd(row.ReservedValue, row.SettledValue), nil
	}}
	var err error
	if source.Bond, _, err = k.loadServiceBond(ctx, operator); err != nil {
		return source, err
	}
	if source.Bootstrap, err = k.usableBootstrap(ctx, operator); err != nil {
		return source, err
	}
	if source.Terms, err = k.workerLimitTerms(ctx, params); err != nil {
		return source, err
	}
	if k.economics.periods == nil {
		source.Periods = []types.SettlementPeriodStart{{Height: from, Unset: true}}
		return source, nil
	}
	source.Periods, err = k.economics.periods.SettlementPeriodStarts(ctx, params.WorkerLimitHistoryStartHeight, from, to)
	return source, err
}

// workerLimitTerms returns the parameter rows since the history began. Without a
// change there are none, and the parameters in force held all along.
func (k Keeper) workerLimitTerms(ctx context.Context, params types.HubParamsV2) ([]types.WorkerLimitTermsState, error) {
	rows, err := k.storedWorkerLimitTerms(ctx)
	if err != nil {
		return nil, err
	}
	since := params.WorkerLimitHistoryStartHeight
	for len(rows) > 0 && rows[0].Height < since {
		rows = rows[1:]
	}
	if len(rows) == 0 {
		rows = []types.WorkerLimitTermsState{types.NewWorkerLimitTerms(params, since)}
	}
	return rows, nil
}

func (k Keeper) storedWorkerLimitTerms(ctx context.Context) ([]types.WorkerLimitTermsState, error) {
	iter, err := k.WorkerLimitTerms.Iterate(ctx, nil)
	if err != nil {
		return nil, err
	}
	return iter.Values()
}

func (k Keeper) setWorkerLimitTerms(ctx context.Context, rows []types.WorkerLimitTermsState) error {
	if err := k.WorkerLimitTerms.Clear(ctx, nil); err != nil {
		return err
	}
	for i, row := range rows {
		if err := k.WorkerLimitTerms.Set(ctx, uint64(i), row); err != nil {
			return err
		}
	}
	return nil
}

// noteWorkerLimitTerms records a change of the parameters that limit orders. An
// upgrade that writes such a parameter itself has to call it too, or move
// worker_limit_history_start_height so that the history begins anew.
func (k Keeper) noteWorkerLimitTerms(ctx context.Context, current, next types.HubParamsV2, height uint64) error {
	since := next.WorkerLimitHistoryStartHeight
	if since == 0 || height < since {
		return nil
	}
	before, after := types.NewWorkerLimitTerms(current, since), types.NewWorkerLimitTerms(next, height)
	if before.SameLimits(after) {
		return nil
	}
	free := ungasedContext(ctx)
	rows, err := k.storedWorkerLimitTerms(free)
	if err != nil {
		return err
	}
	rows, err = types.AppendLimitTerms(rows, since, height, before, after, func(row types.WorkerLimitTermsState) uint64 { return row.Height })
	if err != nil {
		return types.ErrLimitExceeded.Wrap(err.Error())
	}
	return k.setWorkerLimitTerms(free, rows)
}

// WorkerLimitsBetween returns the tightest limits of operator over [from, to], rounded
// out to whole ranges of heights. known is false when the history does not cover
// them. It writes nothing.
func (k Keeper) WorkerLimitsBetween(ctx context.Context, operator string, from, to uint64) (limits types.WorkerLimits, known bool, err error) {
	free := ungasedContext(ctx)
	params, height, on, err := k.workerLimitStart(free)
	if err != nil || !on || from > to || to > height || from < max(params.WorkerLimitHistoryStartHeight, types.WorkerLimitWindowStart(height)) {
		return types.WorkerLimits{}, false, err
	}
	row, source, err := k.advancedWorkerLimits(free, params, operator, height, false)
	if err != nil {
		return types.WorkerLimits{}, false, err
	}
	if err := row.Observe(source, height); err != nil {
		return types.WorkerLimits{}, false, err
	}
	limits = row.Between(from, to)
	limits.Terms = types.LimitTermsBetween(source.Terms, from, to, func(row types.WorkerLimitTermsState) uint64 { return row.Height })
	return limits, true, nil
}

func (k Keeper) exportWorkerLimits(ctx context.Context, genesis *types.GenesisState) error {
	iter, err := k.WorkerLimitHistory.Iterate(ctx, nil)
	if err != nil {
		return err
	}
	defer iter.Close()
	for ; iter.Valid(); iter.Next() {
		entry, err := iter.KeyValue()
		if err != nil {
			return err
		}
		entry.Value.OperatorAddress = entry.Key
		genesis.WorkerLimitHistories = append(genesis.WorkerLimitHistories, entry.Value)
	}
	genesis.WorkerLimitTerms, err = k.storedWorkerLimitTerms(ctx)
	return err
}

func (k Keeper) importWorkerLimits(ctx context.Context, genesis types.GenesisState) error {
	for _, row := range genesis.WorkerLimitHistories {
		_, operator, err := k.requireCanonicalAddress("worker limit history operator_address", row.OperatorAddress)
		if err != nil || operator != row.OperatorAddress {
			return fmt.Errorf("worker limit history operator_address %q is not canonical", row.OperatorAddress)
		}
		row.OperatorAddress = ""
		if err := k.WorkerLimitHistory.Set(ctx, operator, row); err != nil {
			return err
		}
	}
	return k.setWorkerLimitTerms(ctx, genesis.WorkerLimitTerms)
}
