package keeper

import (
	"context"
	"errors"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/emission/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// OnOrderFinal records the flow of one final and paid order. On an error
// nothing is recorded; the caller logs it and pays the order all the same.
func (k Keeper) OnOrderFinal(ctx context.Context, flow types.OrderFlow) error {
	if !k.Enabled(ctx) {
		return types.ErrDisabled
	}
	if err := flow.Validate(); err != nil {
		return types.ErrInvalidRequest.Wrap(err.Error())
	}
	cacheCtx, write := sdk.UnwrapSDKContext(ctx).CacheContext()
	if err := k.recordFlow(cacheCtx, flow); err != nil {
		return err
	}
	write()
	return nil
}

func (k Keeper) recordFlow(ctx context.Context, flow types.OrderFlow) error {
	record, err := k.openDay(ctx)
	if err != nil {
		return err
	}
	if flow.Day != record.Day {
		return types.ErrDayNotOpen.Wrapf("flow of day %d on day %d", flow.Day, record.Day)
	}
	key := modelKey(flow.ModelID, flow.ProfileVersion)
	entry, err := k.Whitelist.Get(ctx, key)
	if errors.Is(err, collections.ErrNotFound) || (err == nil && entry.Status != types.WhitelistStatus_WHITELIST_STATUS_ACTIVE) {
		return nil
	}
	if err != nil {
		return err
	}
	payer, err := k.addressCodec.BytesToString(flow.Payer)
	if err != nil {
		return err
	}
	subsidy, err := k.SubsidyPayers.Has(ctx, payer)
	if err != nil {
		return err
	}
	// A commercial or subsidised order leaves no weight, that of its Checkers included.
	if flow.Basis == types.DispatchBasisCommercial || subsidy || (flow.ComputeAmount == 0 && len(flow.CheckerFees) == 0) {
		return nil
	}
	model, err := k.dayModelFlow(ctx, record.Day, key)
	if err != nil {
		return err
	}
	for _, fee := range flow.CheckerFees {
		if err := k.addPayeeWeight(ctx, &model, fee.Checker, types.RewardRole_REWARD_ROLE_CHECKER, fee.Amount); err != nil {
			return err
		}
		if err := k.recordCheckerBond(ctx, record.Day, fee.Checker); err != nil {
			return err
		}
	}
	if flow.ComputeAmount != 0 {
		if err := addToAmount(&model.Amount, flow.ComputeAmount); err != nil {
			return err
		}
		if err := k.addPayeeWeight(ctx, &model, flow.Worker, types.RewardRole_REWARD_ROLE_INFERENCE, flow.InferenceFee); err != nil {
			return err
		}
		if err := k.addPayeeWeight(ctx, &model, flow.Gateway, types.RewardRole_REWARD_ROLE_GATEWAY, flow.GatewayWeight()); err != nil {
			return err
		}
		if err := k.addDispatchFlow(ctx, record.Day, key, flow); err != nil {
			return err
		}
	}
	if err := k.addRecordDay(ctx, flow); err != nil {
		return err
	}
	return k.DayModelFlows.Set(ctx, collections.Join(record.Day, key), model)
}

// dayModelFlow returns the row of the model, or a new one. The limits of the
// day are filled in when it is closed: a set limit in an open row of a genesis
// file means that the model gate has a sample of it.
func (k Keeper) dayModelFlow(ctx context.Context, day uint64, key ModelKey) (types.DayModelFlow, error) {
	row, err := k.DayModelFlows.Get(ctx, collections.Join(day, key))
	if errors.Is(err, collections.ErrNotFound) {
		return types.DayModelFlow{
			Day: day, ModelId: key.K1(), ProfileVersion: key.K2(),
			Amount: zeroAmount, CountedAmount: zeroAmount, LowestPoolStake: zeroAmount, ModelCap: zeroAmount,
			ConcentrationExcludedAmount: zeroAmount, GpuAmount: zeroAmount, GatewayAmount: zeroAmount, MinPoolStake: zeroAmount,
		}, nil
	}
	return row, err
}

// addPayeeWeight adds to the payee's row and to the total of its pool in model,
// which the caller stores.
func (k Keeper) addPayeeWeight(ctx context.Context, model *types.DayModelFlow, payee sdk.AccAddress, role types.RewardRole, weight uint64) error {
	if weight == 0 {
		return nil
	}
	address, err := k.addressCodec.BytesToString(payee)
	if err != nil {
		return err
	}
	key := collections.Join4(model.Day, modelKey(model.ModelId, model.ProfileVersion), address, uint32(role))
	row, err := k.DayPayeeWeights.Get(ctx, key)
	if errors.Is(err, collections.ErrNotFound) {
		row = types.DayPayeeWeight{Day: model.Day, ModelId: model.ModelId, ProfileVersion: model.ProfileVersion, PayeeAddress: address, Role: role}
		err = k.indexPayee(ctx, row)
	}
	if err != nil {
		return err
	}
	total := &model.GpuTotalWeight
	if role == types.RewardRole_REWARD_ROLE_GATEWAY {
		total = &model.GatewayTotalWeight
	}
	var rowOverflow, totalOverflow bool
	row.Weight, rowOverflow = shared.CheckedAddUint64(row.Weight, weight)
	*total, totalOverflow = shared.CheckedAddUint64(*total, weight)
	if rowOverflow || totalOverflow {
		return types.ErrInvalidRequest.Wrap("the weights of the day overflow")
	}
	return k.DayPayeeWeights.Set(ctx, key, row)
}

// gatewayAmount is the gateway_amount of a row. A row written before the field
// existed has none: all of its amount counts for the gateway.
func gatewayAmount(row types.DayDispatchFlow) shared.Amount {
	if row.GatewayAmount.AtomicUnits == "" {
		return row.Amount
	}
	return row.GatewayAmount
}

func (k Keeper) addDispatchFlow(ctx context.Context, day uint64, model ModelKey, flow types.OrderFlow) error {
	gateway, err := k.addressCodec.BytesToString(flow.Gateway)
	if err != nil {
		return err
	}
	worker, err := k.addressCodec.BytesToString(flow.Worker)
	if err != nil {
		return err
	}
	key := collections.Join4(day, gateway, model, worker)
	row, err := k.DayDispatchFlows.Get(ctx, key)
	if errors.Is(err, collections.ErrNotFound) {
		if err := k.expectWorkerShares(ctx); err != nil {
			return err
		}
		row, err = types.DayDispatchFlow{
			Day: day, GatewayAddress: gateway, ModelId: flow.ModelID, ProfileVersion: flow.ProfileVersion, WorkerAddress: worker,
			Amount: zeroAmount, ExcludedAmount: zeroAmount, InferenceAmount: zeroAmount, GatewayAmount: zeroAmount,
		}, nil
	}
	if err != nil {
		return err
	}
	row.GatewayAmount = gatewayAmount(row)
	if err := addToAmount(&row.GatewayAmount, flow.GatewayWeight()); err != nil {
		return err
	}
	if err := addToAmount(&row.Amount, flow.ComputeAmount); err != nil {
		return err
	}
	if err := addToAmount(&row.InferenceAmount, flow.InferenceFee); err != nil {
		return err
	}
	if err := k.addWorkerDayFlow(ctx, day, worker, 0, flow.ComputeAmount); err != nil {
		return err
	}
	return k.DayDispatchFlows.Set(ctx, key, row)
}
