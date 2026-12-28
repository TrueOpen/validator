package keeper

import (
	"context"
	"errors"
	"fmt"
	"math"

	"cosmossdk.io/collections"
	collcodec "cosmossdk.io/collections/codec"
	"cosmossdk.io/core/address"
	"github.com/cosmos/cosmos-sdk/codec"

	"github.com/TrueOpen/node/x/emission/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// The two daily limits of an operator, on its flow and on its reward, belong to the day
// its orders were recorded for dispatch. Orders become final in batches, days later, and
// two days of work that end on one day must not share the limits of one. The orders of a
// record day share its limits whatever days they become final on, and what a record day
// leaves is not added to another one. The emission itself is that of the day the orders
// became final on.

// maxCheckFeeRowsPerBlock bounds the DayCheckFee rows limited per block.
const maxCheckFeeRowsPerBlock = 1_024

type (
	recordDayKey = collections.Triple[uint64, string, uint64]
	checkFeeKey  = collections.Quad[uint64, ModelKey, string, string]
)

// RecordDayStore holds what the limits of a day read about the record days of its orders.
type RecordDayStore struct {
	// RecordDayFlows has the key (day, operator, record day).
	RecordDayFlows collections.Map[recordDayKey, types.NodeRecordDayFlow]
	// DayCheckFees has the key (day, model, worker, checker).
	DayCheckFees collections.Map[checkFeeKey, types.DayCheckFee]
	// CheckFeeCursor is the last DayCheckFee the limit was applied to. Applying it again
	// gives the same rows, so it needs no place in genesis.
	CheckFeeCursor collections.Item[checkFeeKey]
}

func newRecordDayStore(sb *collections.SchemaBuilder, cdc codec.BinaryCodec, addressCodec address.Codec) RecordDayStore {
	addressKey := shared.AddressStringKeyCodec{AddressCodec: addressCodec}
	checkFee := collections.QuadKeyCodec(collections.Uint64Key, modelKeyCodec, addressKey, addressKey)
	return RecordDayStore{
		RecordDayFlows: collections.NewMap(sb, types.RecordDayFlowsPrefix, "record_day_flows",
			collections.TripleKeyCodec(collections.Uint64Key, addressKey, collections.Uint64Key), codec.CollValue[types.NodeRecordDayFlow](cdc)),
		DayCheckFees:   collections.NewMap(sb, types.DayCheckFeesPrefix, "day_check_fees", checkFee, codec.CollValue[types.DayCheckFee](cdc)),
		CheckFeeCursor: collections.NewItem(sb, types.CheckFeeCursorKey, "check_fee_cursor", collcodec.KeyToValueCodec(checkFee)),
	}
}

func recordDayRowKey(row types.NodeRecordDayFlow) recordDayKey {
	return collections.Join3(row.Day, row.OperatorAddress, row.RecordDay)
}

func (s RecordDayStore) changeRecordDay(ctx context.Context, day uint64, operator string, recordDay uint64, change func(*types.NodeRecordDayFlow) error) error {
	key := collections.Join3(day, operator, recordDay)
	row, err := s.RecordDayFlows.Get(ctx, key)
	if errors.Is(err, collections.ErrNotFound) {
		row, err = types.NodeRecordDayFlow{Day: day, OperatorAddress: operator, RecordDay: recordDay, Amount: zeroAmount, CountedAmount: zeroAmount}, nil
	}
	if err != nil {
		return err
	}
	if err := change(&row); err != nil {
		return err
	}
	return s.RecordDayFlows.Set(ctx, key, row)
}

// addRecordDay adds what an order leaves its GPU node and its Checkers. The caller has
// found that the order counts for the day.
func (k Keeper) addRecordDay(ctx context.Context, flow types.OrderFlow) error {
	worker, err := k.addressCodec.BytesToString(flow.Worker)
	if err != nil {
		return err
	}
	recordDay := flow.LimitDay()
	if flow.ComputeAmount != 0 {
		if err := k.changeRecordDay(ctx, flow.Day, worker, recordDay, func(row *types.NodeRecordDayFlow) error {
			if err := addToAmount(&row.Amount, flow.ComputeAmount); err != nil {
				return err
			}
			return addWeight(&row.InferenceWeight, flow.InferenceFee)
		}); err != nil {
			return err
		}
	}
	for _, fee := range flow.CheckerFees {
		if fee.Amount == 0 {
			continue
		}
		checker, err := k.addressCodec.BytesToString(fee.Checker)
		if err != nil {
			return err
		}
		if err := k.changeRecordDay(ctx, flow.Day, checker, recordDay, func(row *types.NodeRecordDayFlow) error {
			return addWeight(&row.CheckerWeight, fee.Amount)
		}); err != nil {
			return err
		}
		// The fees of an order that was not paid follow no flow of the node.
		if flow.ComputeAmount == 0 {
			continue
		}
		if err := k.addCheckFee(ctx, flow, worker, checker, fee.Amount); err != nil {
			return err
		}
	}
	return nil
}

func (k Keeper) addCheckFee(ctx context.Context, flow types.OrderFlow, worker, checker string, amount uint64) error {
	key := collections.Join4(flow.Day, modelKey(flow.ModelID, flow.ProfileVersion), worker, checker)
	row, err := k.DayCheckFees.Get(ctx, key)
	if errors.Is(err, collections.ErrNotFound) {
		row, err = types.DayCheckFee{
			Day: flow.Day, ModelId: flow.ModelID, ProfileVersion: flow.ProfileVersion, WorkerAddress: worker, CheckerAddress: checker,
		}, nil
	}
	if err != nil {
		return err
	}
	if err := addWeight(&row.Weight, amount); err != nil {
		return err
	}
	return k.DayCheckFees.Set(ctx, key, row)
}

func addWeight(weight *uint64, amount uint64) error {
	sum, overflow := shared.CheckedAddUint64(*weight, amount)
	if overflow {
		return types.ErrInvalidRequest.Wrap("the weights of the day overflow")
	}
	*weight = sum
	return nil
}

// subtractRecordDay takes the flow of a revoked order back while its day is open. The
// check fees stay, as in DayPayeeWeights.
func (k Keeper) subtractRecordDay(ctx context.Context, flow types.OrderFlow, worker string) error {
	return k.changeRecordDay(ctx, flow.Day, worker, flow.LimitDay(), func(row *types.NodeRecordDayFlow) error {
		if flow.InferenceFee > row.InferenceWeight {
			return types.ErrInvalidRequest.Wrapf("%d exceeds the recorded inference weight %d", flow.InferenceFee, row.InferenceWeight)
		}
		row.InferenceWeight -= flow.InferenceFee
		// What a close that is not finished set is computed again.
		row.CountedAmount, row.Reward = zeroAmount, 0
		return subtractAmount(&row.Amount, flow.ComputeAmount)
	})
}

// recordDayPart is what the orders of one record day have in the day being closed, and
// what the other days left of the limits of the record day.
type recordDayPart struct {
	row types.NodeRecordDayFlow
	// amount is the flow, allowed the part of it within the limit.
	amount, allowed uint64
	// reward is what is left of the reward limit.
	reward uint64
}

// operatorDay is an operator on the day being closed.
type operatorDay struct {
	parts []recordDayPart
	// allowed is the flow that is within the limits of the record days.
	allowed uint64
}

// nodeLimits keeps, for the nodes of a block, how much of their flow is within the limits.
type nodeLimits map[string]uint64

// operatorOfDay reads the record days of an operator. The limits of a record day go by
// the largest bond of that day and the days before it. When none is known for them, bond
// and known stand in: those of the day being closed. An operator without any known bond
// has no such limits.
func (k Keeper) operatorOfDay(ctx context.Context, record types.DayRecord, operator string, bond uint64, known bool) (operatorDay, error) {
	var result operatorDay
	if err := k.RecordDayFlows.Walk(ctx, collections.NewSuperPrefixedTripleRange[uint64, string, uint64](record.Day, operator),
		func(_ recordDayKey, row types.NodeRecordDayFlow) (bool, error) {
			amount, err := shared.ParseAmount(row.Amount)
			result.parts = append(result.parts, recordDayPart{row: row, amount: amount})
			return false, err
		}); err != nil {
		return result, err
	}
	// Flow of a day that was imported without its record days counts for the day.
	whole, err := k.WorkerDayFlows.Get(ctx, collections.Join(record.Day, operator))
	if err != nil && !errors.Is(err, collections.ErrNotFound) {
		return result, err
	}
	if len(result.parts) == 0 {
		result.parts = append(result.parts, recordDayPart{amount: whole, row: types.NodeRecordDayFlow{
			Day: record.Day, OperatorAddress: operator, RecordDay: record.Day, Amount: shared.NewAmount(whole), CountedAmount: zeroAmount,
		}})
	}
	bucket, err := k.Bucket.Get(ctx)
	if err != nil {
		return result, err
	}
	for i := range result.parts {
		part := &result.parts[i]
		partBond, partKnown := bond, known
		if part.row.RecordDay != record.Day {
			found, has, err := k.largestBond(ctx, shareWindow{days: windowDays(part.row.RecordDay)}, operator)
			if err != nil {
				return result, err
			}
			if has {
				partBond, partKnown = found, true
			}
		}
		part.allowed, part.reward = part.amount, math.MaxUint64
		if partKnown {
			flow, reward, err := k.usedOfRecordDay(ctx, record.Day, bucket.Day, operator, part.row.RecordDay)
			if err != nil {
				return result, err
			}
			allowance := record.Params.DailyFlowAllowance(partBond)
			part.allowed = min(part.amount, allowance-min(allowance, flow))
			if record.Params.OperatorDailyRewardBpsOfBond != 0 {
				limit := record.Params.DailyRewardLimit(partBond)
				part.reward = limit - min(limit, reward)
			}
		}
		result.allowed = shared.SaturatingAddUint64(result.allowed, part.allowed)
	}
	return result, nil
}

// usedOfRecordDay adds up what the other days up to last took of the limits of a record
// day. Only days that are settled count, in whatever order they were.
func (k Keeper) usedOfRecordDay(ctx context.Context, closing, last uint64, operator string, recordDay uint64) (flow, reward uint64, err error) {
	for day := recordDay; day <= min(recordDay+types.RecordLagDays, last); day++ {
		if day == closing {
			continue
		}
		row, err := k.RecordDayFlows.Get(ctx, collections.Join3(day, operator, recordDay))
		if errors.Is(err, collections.ErrNotFound) {
			continue
		}
		if err != nil {
			return 0, 0, err
		}
		record, err := k.DayRecords.Get(ctx, day)
		if err != nil {
			return 0, 0, err
		}
		if record.ClosedHeight == 0 {
			continue
		}
		counted, err := shared.ParseAmount(row.CountedAmount)
		if err != nil {
			return 0, 0, err
		}
		flow, reward = shared.SaturatingAddUint64(flow, counted), shared.SaturatingAddUint64(reward, row.Reward)
	}
	return flow, reward, nil
}

// limitReward divides the reward of an operator over its record days, by the weight each
// of them left, and returns the part within their limits. inference and checker are the
// weights the reward comes from. It keeps what the record days are charged with.
func (k Keeper) limitReward(ctx context.Context, day operatorDay, reward, inference, checker uint64) (uint64, error) {
	var inferenceTotal, checkerTotal uint64
	counted := make([]uint64, len(day.parts))
	for i, part := range day.parts {
		var err error
		if counted[i], err = types.ShareOf(part.row.InferenceWeight, part.allowed, part.amount); err != nil {
			return 0, err
		}
		inferenceTotal = shared.SaturatingAddUint64(inferenceTotal, counted[i])
		checkerTotal = shared.SaturatingAddUint64(checkerTotal, part.row.CheckerWeight)
	}
	// The other limits took part of the weights, from all record days alike.
	inference, checker = min(inference, inferenceTotal), min(checker, checkerTotal)
	weights, total := make([]uint64, len(day.parts)), uint64(0)
	for i, part := range day.parts {
		fromFlow, err := types.ShareOf(inference, counted[i], inferenceTotal)
		if err != nil {
			return 0, err
		}
		fromChecks, err := types.ShareOf(checker, part.row.CheckerWeight, checkerTotal)
		if err != nil {
			return 0, err
		}
		weights[i] = shared.SaturatingAddUint64(fromFlow, fromChecks)
		total = shared.SaturatingAddUint64(total, weights[i])
	}
	left, kept := reward, uint64(0)
	for i, part := range day.parts {
		share, err := types.ShareOfRoundedUp(reward, weights[i], total)
		if err != nil {
			return 0, err
		}
		share = min(share, left)
		if i == len(day.parts)-1 {
			share = left
		}
		left -= share
		flow, err := types.ShareOfRoundedUp(part.allowed, inference, inferenceTotal)
		if err != nil {
			return 0, err
		}
		row := part.row
		row.CountedAmount, row.Reward = shared.NewAmount(flow), min(share, part.reward)
		kept += row.Reward
		if err := k.RecordDayFlows.Set(ctx, recordDayRowKey(row), row); err != nil {
			return 0, err
		}
	}
	if len(day.parts) == 0 {
		return reward, nil
	}
	return kept, nil
}

// limitCheckFees takes the weight of the check fees of flow above the limit of its node
// out of the Checkers' rows: of the fees for each node the part its flow is above the
// limit. It works on a bounded number of rows per block and reports whether it is done.
func (k Keeper) limitCheckFees(ctx context.Context, record types.DayRecord) (done bool, err error) {
	cursor, err := optional(ctx, k.CheckFeeCursor)
	if err != nil {
		return false, err
	}
	rows := new(collections.Range[checkFeeKey]).StartInclusive(collections.QuadPrefix[uint64, ModelKey, string, string](record.Day))
	if cursor != nil && cursor.K1() == record.Day {
		rows = rows.StartExclusive(*cursor)
	}
	var fees []types.DayCheckFee
	done = true
	if err := k.DayCheckFees.Walk(ctx, rows, func(key checkFeeKey, row types.DayCheckFee) (bool, error) {
		if key.K1() != record.Day {
			return true, nil
		}
		if len(fees) == maxCheckFeeRowsPerBlock {
			done = false
			return true, nil
		}
		fees = append(fees, row)
		return false, nil
	}); err != nil || len(fees) == 0 {
		return done, err
	}
	limits := nodeLimits{}
	var over, whole uint64
	for i, fee := range fees {
		if i == 0 || fees[i-1].WorkerAddress != fee.WorkerAddress || modelMapKey(fees[i-1].ModelId, fees[i-1].ProfileVersion) != modelMapKey(fee.ModelId, fee.ProfileVersion) {
			if over, whole, err = k.flowAboveLimit(ctx, record, fee, limits); err != nil {
				return false, err
			}
		}
		excluded, err := types.ShareOf(fee.Weight, over, whole)
		if err != nil {
			return false, err
		}
		if err := k.setExcludedFee(ctx, fee, excluded); err != nil {
			return false, err
		}
	}
	last := fees[len(fees)-1]
	return done, k.CheckFeeCursor.Set(ctx, collections.Join4(last.Day, modelKey(last.ModelId, last.ProfileVersion), last.WorkerAddress, last.CheckerAddress))
}

// flowAboveLimit returns the flow of a node on a day and the part of it above its limit.
func (k Keeper) flowAboveLimit(ctx context.Context, record types.DayRecord, fee types.DayCheckFee, limits nodeLimits) (over, whole uint64, err error) {
	whole, err = k.WorkerDayFlows.Get(ctx, collections.Join(record.Day, fee.WorkerAddress))
	if err != nil {
		return 0, 0, err
	}
	window, err := k.shareWindowOf(ctx, record.Day, modelKey(fee.ModelId, fee.ProfileVersion))
	if err != nil {
		return 0, 0, err
	}
	if window == nil {
		window = &shareWindow{}
	}
	_, allowance, err := k.workerLimits(ctx, *window, record, fee.WorkerAddress, 0, limits)
	return whole - min(whole, allowance), whole, err
}

func (k Keeper) setExcludedFee(ctx context.Context, fee types.DayCheckFee, excluded uint64) error {
	if excluded == fee.ExcludedWeight {
		return nil
	}
	model := modelKey(fee.ModelId, fee.ProfileVersion)
	payeeRow := collections.Join4(fee.Day, model, fee.CheckerAddress, uint32(types.RewardRole_REWARD_ROLE_CHECKER))
	payee, err := k.DayPayeeWeights.Get(ctx, payeeRow)
	if err != nil {
		return err
	}
	if payee.ExcludedWeight, err = replacePart(payee.ExcludedWeight, fee.ExcludedWeight, excluded); err != nil {
		return err
	}
	if payee.ExcludedWeight > payee.Weight {
		return fmt.Errorf("excluded weight %d exceeds the weight %d of %s", payee.ExcludedWeight, payee.Weight, payee.PayeeAddress)
	}
	modelRow := collections.Join(fee.Day, model)
	flows, err := k.DayModelFlows.Get(ctx, modelRow)
	if err != nil {
		return err
	}
	if flows.GpuTotalWeight, err = replaceExclusion(flows.GpuTotalWeight, fee.ExcludedWeight, excluded); err != nil {
		return err
	}
	feeRow := collections.Join4(fee.Day, model, fee.WorkerAddress, fee.CheckerAddress)
	fee.ExcludedWeight = excluded
	if err := k.DayPayeeWeights.Set(ctx, payeeRow, payee); err != nil {
		return err
	}
	if err := k.DayModelFlows.Set(ctx, modelRow, flows); err != nil {
		return err
	}
	return k.DayCheckFees.Set(ctx, feeRow, fee)
}

func (s RecordDayStore) importRecordDays(ctx context.Context, gs types.GenesisState) error {
	for _, row := range gs.NodeRecordDayFlows {
		if err := setNew(ctx, "node_record_day_flows", s.RecordDayFlows, recordDayRowKey(row), row); err != nil {
			return err
		}
	}
	for _, row := range gs.DayCheckFees {
		key := collections.Join4(row.Day, modelKey(row.ModelId, row.ProfileVersion), row.WorkerAddress, row.CheckerAddress)
		if err := setNew(ctx, "day_check_fees", s.DayCheckFees, key, row); err != nil {
			return err
		}
	}
	return nil
}

func (s RecordDayStore) exportRecordDays(ctx context.Context, gs *types.GenesisState) error {
	if err := s.RecordDayFlows.Walk(ctx, nil, func(_ recordDayKey, row types.NodeRecordDayFlow) (bool, error) {
		gs.NodeRecordDayFlows = append(gs.NodeRecordDayFlows, row)
		return false, nil
	}); err != nil {
		return err
	}
	return s.DayCheckFees.Walk(ctx, nil, func(_ checkFeeKey, row types.DayCheckFee) (bool, error) {
		gs.DayCheckFees = append(gs.DayCheckFees, row)
		return false, nil
	})
}
