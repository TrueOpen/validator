package keeper

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"cosmossdk.io/collections"
	collcodec "cosmossdk.io/collections/codec"
	"cosmossdk.io/core/address"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/emission/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// maxRewardCapRowsPerBlock bounds the payee rows read per block for the daily reward
// limit. The rows of one operator are never divided.
const maxRewardCapRowsPerBlock = 4_096

type payeeRowKey = collections.Quad[uint64, ModelKey, string, uint32]

// cappedRoles share the GPU node pools, and one limit.
var cappedRoles = []types.RewardRole{types.RewardRole_REWARD_ROLE_INFERENCE, types.RewardRole_REWARD_ROLE_CHECKER}

// RewardCapStore is the progress of the daily reward limit of the day being closed. It
// is empty between two days. It has no place in genesis: after an import the day starts
// over and comes out the same.
type RewardCapStore struct {
	// CapCursor is the last DayPayeeWeight added to CapRewards.
	CapCursor collections.Item[payeeRowKey]
	// CapRewards is what each operator would earn on the day, until its limit is applied.
	CapRewards collections.Map[string, uint64]
	// CapSummed is set once CapRewards is complete: the day, and how many operators
	// were above their limit so far.
	CapSummed collections.Item[collections.Pair[uint64, uint64]]
	// CapModels is the weight taken out of each model so far.
	CapModels collections.Map[ModelKey, uint64]
}

func newRewardCapStore(sb *collections.SchemaBuilder, addressCodec address.Codec) RewardCapStore {
	return RewardCapStore{
		CapCursor: collections.NewItem(sb, types.CapCursorKey, "reward_cap_cursor", collcodec.KeyToValueCodec(
			collections.QuadKeyCodec(collections.Uint64Key, modelKeyCodec, shared.AddressStringKeyCodec{AddressCodec: addressCodec}, collections.Uint32Key))),
		CapRewards: collections.NewMap(sb, types.CapRewardsPrefix, "reward_cap_rewards", collections.StringKey, collections.Uint64Value),
		CapSummed: collections.NewItem(sb, types.CapSummedKey, "reward_cap_summed",
			collcodec.KeyToValueCodec(collections.PairKeyCodec(collections.Uint64Key, collections.Uint64Key))),
		CapModels: collections.NewMap(sb, types.CapModelsPrefix, "reward_cap_models", modelKeyCodec, collections.Uint64Value),
	}
}

// restartRewardCap has the limit of the day computed from the start.
func (s RewardCapStore) restartRewardCap(ctx context.Context) error {
	if err := s.CapCursor.Remove(ctx); err != nil {
		return err
	}
	return s.CapSummed.Remove(ctx)
}

// capDailyRewards bounds the INFERENCE and CHECKER reward of each operator over all
// models by a part of its bond. It takes the weight above the limit out of the rows and
// the models, lowers the amounts of the models in proportion, so that nobody else's part
// changes, and returns what is left over. Order fees are not affected. The caller stores
// the models.
//
// The limit belongs to the record day of the orders: each one has what the days closed
// before left of it. Without a limit the days are read all the same, since that is where
// the flow each record day used is kept.
//
// It reads a bounded number of rows per block. Until it is done the day stays open, and
// the caller comes back with the same models in the next block.
func (k Keeper) capDailyRewards(ctx context.Context, record types.DayRecord, models []types.DayModelFlow) (held uint64, done bool, err error) {
	amounts := make([]uint64, len(models))
	for i := range models {
		if amounts[i], err = shared.ParseAmount(models[i].GpuAmount); err != nil {
			return 0, false, err
		}
	}
	rows := maxRewardCapRowsPerBlock
	summed, err := optional(ctx, k.CapSummed)
	if err != nil {
		return 0, false, err
	}
	if summed == nil || summed.K1() != record.Day {
		if rows, done, err = k.sumOperatorRewards(ctx, record.Day, models, amounts, rows); err != nil || !done {
			return 0, false, err
		}
		start := collections.Join(record.Day, uint64(0))
		summed = &start
	}
	capped, done, err := k.capOperators(ctx, record, models, rows)
	if err != nil {
		return 0, false, err
	}
	capped += summed.K2()
	if !done {
		return 0, false, k.CapSummed.Set(ctx, collections.Join(record.Day, capped))
	}
	if err := k.CapSummed.Remove(ctx); err != nil {
		return 0, false, err
	}
	for i := range models {
		weight, err := k.CapModels.Get(ctx, modelKey(models[i].ModelId, models[i].ProfileVersion))
		if err != nil && !errors.Is(err, collections.ErrNotFound) {
			return 0, false, err
		}
		if models[i].CappedGpuWeight = weight; weight == 0 {
			continue
		}
		left, err := types.ShareOf(amounts[i], models[i].GpuTotalWeight-weight, models[i].GpuTotalWeight)
		if err != nil {
			return 0, false, err
		}
		models[i].GpuAmount = shared.NewAmount(left)
		held += amounts[i] - left
	}
	if capped == 0 {
		return 0, true, nil
	}
	sdk.UnwrapSDKContext(ctx).EventManager().EmitEvent(sdk.NewEvent(types.EventTypeDailyRewardCapped,
		sdk.NewAttribute(types.AttributeKeyDay, strconv.FormatUint(record.Day, 10)),
		sdk.NewAttribute(types.AttributeKeyOperators, strconv.FormatUint(capped, 10)),
		sdk.NewAttribute(sdk.AttributeKeyAmount, strconv.FormatUint(held, 10))))
	return held, true, k.CapModels.Clear(ctx, nil)
}

// sumOperatorRewards adds up what each operator would earn on the day. It returns how
// many of the rows are left for this block, and whether all of the day are read.
func (k Keeper) sumOperatorRewards(ctx context.Context, day uint64, models []types.DayModelFlow, amounts []uint64, rows int) (left int, done bool, err error) {
	cursor, err := optional(ctx, k.CapCursor)
	if err != nil {
		return 0, false, err
	}
	payees := new(collections.Range[payeeRowKey]).StartInclusive(collections.QuadPrefix[uint64, ModelKey, string, uint32](day))
	if cursor != nil && cursor.K1() == day {
		payees = payees.StartExclusive(*cursor)
	} else {
		// What a restart left behind goes first.
		removed, err := k.clearCapRewards(ctx, rows)
		if err != nil {
			return 0, false, err
		}
		if rows -= removed; rows == 0 {
			return 0, false, nil
		}
	}
	index := make(map[string]int, len(models))
	for i := range models {
		index[modelMapKey(models[i].ModelId, models[i].ProfileVersion)] = i
	}
	var last *payeeRowKey
	var again []payeeRowKey
	rewards, order := map[string]uint64{}, []string{}
	done = true
	if err := k.DayPayeeWeights.Walk(ctx, payees, func(key payeeRowKey, row types.DayPayeeWeight) (bool, error) {
		if key.K1() != day {
			return true, nil
		}
		if rows == 0 {
			done = false
			return true, nil
		}
		rows--
		last = &key
		if !slices.Contains(cappedRoles, row.Role) {
			return false, nil
		}
		if row.CappedWeight != 0 {
			again = append(again, key)
		}
		model, found := index[modelMapKey(row.ModelId, row.ProfileVersion)]
		if !found || row.ExcludedWeight > row.Weight {
			return false, fmt.Errorf("the %s row of %s does not fit its model", row.Role, row.PayeeAddress)
		}
		// Rounded up, so that the weight that stays never earns more than the limit.
		reward, err := types.ShareOfRoundedUp(amounts[model], row.Weight-row.ExcludedWeight, models[model].GpuTotalWeight)
		if err != nil || reward == 0 {
			return false, err
		}
		if _, known := rewards[row.PayeeAddress]; !known {
			order = append(order, row.PayeeAddress)
		}
		rewards[row.PayeeAddress] = shared.SaturatingAddUint64(rewards[row.PayeeAddress], reward)
		return false, nil
	}); err != nil {
		return 0, false, err
	}
	// The day was limited in part before it started over.
	for _, key := range again {
		row, err := k.DayPayeeWeights.Get(ctx, key)
		if err != nil {
			return 0, false, err
		}
		row.CappedWeight = 0
		if err := k.DayPayeeWeights.Set(ctx, key, row); err != nil {
			return 0, false, err
		}
	}
	for _, operator := range order {
		before, err := k.CapRewards.Get(ctx, operator)
		if err != nil && !errors.Is(err, collections.ErrNotFound) {
			return 0, false, err
		}
		if err := k.CapRewards.Set(ctx, operator, shared.SaturatingAddUint64(before, rewards[operator])); err != nil {
			return 0, false, err
		}
	}
	if done {
		return rows, true, k.CapCursor.Remove(ctx)
	}
	return 0, false, k.CapCursor.Set(ctx, *last)
}

// clearCapRewards removes at most limit rows and returns how many it removed.
func (k Keeper) clearCapRewards(ctx context.Context, limit int) (int, error) {
	operators, _, err := k.nextCapRewards(ctx, limit)
	if err != nil {
		return 0, err
	}
	for _, operator := range operators {
		if err := k.CapRewards.Remove(ctx, operator.Key); err != nil {
			return 0, err
		}
	}
	return len(operators), k.CapModels.Clear(ctx, nil)
}

// nextCapRewards returns the first rows, at most limit, and whether these are all.
func (k Keeper) nextCapRewards(ctx context.Context, limit int) (rows []collections.KeyValue[string, uint64], all bool, err error) {
	all = true
	err = k.CapRewards.Walk(ctx, nil, func(operator string, reward uint64) (bool, error) {
		if len(rows) >= limit {
			all = false
			return true, nil
		}
		rows = append(rows, collections.KeyValue[string, uint64]{Key: operator, Value: reward})
		return false, nil
	})
	return rows, all, err
}

// capOperators applies the limit to the operators whose reward is added up, as many as
// rows allows. It returns how many were above it and whether none is left.
func (k Keeper) capOperators(ctx context.Context, record types.DayRecord, models []types.DayModelFlow, rows int) (capped uint64, done bool, err error) {
	// An operator has a row for each model and role at most.
	operators, done, err := k.nextCapRewards(ctx, rows/max(len(models)*len(cappedRoles), 1))
	if err != nil {
		return 0, false, err
	}
	windows := map[string]*shareWindow{}
	for _, operator := range operators {
		over, err := k.capOperator(ctx, record, models, operator.Key, operator.Value, windows)
		if err != nil {
			return 0, false, err
		}
		if over {
			capped++
		}
		if err := k.CapRewards.Remove(ctx, operator.Key); err != nil {
			return 0, false, err
		}
	}
	return capped, done, nil
}

// capOperator takes what an operator would earn above its limit out of its rows, and
// reports whether there was any.
func (k Keeper) capOperator(ctx context.Context, record types.DayRecord, models []types.DayModelFlow, operator string, reward uint64, windows map[string]*shareWindow) (bool, error) {
	var keys []payeeRowKey
	var rows []types.DayPayeeWeight
	for _, model := range models {
		for _, role := range cappedRoles {
			key := collections.Join4(record.Day, modelKey(model.ModelId, model.ProfileVersion), operator, uint32(role))
			row, err := k.DayPayeeWeights.Get(ctx, key)
			if errors.Is(err, collections.ErrNotFound) {
				continue
			}
			if err != nil {
				return false, err
			}
			keys, rows = append(keys, key), append(rows, row)
		}
	}
	bond, known, err := k.bondOfDay(ctx, record.Day, operator, keys, windows)
	if err != nil {
		return false, err
	}
	day, err := k.operatorOfDay(ctx, record, operator, bond, known)
	if err != nil {
		return false, err
	}
	var inference, checker uint64
	for _, row := range rows {
		if row.Role == types.RewardRole_REWARD_ROLE_CHECKER {
			checker = shared.SaturatingAddUint64(checker, row.Weight-row.ExcludedWeight)
		} else {
			inference = shared.SaturatingAddUint64(inference, row.Weight-row.ExcludedWeight)
		}
	}
	limit, err := k.limitReward(ctx, day, reward, inference, checker)
	if err != nil || reward <= limit {
		return false, err
	}
	for i, row := range rows {
		weight := row.Weight - row.ExcludedWeight
		kept, err := types.ShareOf(weight, limit, reward)
		if err != nil {
			return false, err
		}
		row.CappedWeight = weight - kept
		if err := k.DayPayeeWeights.Set(ctx, keys[i], row); err != nil {
			return false, err
		}
		before, err := k.CapModels.Get(ctx, keys[i].K2())
		if err != nil && !errors.Is(err, collections.ErrNotFound) {
			return false, err
		}
		if err := k.CapModels.Set(ctx, keys[i].K2(), before+row.CappedWeight); err != nil {
			return false, err
		}
	}
	return true, nil
}

// bondOfDay is the bond the daily reward limit of an operator goes by: the largest one
// it had on the day and the days before, or at the reads that stand in for them for its
// models. An operator without any has no such limit, see operatorOfDay. windows keeps
// the window of each model.
func (k Keeper) bondOfDay(ctx context.Context, day uint64, operator string, rows []payeeRowKey, windows map[string]*shareWindow) (bond uint64, known bool, err error) {
	if bond, known, err = k.largestBond(ctx, shareWindow{days: windowDays(day)}, operator); err != nil {
		return 0, false, err
	}
	for _, row := range rows {
		name := modelMapKey(row.K2().K1(), row.K2().K2())
		window, cached := windows[name]
		if !cached {
			if window, err = k.shareWindowOf(ctx, day, row.K2()); err != nil {
				return 0, false, err
			}
			windows[name] = window
		}
		if window == nil || window.days[0] == day {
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

// recordCheckerBond keeps the largest bond a Checker had on the day, with its bootstrap
// funds and what it is still unbonding. A Checker that takes no orders is in no read of
// the pool. The bond row of an operator is never removed: one that cannot be read leaves
// the bond unknown.
func (k Keeper) recordCheckerBond(ctx context.Context, day uint64, checker sdk.AccAddress) error {
	hub, ok := k.hubKeeper.(types.HubBondKeeper)
	if !ok {
		return nil
	}
	operator, err := k.addressCodec.BytesToString(checker)
	if err != nil {
		return err
	}
	bond, err := hub.CommittedServiceBond(ctx, operator)
	if err != nil {
		sdk.UnwrapSDKContext(ctx).Logger().Error("the bond of a checker cannot be read", "module", types.ModuleName, "operator", operator, "err", err)
		return nil
	}
	return k.keepLargestBond(ctx, day, operator, bond)
}

// keepLargestBond records bond unless the operator had a larger one on the day.
func (s EligibilityStore) keepLargestBond(ctx context.Context, day uint64, operator string, bond uint64) error {
	key := collections.Join(day, operator)
	known, err := s.WorkerBonds.Get(ctx, key)
	if err != nil && !errors.Is(err, collections.ErrNotFound) {
		return err
	}
	if err == nil && bond <= known {
		return nil
	}
	return s.WorkerBonds.Set(ctx, key, bond)
}
