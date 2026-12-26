package keeper

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/emission/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// maxConcentrationRowsPerBlock bounds the DayDispatchFlow rows limited per block.
// The rows of one gateway and model are never divided, so a block may go over it
// by the size of one pool.
const maxConcentrationRowsPerBlock = 4_096

// workerWeight is the weight dispatch draws a node with.
type workerWeight struct {
	operator string
	weight   uint64
}

// recordWorkerShares keeps the largest share of the pool each node had on the
// day. samplePool calls it for every read. Nothing is kept before the first order
// that earns emission.
func (k Keeper) recordWorkerShares(ctx context.Context, day uint64, model ModelKey, workers []workerWeight) error {
	if earning, err := k.hasDispatchFlow(ctx); err != nil || !earning {
		return err
	}
	total := uint64(0)
	for _, worker := range workers {
		total = shared.SaturatingAddUint64(total, worker.weight)
	}
	if total == 0 {
		return nil
	}
	for _, worker := range workers {
		share, err := types.ShareRoundedUp(worker.weight, total)
		if err != nil {
			return err
		}
		key := collections.Join3(day, model, worker.operator)
		known, err := k.WorkerShares.Get(ctx, key)
		if err != nil && !errors.Is(err, collections.ErrNotFound) {
			return err
		}
		if share > known {
			if err := k.WorkerShares.Set(ctx, key, share); err != nil {
				return err
			}
		}
	}
	return k.ShareTotals.Set(ctx, collections.Join(day, model), total)
}

func (k Keeper) hasDispatchFlow(ctx context.Context) (found bool, err error) {
	err = k.DayDispatchFlows.Walk(ctx, nil, func(dispatchFlowKey, types.DayDispatchFlow) (bool, error) {
		found = true
		return true, nil
	})
	return found, err
}

// shareWindow lists the days the shares of day are taken from, and tells for how
// many of them the pool of the model was read.
func (k Keeper) shareWindow(ctx context.Context, day uint64, model ModelKey) (days []uint64, read int, err error) {
	for back := uint64(0); back < types.ShareWindowDays && back <= day; back++ {
		days = append(days, day-back)
		has, err := k.ShareTotals.Has(ctx, collections.Join(day-back, model))
		if err != nil {
			return nil, 0, err
		}
		if has {
			read++
		}
	}
	return days, read, nil
}

// workerShare is the largest share a node had in the window. A node without any
// has none, unless the pool was not read on one of the days: then its share is
// not known.
func (k Keeper) workerShare(ctx context.Context, days []uint64, read int, model ModelKey, worker string) (share uint64, known bool, err error) {
	for _, day := range days {
		value, err := k.WorkerShares.Get(ctx, collections.Join3(day, model, worker))
		if errors.Is(err, collections.ErrNotFound) {
			continue
		}
		if err != nil {
			return 0, false, err
		}
		share, known = max(share, value), true
	}
	return share, known || read == len(days), nil
}

// limitConcentration writes what the concentration limit excludes from a day that
// has ended, a bounded number of rows per block, and reports whether it is done.
// The day is closed after that. The limit only decides what earns emission: the
// orders stay paid and nobody is penalized.
//
// Applying it again gives the same rows, so the cursor needs no place in genesis.
// After an import there are no shares, and a row keeps the exclusion it came with.
func (k Keeper) limitConcentration(ctx context.Context, record types.DayRecord) (done bool, err error) {
	if record.Params.ConcentrationMultipleBps == 0 {
		return true, nil
	}
	cursor, err := optional(ctx, k.ConcentrationCursor)
	if err != nil {
		return false, err
	}
	rows := new(collections.Range[dispatchFlowKey]).StartInclusive(collections.QuadPrefix[uint64, string, ModelKey, string](record.Day))
	if cursor != nil && cursor.K1() == record.Day {
		rows = rows.StartExclusive(*cursor)
	}
	var groups [][]types.DayDispatchFlow
	var last dispatchFlowKey
	read := 0
	done = true
	if err := k.DayDispatchFlows.Walk(ctx, rows, func(key dispatchFlowKey, row types.DayDispatchFlow) (bool, error) {
		if key.K1() != record.Day {
			return true, nil
		}
		if read == 0 || !sameDispatchGroup(groups[len(groups)-1][0], row) {
			if read >= maxConcentrationRowsPerBlock {
				done = false
				return true, nil
			}
			groups = append(groups, nil)
		}
		groups[len(groups)-1] = append(groups[len(groups)-1], row)
		last = key
		read++
		return false, nil
	}); err != nil {
		return false, err
	}
	for _, group := range groups {
		modelRow := collections.Join(record.Day, modelKey(group[0].ModelId, group[0].ProfileVersion))
		model, err := k.DayModelFlows.Get(ctx, modelRow)
		if err != nil {
			return false, err
		}
		if err := k.limitGroup(ctx, record, group, &model); err != nil {
			return false, err
		}
		if err := k.DayModelFlows.Set(ctx, modelRow, model); err != nil {
			return false, err
		}
	}
	if read == 0 {
		return true, nil
	}
	return done, k.ConcentrationCursor.Set(ctx, last)
}

func sameDispatchGroup(a, b types.DayDispatchFlow) bool {
	return a.GatewayAddress == b.GatewayAddress && string(a.ModelId) == string(b.ModelId) && a.ProfileVersion == b.ProfileVersion
}

// takeBackExclusions clears the exclusions of the gateway and the model of an order.
// The caller stores the model.
func (k Keeper) takeBackExclusions(ctx context.Context, order types.OrderFlow, model *types.DayModelFlow) error {
	gateway, err := k.addressCodec.BytesToString(order.Gateway)
	if err != nil {
		return err
	}
	var group []types.DayDispatchFlow
	if err := k.DayDispatchFlows.Walk(ctx, collections.NewSuperPrefixedQuadRange3[uint64, string, ModelKey, string](order.Day, gateway, modelKey(order.ModelID, order.ProfileVersion)),
		func(_ dispatchFlowKey, row types.DayDispatchFlow) (bool, error) {
			group = append(group, row)
			return false, nil
		}); err != nil {
		return err
	}
	for _, row := range group {
		if err := k.setExcluded(ctx, row, 0, model); err != nil {
			return err
		}
	}
	return nil
}

// limitGroup applies the limit to what one gateway sent the nodes of one model.
// The caller stores the model.
func (k Keeper) limitGroup(ctx context.Context, record types.DayRecord, group []types.DayDispatchFlow, model *types.DayModelFlow) error {
	key := modelKey(model.ModelId, model.ProfileVersion)
	days, read, err := k.shareWindow(ctx, record.Day, key)
	if err != nil || read == 0 {
		// Without any read of the pool there is nothing to compare with.
		return err
	}
	exempt, err := shared.ParseAmount(record.Params.ConcentrationExemptAmount)
	if err != nil {
		return err
	}
	flows, sent := make([]types.WorkerFlow, len(group)), uint64(0)
	for i, row := range group {
		if flows[i].Amount, err = shared.ParseAmount(row.Amount); err != nil {
			return err
		}
		// The exempt amount of a node is one for the day. Each gateway and model has
		// the part of it that it has of the node's flow.
		whole, err := k.WorkerDayFlows.Get(ctx, collections.Join(record.Day, row.WorkerAddress))
		if err != nil {
			return err
		}
		if flows[i].Exempt, err = types.ShareOf(exempt, flows[i].Amount, whole); err != nil {
			return err
		}
		share, known, err := k.workerShare(ctx, days, read, key, row.WorkerAddress)
		if err != nil {
			return err
		}
		flows[i].Share, flows[i].Unlimited = share, !known
		sent += flows[i].Amount
	}
	counted, err := types.LimitConcentration(flows, record.Params.ConcentrationMultipleBps)
	if err != nil {
		return err
	}
	excluded := uint64(0)
	for i, row := range group {
		if err := k.setExcluded(ctx, row, flows[i].Amount-counted[i], model); err != nil {
			return err
		}
		excluded += flows[i].Amount - counted[i]
	}
	if excluded == 0 {
		return nil
	}
	sdk.UnwrapSDKContext(ctx).EventManager().EmitEvent(sdk.NewEvent(types.EventTypeConcentrationLimited,
		sdk.NewAttribute(types.AttributeKeyDay, strconv.FormatUint(record.Day, 10)),
		sdk.NewAttribute(types.AttributeKeyGateway, group[0].GatewayAddress),
		sdk.NewAttribute(types.AttributeKeyModelID, hex.EncodeToString(model.ModelId)),
		sdk.NewAttribute(types.AttributeKeyProfileVersion, strconv.FormatUint(uint64(model.ProfileVersion), 10)),
		sdk.NewAttribute(types.AttributeKeyConcentrationTotal, strconv.FormatUint(sent, 10)),
		sdk.NewAttribute(types.AttributeKeyExcludedAmount, strconv.FormatUint(excluded, 10))))
	return nil
}

// setExcluded replaces the excluded amount of a row and moves the difference
// through the GATEWAY row, the INFERENCE row and the totals of the model. The
// Checkers' weights stay: a check of an excluded order was real work.
func (k Keeper) setExcluded(ctx context.Context, row types.DayDispatchFlow, excluded uint64, model *types.DayModelFlow) error {
	amount, err := shared.ParseAmount(row.Amount)
	if err != nil {
		return err
	}
	inference, err := shared.ParseAmount(row.InferenceAmount)
	if err != nil {
		return err
	}
	before, err := shared.ParseAmount(row.ExcludedAmount)
	if err != nil {
		return err
	}
	if before == excluded {
		return nil
	}
	inferenceBefore, err := types.ExcludedInference(before, inference, amount)
	if err != nil {
		return err
	}
	inferenceAfter, err := types.ExcludedInference(excluded, inference, amount)
	if err != nil {
		return err
	}
	for _, part := range []struct {
		payee         string
		role          types.RewardRole
		total         *uint64
		before, after uint64
	}{
		{row.GatewayAddress, types.RewardRole_REWARD_ROLE_GATEWAY, &model.GatewayTotalWeight, before, excluded},
		{row.WorkerAddress, types.RewardRole_REWARD_ROLE_INFERENCE, &model.GpuTotalWeight, inferenceBefore, inferenceAfter},
	} {
		if part.before == part.after {
			continue
		}
		key := collections.Join4(row.Day, modelKey(row.ModelId, row.ProfileVersion), part.payee, uint32(part.role))
		weight, err := k.DayPayeeWeights.Get(ctx, key)
		if err != nil {
			return err
		}
		if weight.ExcludedWeight, err = replacePart(weight.ExcludedWeight, part.before, part.after); err != nil {
			return err
		}
		if weight.ExcludedWeight > weight.Weight {
			return fmt.Errorf("excluded weight %d exceeds the weight %d of %s", weight.ExcludedWeight, weight.Weight, part.payee)
		}
		if *part.total, err = replacePart(*part.total, part.after, part.before); err != nil {
			return err
		}
		if err := k.DayPayeeWeights.Set(ctx, key, weight); err != nil {
			return err
		}
	}
	all, err := shared.ParseAmount(model.ConcentrationExcludedAmount)
	if err != nil {
		return err
	}
	if all, err = replacePart(all, before, excluded); err != nil {
		return err
	}
	model.ConcentrationExcludedAmount = shared.NewAmount(all)
	row.ExcludedAmount = shared.NewAmount(excluded)
	return k.DayDispatchFlows.Set(ctx, collections.Join4(row.Day, row.GatewayAddress, modelKey(row.ModelId, row.ProfileVersion), row.WorkerAddress), row)
}

// replacePart returns sum - before + after.
func replacePart(sum, before, after uint64) (uint64, error) {
	if before > sum {
		return 0, fmt.Errorf("part %d exceeds the sum %d", before, sum)
	}
	result, overflow := shared.CheckedAddUint64(sum-before, after)
	if overflow {
		return 0, fmt.Errorf("the sum overflows")
	}
	return result, nil
}
