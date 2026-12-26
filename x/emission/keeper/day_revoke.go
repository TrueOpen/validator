package keeper

import (
	"context"
	"errors"
	"fmt"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/emission/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// RevokeOrderFlow takes back what OnOrderFinal recorded for an order that should
// not have earned emission. flow is the recorded one, without checker fees: the
// Checkers did their work. The model and the payer are not checked again. On an
// error nothing is written. The caller revokes an order once.
//
// While the day is open the flow is subtracted. Once it is closed the weights
// stay, so nobody else's part changes, and the GPU node and the gateway owe what
// the order earned them. A debt is collected from their next rewards into the
// vault.
func (k Keeper) RevokeOrderFlow(ctx context.Context, flow types.OrderFlow) error {
	if !k.Enabled(ctx) {
		return types.ErrDisabled
	}
	if err := flow.Validate(); err != nil {
		return types.ErrInvalidRequest.Wrap(err.Error())
	}
	if len(flow.CheckerFees) != 0 || flow.Basis == types.DispatchBasisCommercial || flow.ComputeAmount == 0 {
		return types.ErrInvalidRequest.Wrap("only an order that earned emission can be revoked, without its checker fees")
	}
	return isolated(ctx, func(ctx context.Context) error { return k.revokeFlow(ctx, flow) })
}

func (k Keeper) revokeFlow(ctx context.Context, flow types.OrderFlow) error {
	record, err := k.DayRecords.Get(ctx, flow.Day)
	if errors.Is(err, collections.ErrNotFound) {
		return types.ErrDayNotFound.Wrapf("day %d", flow.Day)
	}
	if err != nil {
		return err
	}
	expired, err := k.sweepState(ctx, expirySweep)
	if err != nil {
		return err
	}
	if flow.Day < expired.Day {
		return types.ErrDayNotFound.Wrapf("the rewards of day %d have expired", flow.Day)
	}
	modelRow := collections.Join(flow.Day, modelKey(flow.ModelID, flow.ProfileVersion))
	model, err := k.DayModelFlows.Get(ctx, modelRow)
	if errors.Is(err, collections.ErrNotFound) {
		return types.ErrInvalidRequest.Wrap("the model has no flow on the day")
	}
	if err != nil {
		return err
	}
	open := record.Status == types.DayStatus_DAY_STATUS_OPEN
	for _, part := range []struct {
		payee  sdk.AccAddress
		role   types.RewardRole
		weight uint64
	}{
		{flow.Worker, types.RewardRole_REWARD_ROLE_INFERENCE, flow.InferenceFee},
		{flow.Gateway, types.RewardRole_REWARD_ROLE_GATEWAY, flow.ComputeAmount},
	} {
		if part.weight == 0 {
			continue
		}
		if open {
			err = k.subtractWeight(ctx, &model, part.payee, part.role, part.weight)
		} else {
			err = k.oweReward(ctx, model, part.payee, part.role, part.weight)
		}
		if err != nil {
			return err
		}
	}
	if !open {
		return nil
	}
	if err := subtractAmount(&model.Amount, flow.ComputeAmount); err != nil {
		return err
	}
	if err := k.DayModelFlows.Set(ctx, modelRow, model); err != nil {
		return err
	}
	return k.subtractDispatchFlow(ctx, flow)
}

func subtractAmount(amount *shared.Amount, value uint64) error {
	current, err := shared.ParseAmount(*amount)
	if err != nil {
		return err
	}
	if value > current {
		return types.ErrInvalidRequest.Wrapf("%d exceeds the recorded %d", value, current)
	}
	*amount = shared.NewAmount(current - value)
	return nil
}

func (k Keeper) weightRow(ctx context.Context, model types.DayModelFlow, payee sdk.AccAddress, role types.RewardRole) (collections.Quad[uint64, ModelKey, string, uint32], types.DayPayeeWeight, error) {
	address, err := k.addressCodec.BytesToString(payee)
	key := collections.Join4(model.Day, modelKey(model.ModelId, model.ProfileVersion), address, uint32(role))
	if err != nil {
		return key, types.DayPayeeWeight{}, err
	}
	row, err := k.DayPayeeWeights.Get(ctx, key)
	if errors.Is(err, collections.ErrNotFound) {
		err = types.ErrInvalidRequest.Wrapf("%s has no %s row on day %d", address, role, model.Day)
	}
	return key, row, err
}

func (k Keeper) subtractWeight(ctx context.Context, model *types.DayModelFlow, payee sdk.AccAddress, role types.RewardRole, weight uint64) error {
	key, row, err := k.weightRow(ctx, *model, payee, role)
	if err != nil {
		return err
	}
	total := &model.GpuTotalWeight
	if role == types.RewardRole_REWARD_ROLE_GATEWAY {
		total = &model.GatewayTotalWeight
	}
	if weight > row.Weight || weight > *total {
		return types.ErrInvalidRequest.Wrapf("weight %d exceeds the recorded %d", weight, row.Weight)
	}
	row.Weight -= weight
	*total -= weight
	return k.DayPayeeWeights.Set(ctx, key, row)
}

func (k Keeper) subtractDispatchFlow(ctx context.Context, flow types.OrderFlow) error {
	gateway, err := k.addressCodec.BytesToString(flow.Gateway)
	if err != nil {
		return err
	}
	worker, err := k.addressCodec.BytesToString(flow.Worker)
	if err != nil {
		return err
	}
	key := collections.Join4(flow.Day, gateway, modelKey(flow.ModelID, flow.ProfileVersion), worker)
	row, err := k.DayDispatchFlows.Get(ctx, key)
	if errors.Is(err, collections.ErrNotFound) {
		return types.ErrInvalidRequest.Wrap("the gateway sent the node nothing on the day")
	}
	if err != nil {
		return err
	}
	if err := subtractAmount(&row.Amount, flow.ComputeAmount); err != nil {
		return err
	}
	if err := subtractAmount(&row.InferenceAmount, flow.InferenceFee); err != nil {
		return err
	}
	return k.DayDispatchFlows.Set(ctx, key, row)
}

// oweReward books what weight earned a payee on a closed day as its debt. A
// forfeited row earned nothing.
func (k Keeper) oweReward(ctx context.Context, model types.DayModelFlow, payee sdk.AccAddress, role types.RewardRole, weight uint64) error {
	_, row, err := k.weightRow(ctx, model, payee, role)
	if err != nil || row.Forfeited {
		return err
	}
	if weight > row.Weight {
		return types.ErrInvalidRequest.Wrapf("weight %d exceeds the recorded %d", weight, row.Weight)
	}
	earned, err := weightShare(model, row)
	if err != nil {
		return err
	}
	// Rounded down, the debts of all orders of a row stay within what it earned.
	owed, err := types.ShareOf(earned, weight, row.Weight)
	if err != nil || owed == 0 {
		return err
	}
	debt, err := k.rewardDebt(ctx, row.PayeeAddress)
	if err != nil {
		return err
	}
	sum, overflow := shared.CheckedAddUint64(debt, owed)
	if overflow {
		return fmt.Errorf("the debt of %s overflows", row.PayeeAddress)
	}
	return k.RewardDebts.Set(ctx, row.PayeeAddress, sum)
}

func (k Keeper) rewardDebt(ctx context.Context, payee string) (uint64, error) {
	debt, err := k.RewardDebts.Get(ctx, payee)
	if errors.Is(err, collections.ErrNotFound) {
		return 0, nil
	}
	return debt, err
}

// collectDebt moves up to amount of a payee's reward into the vault for its debt
// and returns how much it took.
func (k Keeper) collectDebt(ctx context.Context, day uint64, payee string, role types.RewardRole, amount uint64) (uint64, error) {
	debt, err := k.rewardDebt(ctx, payee)
	if err != nil {
		return 0, err
	}
	taken := min(debt, amount)
	if taken == 0 {
		return 0, nil
	}
	if taken == debt {
		err = k.RewardDebts.Remove(ctx, payee)
	} else {
		err = k.RewardDebts.Set(ctx, payee, debt-taken)
	}
	if err != nil {
		return 0, err
	}
	return taken, k.forfeitToVault(ctx, day, payee, role, taken)
}
