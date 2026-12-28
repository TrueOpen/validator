package keeper

import (
	"context"
	"errors"
	"fmt"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/internal/blockstep"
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
//
// The two moments differ on purpose. An order that does not stand produces no
// emission, so before the mint neither side is given any for it. That is no
// penalty, and the honest side loses nothing it was paid. After the mint the
// honest side keeps what it was paid in good faith, and only the one judged to
// have cheated pays back.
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
	return blockstep.Run(ctx, func(ctx context.Context) error { return k.revokeFlow(ctx, flow, atFault) })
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
	// Exclusions belong to a day that has ended. Its next block computes all of them
	// again, without the order.
	if today, ok := ledgerDay(ctx); open && ok && flow.Day < today {
		if err := k.takeBackExclusions(ctx, flow, &model); err != nil {
			return err
		}
		if err := k.ConcentrationCursor.Remove(ctx); err != nil {
			return err
		}
		if err := k.CheckFeeCursor.Remove(ctx); err != nil {
			return err
		}
		if err := k.restartRewardCap(ctx); err != nil {
			return err
		}
	}
	for _, part := range []struct {
		payee  sdk.AccAddress
		role   types.RewardRole
		weight uint64
	}{
		{flow.Worker, types.RewardRole_REWARD_ROLE_INFERENCE, flow.InferenceFee},
		{flow.Gateway, types.RewardRole_REWARD_ROLE_GATEWAY, flow.GatewayWeight()},
	} {
		if part.weight == 0 {
			continue
		}
		switch {
		case open:
			err = k.subtractWeight(ctx, &model, part.payee, part.role, part.weight)
		case record.Status == types.DayStatus_DAY_STATUS_PUBLISHED:
			err = k.revokeReward(ctx, model, part.payee, part.role, part.weight)
		case part.payee.Equals(atFault):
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
	if err := k.subtractDispatchFlow(ctx, flow); err != nil {
		return err
	}
	return k.DayModelFlows.Set(ctx, modelRow, model)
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
	row.GatewayAmount = gatewayAmount(row)
	if err := subtractAmount(&row.GatewayAmount, flow.GatewayWeight()); err != nil {
		return err
	}
	if err := subtractAmount(&row.Amount, flow.ComputeAmount); err != nil {
		return err
	}
	if err := subtractAmount(&row.InferenceAmount, flow.InferenceFee); err != nil {
		return err
	}
	if err := k.subtractRecordDay(ctx, flow, worker); err != nil {
		return err
	}
	if err := k.addWorkerDayFlow(ctx, flow.Day, worker, flow.ComputeAmount, 0); err != nil {
		return err
	}
	return k.DayDispatchFlows.Set(ctx, key, row)
}

// earnedByWeight is what weight earned a payee on a closed day. A forfeited row
// earned nothing. Rounded down, the parts of all orders of a row stay within it.
func (k Keeper) earnedByWeight(ctx context.Context, model types.DayModelFlow, payee sdk.AccAddress, role types.RewardRole, weight uint64) (address string, earned uint64, err error) {
	_, row, err := k.weightRow(ctx, model, payee, role)
	if err != nil || row.Forfeited {
		return row.PayeeAddress, 0, err
	}
	if weight > row.Weight {
		return "", 0, types.ErrInvalidRequest.Wrapf("weight %d exceeds the recorded %d", weight, row.Weight)
	}
	share, err := weightShare(model, row)
	if err != nil {
		return "", 0, err
	}
	earned, err = types.ShareOf(share, weight, row.Weight)
	return row.PayeeAddress, earned, err
}

// revokeReward takes what weight earned out of a reward that is not minted yet.
// The amount waits in the balance row of the reward, as amount and
// expired_amount, until the first touch moves it to the vault. No other row has
// an expired_amount, since expiry removes the row.
func (k Keeper) revokeReward(ctx context.Context, model types.DayModelFlow, payee sdk.AccAddress, role types.RewardRole, weight uint64) error {
	address, earned, err := k.earnedByWeight(ctx, model, payee, role, weight)
	if err != nil || earned == 0 {
		return err
	}
	before, err := k.revokedPart(ctx, model.Day, address, role)
	if err != nil {
		return err
	}
	total, overflow := shared.CheckedAddUint64(before, earned)
	if overflow {
		return fmt.Errorf("the revoked part of %s overflows", address)
	}
	return k.RewardBalances.Set(ctx, collections.Join3(model.Day, address, uint32(role)), types.RewardBalance{
		Day: model.Day, PayeeAddress: address, Role: role, Amount: shared.NewAmount(total), ExpiredAmount: shared.NewAmount(total),
		ConvertedAmount: zeroAmount, CompoundedAmount: zeroAmount, ClaimedAmount: zeroAmount,
	})
}

func (k Keeper) revokedPart(ctx context.Context, day uint64, payee string, role types.RewardRole) (uint64, error) {
	row, err := k.RewardBalances.Get(ctx, collections.Join3(day, payee, uint32(role)))
	if errors.Is(err, collections.ErrNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return shared.ParseAmount(row.ExpiredAmount)
}

// oweReward books what weight earned a payee as its debt.
func (k Keeper) oweReward(ctx context.Context, model types.DayModelFlow, payee sdk.AccAddress, role types.RewardRole, weight uint64) error {
	address, earned, err := k.earnedByWeight(ctx, model, payee, role, weight)
	if err != nil || earned == 0 {
		return err
	}
	debt, err := k.rewardDebt(ctx, address)
	if err != nil {
		return err
	}
	total, overflow := shared.CheckedAddUint64(debt, earned)
	if overflow {
		return fmt.Errorf("the debt of %s overflows", address)
	}
	return k.setDebt(ctx, model.Day, address, earned, 0, total)
}

func (k Keeper) rewardDebt(ctx context.Context, payee string) (uint64, error) {
	debt, err := k.RewardDebts.Get(ctx, payee)
	if errors.Is(err, collections.ErrNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return shared.ParseAmount(debt.Amount)
}

func (k Keeper) setDebt(ctx context.Context, day uint64, payee string, added, collected, outstanding uint64) error {
	var err error
	if outstanding == 0 {
		err = k.RewardDebts.Remove(ctx, payee)
	} else {
		err = k.RewardDebts.Set(ctx, payee, types.RewardDebt{PayeeAddress: payee, Amount: shared.NewAmount(outstanding)})
	}
	if err != nil {
		return err
	}
	return sdk.UnwrapSDKContext(ctx).EventManager().EmitTypedEvent(&types.EventRewardDebtChanged{
		PayeeAddress: payee, Day: day, Added: shared.NewAmount(added), Collected: shared.NewAmount(collected), Outstanding: shared.NewAmount(outstanding),
	})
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
	if err := k.setDebt(ctx, day, payee, 0, taken, debt-taken); err != nil {
		return 0, err
	}
	return taken, k.forfeitToVault(ctx, day, payee, role, taken)
}
