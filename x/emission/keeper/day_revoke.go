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
// Checkers did their work. atFault is the worker or the gateway of it, whichever
// cheated. The model and the payer are not checked again. On an error nothing is
// written. The caller revokes an order once.
//
// While the day is open the flow is subtracted. Once it is closed the weights
// stay, so nobody else's part changes. Before the day is minted, what the order
// earned the GPU node and the gateway is taken out of those two rewards. After
// that only the one at fault owes its part, and its next rewards pay for it.
// All of it goes to the vault.
func (k Keeper) RevokeOrderFlow(ctx context.Context, flow types.OrderFlow, atFault sdk.AccAddress) error {
	if !k.Enabled(ctx) {
		return types.ErrDisabled
	}
	if err := flow.Validate(); err != nil {
		return types.ErrInvalidRequest.Wrap(err.Error())
	}
	if len(flow.CheckerFees) != 0 || flow.Basis == types.DispatchBasisCommercial || flow.ComputeAmount == 0 {
		return types.ErrInvalidRequest.Wrap("only an order that earned emission can be revoked, without its checker fees")
	}
	if len(atFault) == 0 || (!atFault.Equals(flow.Worker) && !atFault.Equals(flow.Gateway)) {
		return types.ErrInvalidRequest.Wrap("the one at fault must be the worker or the gateway of the order")
	}
	return isolated(ctx, func(ctx context.Context) error { return k.revokeFlow(ctx, flow, atFault) })
}

func (k Keeper) revokeFlow(ctx context.Context, flow types.OrderFlow, atFault sdk.AccAddress) error {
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
		switch {
		case open:
			err = k.subtractWeight(ctx, &model, part.payee, part.role, part.weight)
		case record.Status == types.DayStatus_DAY_STATUS_PUBLISHED:
			err = k.oweReward(ctx, model, part.payee, part.role, part.weight, flow.Day, part.role)
		case part.payee.Equals(atFault):
			err = k.oweReward(ctx, model, part.payee, part.role, part.weight, 0, 0)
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

// oweReward books what weight earned a payee on a closed day as its debt, to be
// taken from the reward of fromDay and fromRole, or from any if both are 0. A
// forfeited row earned nothing.
func (k Keeper) oweReward(ctx context.Context, model types.DayModelFlow, payee sdk.AccAddress, role types.RewardRole, weight, fromDay uint64, fromRole types.RewardRole) error {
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
	debt, err := k.rewardDebt(ctx, row.PayeeAddress, fromDay, fromRole)
	if err != nil {
		return err
	}
	sum, overflow := shared.CheckedAddUint64(debt, owed)
	if overflow {
		return fmt.Errorf("the debt of %s overflows", row.PayeeAddress)
	}
	return k.RewardDebts.Set(ctx, collections.Join3(row.PayeeAddress, fromDay, uint32(fromRole)), sum)
}

func (k Keeper) rewardDebt(ctx context.Context, payee string, day uint64, role types.RewardRole) (uint64, error) {
	debt, err := k.RewardDebts.Get(ctx, collections.Join3(payee, day, uint32(role)))
	if errors.Is(err, collections.ErrNotFound) {
		return 0, nil
	}
	return debt, err
}

// collectDebt moves up to amount of a payee's reward into the vault for its
// debts and returns how much it took: first what is owed from this very reward,
// then what is owed from any.
func (k Keeper) collectDebt(ctx context.Context, day uint64, payee string, role types.RewardRole, amount uint64) (uint64, error) {
	own, err := k.rewardDebt(ctx, payee, day, role)
	if err != nil {
		return 0, err
	}
	taken := min(own, amount)
	if own != 0 {
		// What a reward forfeited since then cannot cover is not owed elsewhere.
		if err := k.RewardDebts.Remove(ctx, collections.Join3(payee, day, uint32(role))); err != nil {
			return 0, err
		}
	}
	debt, err := k.rewardDebt(ctx, payee, 0, 0)
	if err != nil {
		return 0, err
	}
	if part := min(debt, amount-taken); part != 0 {
		taken += part
		key := collections.Join3(payee, uint64(0), uint32(0))
		if part == debt {
			err = k.RewardDebts.Remove(ctx, key)
		} else {
			err = k.RewardDebts.Set(ctx, key, debt-part)
		}
		if err != nil {
			return 0, err
		}
	}
	return taken, k.forfeitToVault(ctx, day, payee, role, taken)
}
