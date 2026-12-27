package keeper

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strconv"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/emission/types"
	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// maxConcentrationRowsPerBlock bounds the DayDispatchFlow rows limited per block.
// The rows of one gateway and model are never divided, so a block may go over it
// by the size of one pool.
const maxConcentrationRowsPerBlock = 4_096

// workerStake is what a node has in the pool of one model. stake is the part of its
// bond that counts there, and models how many models the bond is divided over.
type workerStake struct {
	operator string
	stake    uint64
	models   uint64
	bond     uint64
}

// recordWorkerShares keeps the largest share of the pool's stake and the largest bond
// each node had on the day. A share is stored times the models the node served at the
// read; workerShare divides it by the models it served in the whole window, so serving
// other models at another read adds nothing. samplePool calls it for every read.
// Nothing is kept before the first order that earns emission.
func (k Keeper) recordWorkerShares(ctx context.Context, day uint64, model ModelKey, workers []workerStake) error {
	if earning, err := k.hasDispatchFlow(ctx); err != nil || !earning {
		return err
	}
	total := uint64(0)
	for _, worker := range workers {
		total = shared.SaturatingAddUint64(total, worker.stake)
	}
	if total == 0 {
		return nil
	}
	for _, worker := range workers {
		share, err := types.ShareRoundedUp(worker.stake, total)
		if err != nil {
			return err
		}
		share *= worker.models
		key := collections.Join3(day, worker.operator, model)
		known, err := k.WorkerShares.Get(ctx, key)
		if err != nil && !errors.Is(err, collections.ErrNotFound) {
			return err
		}
		if share > known {
			if err := k.WorkerShares.Set(ctx, key, share); err != nil {
				return err
			}
		}
		bondKey := collections.Join(day, worker.operator)
		bond, err := k.WorkerBonds.Get(ctx, bondKey)
		if err != nil && !errors.Is(err, collections.ErrNotFound) {
			return err
		}
		if err != nil || worker.bond > bond {
			if err := k.WorkerBonds.Set(ctx, bondKey, worker.bond); err != nil {
				return err
			}
		}
	}
	return k.ShareTotals.Set(ctx, collections.Join(day, model), total)
}

// expectWorkerShares has the pool read again in the next block when the order being
// recorded is the first that earns emission: the reads before kept no shares.
func (k Keeper) expectWorkerShares(ctx context.Context) error {
	if earning, err := k.hasDispatchFlow(ctx); err != nil || earning {
		return err
	}
	return k.ModelGateScan.Remove(ctx)
}

func (k Keeper) hasDispatchFlow(ctx context.Context) (found bool, err error) {
	err = k.DayDispatchFlows.Walk(ctx, nil, func(dispatchFlowKey, types.DayDispatchFlow) (bool, error) {
		found = true
		return true, nil
	})
	return found, err
}

// shareWindow is where the shares and bonds of a day and a model are taken from.
type shareWindow struct {
	days []uint64
	// complete is set when the pool was read on each of the days.
	complete bool
}

// shareWindowOf returns the window of day. When the pool was not read on any of its
// days, the first read after them stands in: the first order that earns emission may
// be in the last block of its day. It returns none while there is no read at all.
func (k Keeper) shareWindowOf(ctx context.Context, day uint64, model ModelKey) (*shareWindow, error) {
	var window shareWindow
	read := 0
	for back := uint64(0); back < types.ShareWindowDays && back <= day; back++ {
		window.days = append(window.days, day-back)
		has, err := k.ShareTotals.Has(ctx, collections.Join(day-back, model))
		if err != nil {
			return nil, err
		}
		if has {
			read++
		}
	}
	window.complete = read == len(window.days)
	if read != 0 {
		return &window, nil
	}
	var later *shareWindow
	after := new(collections.Range[collections.Pair[uint64, ModelKey]]).StartInclusive(collections.PairPrefix[uint64, ModelKey](day + 1))
	err := k.ShareTotals.Walk(ctx, after, func(key collections.Pair[uint64, ModelKey], _ uint64) (bool, error) {
		if modelGateIndexKey(key.K2().K1(), key.K2().K2()) != modelGateIndexKey(model.K1(), model.K2()) {
			return false, nil
		}
		later = &shareWindow{days: []uint64{key.K1()}, complete: true}
		return true, nil
	})
	return later, err
}

// waitForShares tells whether the close of a day is to wait for a read of the pool.
// The model gate goes on trying. After a read without the model there is nothing to
// wait for, and in any case the wait ends after ShareWaitSeconds of block time.
func (k Keeper) waitForShares(ctx context.Context, day uint64) (bool, error) {
	today, _ := ledgerDay(ctx)
	scan, err := optional(ctx, k.ModelGateScan)
	if err != nil || (scan != nil && scan.K1() == today) {
		return false, err
	}
	now := uint64(sdk.UnwrapSDKContext(ctx).BlockTime().Unix())
	wait, err := optional(ctx, k.ShareWait)
	if err != nil {
		return false, err
	}
	if wait != nil && wait.K1() == day {
		return now < wait.K2(), nil
	}
	return true, k.ShareWait.Set(ctx, collections.Join(day, now+types.ShareWaitSeconds))
}

// quotaBpsInForce is the part of its bond the flow of a node may count for on a day
// that opens now: what one settlement period may carry. Zero turns the order quota of
// the hub off, but not this bound, which then is the recommended quota.
func (k Keeper) quotaBpsInForce(ctx context.Context) uint32 {
	if bps := k.hubKeeper.GetHubParams(sdk.UnwrapSDKContext(ctx)).WorkerQuota.PeriodValueBpsOfBond; bps != 0 {
		return bps
	}
	return hubtypes.RecommendedWorkerQuotaPeriodValueBpsOfBond
}

// dayQuotaBps returns the value frozen for the day. A day that came with a genesis file
// has none and takes the one in force when it is first needed.
func (k Keeper) dayQuotaBps(ctx context.Context, day uint64) (uint32, error) {
	bps, err := k.DayQuotaBps.Get(ctx, day)
	if errors.Is(err, collections.ErrNotFound) {
		bps = k.quotaBpsInForce(ctx)
		return bps, k.DayQuotaBps.Set(ctx, day, bps)
	}
	return bps, err
}

// largest returns the largest value the days of the window have.
func (w shareWindow) largest(get func(day uint64) (uint64, error)) (value uint64, known bool, err error) {
	for _, day := range w.days {
		found, err := get(day)
		if errors.Is(err, collections.ErrNotFound) {
			continue
		}
		if err != nil {
			return 0, false, err
		}
		value, known = max(value, found), true
	}
	return value, known, nil
}

// workerShare is the largest share a node had in the window, with its bond divided over
// every model it served in the window. A node without any has none, unless the pool
// was not read on one of the days: then its share is not known.
func (k Keeper) workerShare(ctx context.Context, window shareWindow, model ModelKey, worker string) (share uint64, known bool, err error) {
	share, known, err = window.largest(func(day uint64) (uint64, error) {
		return k.WorkerShares.Get(ctx, collections.Join3(day, worker, model))
	})
	if err != nil || share == 0 {
		return share, known || window.complete, err
	}
	models, err := k.servedModels(ctx, window, worker)
	if err != nil {
		return 0, false, err
	}
	return (share + models - 1) / models, true, nil
}

// servedModels counts the models a node could be drawn for in any read of the window.
func (k Keeper) servedModels(ctx context.Context, window shareWindow, worker string) (uint64, error) {
	served := map[string]struct{}{}
	for _, day := range window.days {
		if err := k.WorkerShares.Walk(ctx, collections.NewSuperPrefixedTripleRange[uint64, string, ModelKey](day, worker), func(key workerShareKey, _ uint64) (bool, error) {
			served[modelGateIndexKey(key.K3().K1(), key.K3().K2())] = struct{}{}
			return false, nil
		}); err != nil {
			return 0, err
		}
	}
	return uint64(len(served)), nil
}

// workerLimits returns the exempt amount of a node on a day, and how much of its flow
// for a model may count: quotaBps of its bond, which is divided over the models the node
// served, as it is for its shares. The settlement period is a number of blocks, so
// without this the emission a bond can earn per day would follow the block time. A node
// whose bond is not known has the whole exempt amount and no such bound.
func (k Keeper) workerLimits(ctx context.Context, window shareWindow, params types.EmissionParamsV1, day uint64, model ModelKey, worker string, exemptAmount uint64, quotaBps uint32) (exempt, allowance uint64, err error) {
	bond, known, err := window.largest(func(day uint64) (uint64, error) {
		return k.WorkerBonds.Get(ctx, collections.Join(day, worker))
	})
	if err != nil || !known {
		return exemptAmount, math.MaxUint64, err
	}
	models, err := k.servedModels(ctx, window, worker)
	if err != nil {
		return 0, 0, err
	}
	before, err := k.WorkerDayFlows.Get(ctx, collections.Join3(day-1, worker, model))
	if err != nil && !errors.Is(err, collections.ErrNotFound) {
		return 0, 0, err
	}
	return params.ExemptAmount(exemptAmount, bond), types.DailyAllowance(hubtypes.WorkerPeriodQuota(bond, quotaBps)/max(1, models), before), nil
}

// limitConcentration writes what the concentration limit excludes from a day that
// has ended, a bounded number of rows per block, and reports whether it is done.
// The day is closed after that. The limit only decides what earns emission: the
// orders stay paid and nobody is penalized.
//
// Applying it again gives the same rows, so the cursor needs no place in genesis.
// Without a read of the pool the day waits for one. If none comes, no node has a share
// and only the exempt amounts count.
func (k Keeper) limitConcentration(ctx context.Context, record types.DayRecord) (done bool, err error) {
	cursor, err := optional(ctx, k.ConcentrationCursor)
	if err != nil {
		return false, err
	}
	rows := new(collections.Range[dispatchFlowKey]).StartInclusive(collections.QuadPrefix[uint64, string, ModelKey, string](record.Day))
	if cursor != nil && cursor.K1() == record.Day {
		rows = rows.StartExclusive(*cursor)
	}
	var groups [][]types.DayDispatchFlow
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
		read++
		return false, nil
	}); err != nil {
		return false, err
	}
	if read == 0 {
		return true, nil
	}
	quotaBps, err := k.dayQuotaBps(ctx, record.Day)
	if err != nil {
		return false, err
	}
	for _, group := range groups {
		modelRow := collections.Join(record.Day, modelKey(group[0].ModelId, group[0].ProfileVersion))
		model, err := k.DayModelFlows.Get(ctx, modelRow)
		if err != nil {
			return false, err
		}
		window, err := k.shareWindowOf(ctx, record.Day, modelRow.K2())
		if err != nil {
			return false, err
		}
		if window == nil {
			if wait, err := k.waitForShares(ctx, record.Day); err != nil || wait {
				return false, err
			}
			window = &shareWindow{complete: true}
			reportMissingShares(ctx, model)
		}
		if err := k.limitGroup(ctx, record, *window, quotaBps, group, &model); err != nil {
			return false, err
		}
		if err := k.DayModelFlows.Set(ctx, modelRow, model); err != nil {
			return false, err
		}
		last := group[len(group)-1]
		if err := k.ConcentrationCursor.Set(ctx, collections.Join4(last.Day, last.GatewayAddress, modelRow.K2(), last.WorkerAddress)); err != nil {
			return false, err
		}
	}
	return done, nil
}

func reportMissingShares(ctx context.Context, model types.DayModelFlow) {
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	sdkCtx.Logger().Error("a day is limited without stake shares", "module", types.ModuleName, "day", model.Day, "model", hex.EncodeToString(model.ModelId))
	sdkCtx.EventManager().EmitEvent(sdk.NewEvent(types.EventTypeSharesMissing,
		sdk.NewAttribute(types.AttributeKeyDay, strconv.FormatUint(model.Day, 10)),
		sdk.NewAttribute(types.AttributeKeyModelID, hex.EncodeToString(model.ModelId)),
		sdk.NewAttribute(types.AttributeKeyProfileVersion, strconv.FormatUint(uint64(model.ProfileVersion), 10))))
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
func (k Keeper) limitGroup(ctx context.Context, record types.DayRecord, window shareWindow, quotaBps uint32, group []types.DayDispatchFlow, model *types.DayModelFlow) error {
	key := modelKey(model.ModelId, model.ProfileVersion)
	exempt, err := shared.ParseAmount(record.Params.ConcentrationExemptAmount)
	if err != nil {
		return err
	}
	flows, amounts, sent := make([]types.WorkerFlow, len(group)), make([]uint64, len(group)), uint64(0)
	for i, row := range group {
		if flows[i].Amount, err = shared.ParseAmount(row.Amount); err != nil {
			return err
		}
		// The exempt amount of a node is one for the day. Each gateway and model has
		// the part of it that it has of the node's flow.
		whole, wholeModel, err := k.workerDayFlow(ctx, record.Day, row.WorkerAddress, key)
		if err != nil {
			return err
		}
		nodeExempt, allowance, err := k.workerLimits(ctx, window, record.Params, record.Day, key, row.WorkerAddress, exempt, quotaBps)
		if err != nil {
			return err
		}
		amounts[i] = flows[i].Amount
		sent += amounts[i]
		if flows[i].Exempt, err = types.ShareOf(nodeExempt, amounts[i], whole); err != nil {
			return err
		}
		if wholeModel > allowance {
			if flows[i].Amount, err = types.ShareOf(allowance, amounts[i], wholeModel); err != nil {
				return err
			}
		}
		share, known, err := k.workerShare(ctx, window, key, row.WorkerAddress)
		if err != nil {
			return err
		}
		flows[i].Share, flows[i].Unlimited = share, !known
	}
	counted, err := types.LimitConcentration(flows, record.Params.ConcentrationMultipleBps)
	if err != nil {
		return err
	}
	excluded := uint64(0)
	for i, row := range group {
		if err := k.setExcluded(ctx, row, amounts[i]-counted[i], model); err != nil {
			return err
		}
		excluded += amounts[i] - counted[i]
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
