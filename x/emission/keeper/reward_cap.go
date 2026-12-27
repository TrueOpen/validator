package keeper

import (
	"context"
	"fmt"
	"strconv"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/emission/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

type payeeRowKey = collections.Quad[uint64, ModelKey, string, uint32]

// operatorDay is what one operator earns of the GPU node pools of a day.
type operatorDay struct {
	keys   []payeeRowKey
	rows   []types.DayPayeeWeight
	reward uint64
}

// capDailyRewards bounds the INFERENCE and CHECKER reward of each operator over all
// models by a part of its bond. It takes the weight above the limit out of the rows and the models, lowers the
// amounts of the models in proportion, so that nobody else's part changes, and returns
// what is left over. Order fees are not affected. The caller stores the models.
func (k Keeper) capDailyRewards(ctx context.Context, record types.DayRecord, models []types.DayModelFlow) (uint64, error) {
	if record.Params.OperatorDailyRewardBpsOfBond == 0 {
		return 0, nil
	}
	byKey := make(map[string]*types.DayModelFlow, len(models))
	amounts, held := make([]uint64, len(models)), uint64(0)
	for i := range models {
		var err error
		if amounts[i], err = shared.ParseAmount(models[i].GpuAmount); err != nil {
			return 0, err
		}
		byKey[modelMapKey(models[i].ModelId, models[i].ProfileVersion)] = &models[i]
	}
	// Rounded up, so that the weight that stays never earns more than the limit.
	operators, order := map[string]*operatorDay{}, []string{}
	if err := k.DayPayeeWeights.Walk(ctx, collections.NewPrefixedQuadRange[uint64, ModelKey, string, uint32](record.Day),
		func(key payeeRowKey, row types.DayPayeeWeight) (bool, error) {
			if row.Role != types.RewardRole_REWARD_ROLE_INFERENCE && row.Role != types.RewardRole_REWARD_ROLE_CHECKER {
				return false, nil
			}
			model := byKey[modelMapKey(row.ModelId, row.ProfileVersion)]
			if model == nil || row.ExcludedWeight > row.Weight {
				return false, fmt.Errorf("the %s row of %s does not fit its model", row.Role, row.PayeeAddress)
			}
			amount, err := shared.ParseAmount(model.GpuAmount)
			if err != nil {
				return false, err
			}
			reward, err := types.ShareOfRoundedUp(amount, row.Weight-row.ExcludedWeight, model.GpuTotalWeight)
			if err != nil || reward == 0 {
				return false, err
			}
			operator := operators[row.PayeeAddress]
			if operator == nil {
				operator = &operatorDay{}
				operators[row.PayeeAddress] = operator
				order = append(order, row.PayeeAddress)
			}
			operator.keys, operator.rows = append(operator.keys, key), append(operator.rows, row)
			operator.reward = shared.SaturatingAddUint64(operator.reward, reward)
			return false, nil
		}); err != nil {
		return 0, err
	}

	capped, windows := 0, map[string]*shareWindow{}
	for _, address := range order {
		operator := operators[address]
		bond, known, err := k.bondOfDay(ctx, record.Day, address, operator.keys, windows)
		if err != nil {
			return 0, err
		}
		limit := record.Params.DailyRewardLimit(bond)
		if !known || operator.reward <= limit {
			continue
		}
		capped++
		for i, row := range operator.rows {
			weight := row.Weight - row.ExcludedWeight
			kept, err := types.ShareOf(weight, limit, operator.reward)
			if err != nil {
				return 0, err
			}
			row.CappedWeight = weight - kept
			byKey[modelMapKey(row.ModelId, row.ProfileVersion)].CappedGpuWeight += row.CappedWeight
			if err := k.DayPayeeWeights.Set(ctx, operator.keys[i], row); err != nil {
				return 0, err
			}
		}
	}
	if capped == 0 {
		return 0, nil
	}
	for i := range models {
		if models[i].CappedGpuWeight == 0 {
			continue
		}
		left, err := types.ShareOf(amounts[i], models[i].GpuTotalWeight-models[i].CappedGpuWeight, models[i].GpuTotalWeight)
		if err != nil {
			return 0, err
		}
		models[i].GpuAmount = shared.NewAmount(left)
		held += amounts[i] - left
	}
	sdk.UnwrapSDKContext(ctx).EventManager().EmitEvent(sdk.NewEvent(types.EventTypeDailyRewardCapped,
		sdk.NewAttribute(types.AttributeKeyDay, strconv.FormatUint(record.Day, 10)),
		sdk.NewAttribute(types.AttributeKeyOperators, strconv.Itoa(capped)),
		sdk.NewAttribute(sdk.AttributeKeyAmount, strconv.FormatUint(held, 10))))
	return held, nil
}

// bondOfDay is the bond the daily reward limit of an operator goes by: the largest one
// the reads of its models have. An operator without any has no such limit, as in
// workerLimits. windows keeps the window of each model.
func (k Keeper) bondOfDay(ctx context.Context, day uint64, operator string, rows []payeeRowKey, windows map[string]*shareWindow) (bond uint64, known bool, err error) {
	for _, row := range rows {
		name := modelMapKey(row.K2().K1(), row.K2().K2())
		window, cached := windows[name]
		if !cached {
			if window, err = k.shareWindowOf(ctx, day, row.K2()); err != nil {
				return 0, false, err
			}
			windows[name] = window
		}
		if window == nil {
			continue
		}
		found, has, err := k.largestBond(ctx, *window, operator)
		if err != nil {
			return 0, false, err
		}
		bond, known = max(bond, found), known || has
	}
	return bond, known, nil
}
