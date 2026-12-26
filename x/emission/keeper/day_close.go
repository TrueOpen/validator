package keeper

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/emission/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

const (
	// maxRemainderRowsPerBlock bounds the payee rows read per block to sum the
	// rounding remainder of a closed day.
	maxRemainderRowsPerBlock = 1_000
	maxFailureReasonBytes    = 256
)

// modelGate decides how much of a model's flow counts (model_gate.go).
type modelGate interface {
	gateModel(ctx context.Context, day uint64, key ModelKey, flow uint64) (counted, modelCap uint64, outcome types.ModelDayOutcome, err error)
	// modelGateSample returns the lowest pool values and the limits of the day.
	modelGateSample(ctx context.Context, day uint64, key ModelKey) (types.DayModelFlow, bool, error)
}

type modelGateFunc func(ctx context.Context, row *types.DayModelFlow, flow uint64) (counted uint64, err error)

// modelGate returns the gate of this keeper. Without one a day that has flow is
// not closed, since closing it would skip the limits.
func (k Keeper) modelGate() modelGateFunc {
	gate, ok := any(k).(modelGate)
	return func(ctx context.Context, row *types.DayModelFlow, flow uint64) (uint64, error) {
		if !ok {
			return 0, types.ErrNotImplemented.Wrap("model gate")
		}
		return applyModelGate(ctx, gate, row, flow)
	}
}

func applyModelGate(ctx context.Context, gate modelGate, row *types.DayModelFlow, flow uint64) (uint64, error) {
	key := modelKey(row.ModelId, row.ProfileVersion)
	counted, modelCap, outcome, err := gate.gateModel(ctx, row.Day, key, flow)
	if err != nil {
		return 0, err
	}
	if counted > flow {
		return 0, fmt.Errorf("the model gate counted %d of %d", counted, flow)
	}
	row.ModelCap, row.Outcome = shared.NewAmount(modelCap), outcome
	sample, found, err := gate.modelGateSample(ctx, row.Day, key)
	if err != nil || !found {
		return counted, err
	}
	row.LowestPoolStake, row.LowestEntityCount = sample.LowestPoolStake, sample.LowestEntityCount
	row.MinPoolStake, row.MinEntities, row.CapMultiplierBps = sample.MinPoolStake, sample.MinEntities, sample.CapMultiplierBps
	return counted, nil
}

// closeNextDay settles the oldest open day that has ended, one per block. When
// it fails the day keeps its state, the failure is recorded, and the next block
// tries again; later days wait, so the decay never skips one.
func (k Keeper) closeNextDay(ctx context.Context, today uint64, gate modelGateFunc) error {
	bucket, err := k.Bucket.Get(ctx)
	if err != nil {
		return err
	}
	day := bucket.Day + 1
	if day >= today {
		return nil
	}
	// The next pool takes the remainder of the day before.
	if summing, err := k.RemainderCursor.Has(ctx); err != nil || summing {
		return err
	}
	record, err := k.DayRecords.Get(ctx, day)
	if errors.Is(err, collections.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	failure := k.tryCloseDay(ctx, record, bucket, gate)
	if failure == nil {
		return nil
	}
	if record.FailedAttempts != math.MaxUint32 {
		record.FailedAttempts++
	}
	record.LastFailureReason = failureReason(failure)
	if err := k.DayRecords.Set(ctx, day, record); err != nil {
		return err
	}
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	sdkCtx.Logger().Error("a day could not be settled and is retried", "module", types.ModuleName, "day", day, "attempts", record.FailedAttempts, "err", failure)
	return sdkCtx.EventManager().EmitTypedEvent(&types.EventDaySettlementFailed{
		Day: day, FailedAttempts: record.FailedAttempts, Reason: record.LastFailureReason,
	})
}

func (k Keeper) tryCloseDay(ctx context.Context, record types.DayRecord, bucket types.BucketState, gate modelGateFunc) (err error) {
	cacheCtx, write := sdk.UnwrapSDKContext(ctx).CacheContext()
	defer func() {
		if recovered := recover(); recovered != nil {
			// The reason goes into the state, so it may not depend on the node.
			sdk.UnwrapSDKContext(ctx).Logger().Error("panic while settling a day", "module", types.ModuleName, "day", record.Day, "panic", recovered)
			err = errors.New("panic")
		}
	}()
	if err := k.settleDay(cacheCtx, record, bucket, gate); err != nil {
		return err
	}
	write()
	return nil
}

func failureReason(err error) string {
	reason := strings.ToValidUTF8(err.Error(), "?")
	if len(reason) > maxFailureReasonBytes {
		reason = strings.ToValidUTF8(reason[:maxFailureReasonBytes], "")
	}
	return reason
}

// settlementState converts the bucket. The settlement numbers days from zero at
// genesis_day, the bucket holds the last closed UTC day.
func settlementState(bucket types.BucketState) (state types.SettlementState, err error) {
	if bucket.GenesisDay == 0 || bucket.Day+1 < bucket.GenesisDay {
		return state, fmt.Errorf("bucket day %d is before genesis day %d", bucket.Day, bucket.GenesisDay)
	}
	state.Day = bucket.Day + 1 - bucket.GenesisDay
	for _, field := range []struct {
		amount shared.Amount
		out    *uint64
	}{
		{bucket.Water, &state.Water}, {bucket.SupplySideStandard, &state.SupplyQuota},
		{bucket.BuilderSideStandard, &state.BuilderQuota}, {bucket.ValidatorFloor, &state.ValidatorFloor},
	} {
		if *field.out, err = shared.ParseAmount(field.amount); err != nil {
			return state, err
		}
	}
	return state, nil
}

// settle runs the settlement of the day. With no signed block of an eligible
// validator nobody could be paid the floor, so it is not drawn from the bucket.
func settle(record types.DayRecord, bucket types.BucketState, flow uint64, hasSigners bool) (types.DayResult, types.SettlementState, error) {
	fail := func(err error) (types.DayResult, types.SettlementState, error) {
		return types.DayResult{}, types.SettlementState{}, err
	}
	state, err := settlementState(bucket)
	if err != nil {
		return fail(err)
	}
	params := record.Params.DailyParams()
	replaced, err := shared.ParseAmount(record.ValidatorFloor)
	if err != nil {
		return fail(err)
	}
	if replaced != 0 {
		if state, err = state.WithValidatorFloor(replaced, params); err != nil {
			return fail(err)
		}
	}
	result, next, err := types.SettleDay(state, params, flow)
	if err != nil || hasSigners || result.ValidatorTopUp == 0 {
		return result, next, err
	}
	floor := result.ValidatorFloor
	state.ValidatorFloor = 0
	if result, next, err = types.SettleDay(state, params, flow); err != nil {
		return fail(err)
	}
	result.ValidatorFloor, next.ValidatorFloor = floor, floor
	return result, next, nil
}

// dayModels returns the model rows of a day in key order. There is at most one
// per whitelist entry.
func (k Keeper) dayModels(ctx context.Context, day uint64) (rows []types.DayModelFlow, err error) {
	err = k.DayModelFlows.Walk(ctx, collections.NewPrefixedPairRange[uint64, ModelKey](day), func(_ collections.Pair[uint64, ModelKey], row types.DayModelFlow) (bool, error) {
		rows = append(rows, row)
		return false, nil
	})
	return rows, err
}

// settleDay computes the day and divides its pools over the models, and the
// validators' over the validators. Nothing is minted. Inside a model the
// payees' parts follow from the stored weights and are not written.
func (k Keeper) settleDay(ctx context.Context, record types.DayRecord, bucket types.BucketState, gate modelGateFunc) error {
	if record.Status != types.DayStatus_DAY_STATUS_OPEN {
		return fmt.Errorf("day %d is %s", record.Day, record.Status)
	}
	models, err := k.dayModels(ctx, record.Day)
	if err != nil {
		return err
	}
	counted, flow := make([]uint64, len(models)), uint64(0)
	for i := range models {
		amount, err := shared.ParseAmount(models[i].Amount)
		if err != nil {
			return err
		}
		excluded, err := shared.ParseAmount(models[i].ConcentrationExcludedAmount)
		if err != nil {
			return err
		}
		if excluded > amount {
			return fmt.Errorf("excluded flow %d exceeds the flow %d", excluded, amount)
		}
		if counted[i], err = gate(ctx, &models[i], amount-excluded); err != nil {
			return err
		}
		models[i].CountedAmount = shared.NewAmount(counted[i])
		var overflow bool
		if flow, overflow = shared.CheckedAddUint64(flow, counted[i]); overflow {
			return fmt.Errorf("the flow of the day overflows")
		}
	}
	validators, err := k.loadValidatorWeights(ctx, record.Day)
	if err != nil {
		return err
	}
	result, next, err := settle(record, bucket, flow, validators.total != 0)
	if err != nil {
		return err
	}

	gpuPool, err := k.withCarriedRemainder(ctx, record.Day, result.GPU)
	if err != nil {
		return err
	}
	for i := range models {
		gpu, err := types.ShareOf(gpuPool, counted[i], flow)
		if err != nil {
			return err
		}
		gateway, err := types.ShareOf(result.Gateway, counted[i], flow)
		if err != nil {
			return err
		}
		models[i].GpuAmount, models[i].GatewayAmount = shared.NewAmount(gpu), shared.NewAmount(gateway)
		key := collections.Join(record.Day, modelKey(models[i].ModelId, models[i].ProfileVersion))
		if err := k.DayModelFlows.Set(ctx, key, models[i]); err != nil {
			return err
		}
	}
	if _, err := k.splitValidatorPool(ctx, result.ValidatorShare+result.ValidatorTopUp, record.Params.ValidatorEqualShareBps, validators); err != nil {
		return err
	}

	record.Status = types.DayStatus_DAY_STATUS_PUBLISHED
	record.ClosedHeight = uint64(sdk.UnwrapSDKContext(ctx).BlockHeight())
	record.ValidatorTotalWeight, record.ValidatorTotalStakeWeight = validators.total, validators.totalStake.String()
	for _, field := range []struct {
		out   *shared.Amount
		value uint64
	}{
		{&record.SupplySideStandard, result.SupplyQuota}, {&record.BuilderSideStandard, result.BuilderQuota},
		{&record.ValidatorFloor, result.ValidatorFloor}, {&record.WaterBefore, result.WaterBefore},
		{&record.QualifiedFlow, flow}, {&record.Pay, result.Paid},
		{&record.GpuAmount, gpuPool}, {&record.ValidatorAmount, result.ValidatorShare}, {&record.GatewayAmount, result.Gateway},
		{&record.ValidatorTopUp, result.ValidatorTopUp},
		{&record.TeamAmount, result.Team}, {&record.InvestorAmount, result.Investor}, {&record.FoundationAmount, result.Foundation},
		{&record.Overflow, result.Overflow}, {&record.OverflowBuilderAmount, result.OverflowBuilder},
		{&record.WaterAfter, result.WaterAfter},
		{&bucket.Water, next.Water}, {&bucket.SupplySideStandard, next.SupplyQuota},
		{&bucket.BuilderSideStandard, next.BuilderQuota}, {&bucket.ValidatorFloor, next.ValidatorFloor},
	} {
		*field.out = shared.NewAmount(field.value)
	}
	bucket.Day = record.Day
	if err := k.Bucket.Set(ctx, bucket); err != nil {
		return err
	}
	if err := k.DayRecords.Set(ctx, record.Day, record); err != nil {
		return err
	}
	if err := k.RemainderCursor.Set(ctx, types.DayPayeeWeight{Day: record.Day}); err != nil {
		return err
	}
	return sdk.UnwrapSDKContext(ctx).EventManager().EmitTypedEvent(&types.EventDayClosed{
		Day: record.Day, Status: record.Status, QualifiedFlow: record.QualifiedFlow, Pay: record.Pay, GpuAmount: record.GpuAmount,
		ValidatorAmount: shared.NewAmount(result.ValidatorShare + result.ValidatorTopUp), GatewayAmount: record.GatewayAmount,
		BuilderAmount: shared.NewAmount(result.Team + result.Investor + result.Foundation),
		Overflow:      record.Overflow, WaterAfter: record.WaterAfter,
	})
}

// withCarriedRemainder adds the rounding remainder of the day before to the GPU
// node pool. Those coins are minted with the day they come from.
func (k Keeper) withCarriedRemainder(ctx context.Context, day, pool uint64) (uint64, error) {
	previous, err := k.DayRecords.Get(ctx, day-1)
	if errors.Is(err, collections.ErrNotFound) {
		return pool, nil
	}
	if err != nil {
		return 0, err
	}
	carried, err := shared.ParseAmount(previous.RemainderCarried)
	if err != nil {
		return 0, err
	}
	sum, overflow := shared.CheckedAddUint64(pool, carried)
	if overflow {
		return 0, fmt.Errorf("the GPU node pool overflows")
	}
	return sum, nil
}

// dayPools is what a closed day distributes: assigned goes to payees, and
// unowned belongs to a pool nobody has a weight in and moves to the vault.
func (k Keeper) dayPools(ctx context.Context, record types.DayRecord) (assigned, unowned uint64, err error) {
	var values [4]uint64
	for i, amount := range []shared.Amount{record.GpuAmount, record.GatewayAmount, record.ValidatorAmount, record.ValidatorTopUp} {
		if values[i], err = shared.ParseAmount(amount); err != nil {
			return 0, 0, err
		}
	}
	total, overflow := shared.CheckedSumUint64(values[:]...)
	if overflow {
		return 0, 0, fmt.Errorf("the pools of day %d overflow", record.Day)
	}
	if record.ValidatorTotalWeight == 0 {
		unowned = values[2] + values[3]
	}
	models, err := k.dayModels(ctx, record.Day)
	if err != nil {
		return 0, 0, err
	}
	for _, model := range models {
		gpu, err := shared.ParseAmount(model.GpuAmount)
		if err != nil {
			return 0, 0, err
		}
		gateway, err := shared.ParseAmount(model.GatewayAmount)
		if err != nil {
			return 0, 0, err
		}
		if model.GpuTotalWeight == 0 {
			unowned += gpu
		}
		if model.GatewayTotalWeight == 0 {
			unowned += gateway
		}
	}
	if unowned > total {
		return 0, 0, fmt.Errorf("the pools of day %d do not add up", record.Day)
	}
	return total - unowned, unowned, nil
}

// weightShare is what one GPU node or gateway row earns.
func weightShare(model types.DayModelFlow, row types.DayPayeeWeight) (uint64, error) {
	if row.ExcludedWeight > row.Weight {
		return 0, fmt.Errorf("excluded weight %d exceeds the weight %d", row.ExcludedWeight, row.Weight)
	}
	pool, total := model.GpuAmount, model.GpuTotalWeight
	if row.Role == types.RewardRole_REWARD_ROLE_GATEWAY {
		pool, total = model.GatewayAmount, model.GatewayTotalWeight
	}
	amount, err := shared.ParseAmount(pool)
	if err != nil {
		return 0, err
	}
	return types.ShareOf(amount, row.Weight-row.ExcludedWeight, total)
}

// sumRemainder adds up what the payees of the last closed day earn, a bounded
// number of rows per block, and stores what rounding left over. The result is
// the same wherever the sum was interrupted.
func (k Keeper) sumRemainder(ctx context.Context) error {
	cursor, err := optional(ctx, k.RemainderCursor)
	if err != nil || cursor == nil {
		return err
	}
	record, err := k.DayRecords.Get(ctx, cursor.Day)
	if err != nil {
		return err
	}
	start := collections.QuadPrefix[uint64, ModelKey, string, uint32](cursor.Day)
	rows := new(collections.Range[collections.Quad[uint64, ModelKey, string, uint32]]).StartInclusive(start)
	if cursor.PayeeAddress != "" {
		rows = rows.StartExclusive(collections.Join4(cursor.Day, modelKey(cursor.ModelId, cursor.ProfileVersion), cursor.PayeeAddress, uint32(cursor.Role)))
	}
	models, err := k.dayModels(ctx, cursor.Day)
	if err != nil {
		return err
	}
	byKey := make(map[string]types.DayModelFlow, len(models))
	for _, model := range models {
		byKey[modelMapKey(model.ModelId, model.ProfileVersion)] = model
	}
	read, finished := 0, true
	if err := k.DayPayeeWeights.Walk(ctx, rows, func(key collections.Quad[uint64, ModelKey, string, uint32], row types.DayPayeeWeight) (bool, error) {
		if key.K1() != cursor.Day {
			return true, nil
		}
		if read == maxRemainderRowsPerBlock {
			finished = false
			return true, nil
		}
		read++
		cursor.ModelId, cursor.ProfileVersion, cursor.PayeeAddress, cursor.Role = row.ModelId, row.ProfileVersion, row.PayeeAddress, row.Role
		if row.Role == types.RewardRole_REWARD_ROLE_VALIDATOR {
			return false, nil
		}
		share, err := weightShare(byKey[modelMapKey(row.ModelId, row.ProfileVersion)], row)
		cursor.Weight += share
		return false, err
	}); err != nil {
		return err
	}
	if !finished {
		return k.RemainderCursor.Set(ctx, *cursor)
	}
	assigned, _, err := k.dayPools(ctx, record)
	if err != nil {
		return err
	}
	validators, err := k.validatorDayRows(ctx, record.Day)
	if err != nil {
		return err
	}
	earned := cursor.Weight
	for _, row := range validators {
		minted, err := shared.ParseAmount(row.MintedAmount)
		if err != nil {
			return err
		}
		earned += minted
	}
	if earned > assigned {
		return fmt.Errorf("day %d gives out %d of %d", record.Day, earned, assigned)
	}
	record.RemainderCarried = shared.NewAmount(assigned - earned)
	if err := k.DayRecords.Set(ctx, record.Day, record); err != nil {
		return err
	}
	return k.RemainderCursor.Remove(ctx)
}

func modelMapKey(modelID []byte, profileVersion uint32) string {
	return string(modelID) + string(shared.Uint32BE(profileVersion))
}
