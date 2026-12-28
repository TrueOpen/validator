package keeper

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"math/big"
	"sort"
	"strconv"

	"cosmossdk.io/collections"
	errorsmod "cosmossdk.io/errors"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/internal/blockstep"
	"github.com/TrueOpen/node/x/emission/types"
	hubtypes "github.com/TrueOpen/node/x/hub/types"
	"github.com/TrueOpen/node/x/shared/modulekit"
	shared "github.com/TrueOpen/node/x/shared/types"
)

const (
	// modelGateStakeCap is where dispatch stops counting a worker's stake, as a
	// multiple of the model's minimum (x/shared candidate_weight.go).
	modelGateStakeCap = uint64(3)
	// maxModelGatePrune bounds the samples of closed days removed per block.
	maxModelGatePrune = 1_024

	// modelGateReadSeconds is the least time between two reads of the pool on a
	// day, which bounds a day to 96 readings per model. A snapshot that comes
	// sooner waits, and the reading before it stays in force.
	modelGateReadSeconds = uint64(900)
	// modelGateSeenSeconds is how exactly the last second of a day is known.
	modelGateSeenSeconds = uint64(60)
	// modelGateRetryBlocks is the wait after a read that failed.
	modelGateRetryBlocks = int64(100)

	modelGateBasisPoints = 10_000

	// finishDays is the step that fixes the values of the ended days.
	finishDays = "finish the ended days"
)

// sampleModelGates keeps the readings of the pool that decide which models earn
// emission on a day.
//
// A reading is in force until the next one, and a day closes with the 10th
// percentile of its readings weighted by that time. Stake or nodes added around
// the close of a day therefore change nothing, and neither does a pool that was
// short for less than a tenth of the day.
//
// The steps fail one by one: a pool that cannot be read holds back neither the
// whitelist nor the rows of the day. It is never taken for a lack of stake: the
// reading before it stays in force, and a day without any reading closes with the
// last sample of each model.
func (k Keeper) sampleModelGates(ctx context.Context) error {
	day, ok := whitelistDay(ctx)
	if !ok {
		return nil
	}
	const readPool = "read the pool"
	modulekit.RunSteps(ctx, []modulekit.Step{
		{Name: "apply the whitelist", Run: func(ctx context.Context) error { return k.applyPendingWhitelist(ctx, day) }},
		{Name: finishDays, Run: func(ctx context.Context) error { return k.finishModelGateDays(ctx, day) }},
		{Name: "open the day", Run: func(ctx context.Context) error { return k.openModelGateDay(ctx, day) }},
		{Name: readPool, Run: func(ctx context.Context) error { return k.readModelGatePool(ctx, day) }},
		{Name: "remove closed days", Run: func(ctx context.Context) error { return k.pruneModelGate(ctx, day) }},
	}, func(ctx context.Context, step string, err error) {
		reportModelGate(ctx, step, day, err)
		if step != readPool {
			return
		}
		sdkCtx := sdk.UnwrapSDKContext(ctx)
		if err := k.ModelGateRetry.Set(ctx, sdkCtx.BlockHeight()+modelGateRetryBlocks); err != nil {
			sdkCtx.Logger().Error("the model gate cannot delay its next read", "module", types.ModuleName, "err", err)
		}
	})
	return nil
}

func reportModelGate(ctx context.Context, step string, day uint64, err error) {
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	sdkCtx.Logger().Error("the model gate failed", "module", types.ModuleName, "step", step, "day", day, "err", err)
	sdkCtx.EventManager().EmitEvent(sdk.NewEvent(types.EventTypeModelGateFailed,
		sdk.NewAttribute(types.AttributeKeyStep, step),
		sdk.NewAttribute(types.AttributeKeyDay, strconv.FormatUint(day, 10))))
}

func secondOfDay(ctx context.Context) uint64 {
	return uint64(sdk.UnwrapSDKContext(ctx).BlockTime().Unix() % whitelistSecondsPerDay)
}

// openModelGateDay gives every active model a row with the limits in force on the
// day, which a later whitelist change does not touch, and follows the time.
func (k Keeper) openModelGateDay(ctx context.Context, day uint64) error {
	opened, err := optional(ctx, k.ModelGateOpened)
	if err != nil {
		return err
	}
	second := secondOfDay(ctx)
	if opened != nil && *opened == day {
		seen, err := k.ModelGateSeen.Get(ctx, day)
		if err != nil || second < seen+modelGateSeenSeconds {
			return err
		}
		return k.ModelGateSeen.Set(ctx, day, second)
	}
	entries, err := k.activeWhitelist(ctx, day)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		key := collections.Join(day, whitelistKey(entry))
		// Genesis may have brought the row.
		if exists, err := k.ModelGateSamples.Has(ctx, key); err != nil {
			return err
		} else if exists {
			continue
		}
		if err := k.ModelGateSamples.Set(ctx, key, newModelGateSample(day, entry)); err != nil {
			return err
		}
	}
	if err := k.ModelGateSeen.Set(ctx, day, second); err != nil {
		return err
	}
	return k.ModelGateOpened.Set(ctx, day)
}

// readModelGatePool reads each pool snapshot once per day it is in force.
func (k Keeper) readModelGatePool(ctx context.Context, day uint64) error {
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	retry, err := optional(ctx, k.ModelGateRetry)
	if err != nil || (retry != nil && sdkCtx.BlockHeight() < *retry) {
		return err
	}
	pool, ok := k.hubKeeper.(types.HubPoolKeeper)
	if !ok {
		return errorsmod.Wrap(types.ErrModelGate, "the hub keeper cannot read the candidate pool")
	}
	// A snapshot without members dispatches nothing, so it says nothing about a
	// model. The first snapshot of a chain is one.
	snapshot, ok := pool.GetCurrentCandidatePool(sdkCtx)
	if !ok || snapshot.ActiveCount == 0 {
		return nil
	}
	second := secondOfDay(ctx)
	last, err := optional(ctx, k.ModelGateScan)
	if err != nil {
		return err
	}
	if last != nil && last.K1() == day && (bytes.Equal(last.K3(), snapshot.SnapshotId) || second < last.K2()+modelGateReadSeconds) {
		return nil
	}
	// Under a header dispatch refuses every node would weigh zero.
	if err := snapshot.ValidateWorkerWeightPolicy(); err != nil {
		return errorsmod.Wrap(types.ErrModelGate, err.Error())
	}
	if err := k.samplePool(ctx, pool, snapshot, day, second); err != nil {
		return err
	}
	if err := k.ModelGateRetry.Remove(ctx); err != nil {
		return err
	}
	return k.ModelGateScan.Set(ctx, collections.Join3(day, second, shared.Hash32Key(snapshot.SnapshotId)))
}

// modelGateModel gathers one whitelisted model while a snapshot is read.
type modelGateModel struct {
	key   ModelKey
	stake uint64
	// members holds the addresses each counted node is known by.
	members [][]string
	// workers are the nodes dispatch can draw for the model.
	workers []workerWeight
}

func (k Keeper) samplePool(ctx context.Context, pool types.HubPoolKeeper, snapshot hubtypes.CandidatePoolSnapshotState, day, second uint64) error {
	var models []modelGateModel
	index := map[string]int{}
	if err := k.ModelGateSamples.Walk(ctx, collections.NewPrefixedPairRange[uint64, ModelKey](day), func(key modelGateKey, _ types.DayModelFlow) (bool, error) {
		index[modelGateIndexKey(key.K2().K1(), key.K2().K2())] = len(models)
		models = append(models, modelGateModel{key: key.K2()})
		return false, nil
	}); err != nil {
		return err
	}
	if len(models) == 0 {
		return nil
	}
	if err := walkPoolMembers(ctx, pool, snapshot, func(member hubtypes.CandidatePoolMemberState) {
		addMemberToModels(ctx, pool, snapshot, member, index, models)
	}); err != nil {
		return err
	}
	for _, model := range models {
		reading := collections.Join(model.stake, countEntities(model.members))
		if err := k.ModelGateReadings.Set(ctx, collections.Join3(day, model.key, second), reading); err != nil {
			return err
		}
		if err := k.recordWorkerShares(ctx, day, model.key, model.workers); err != nil {
			return err
		}
	}
	return nil
}

func modelGateIndexKey(modelID []byte, profileVersion uint32) string {
	return string(modelID) + string(shared.Uint32BE(profileVersion))
}

// walkPoolMembers visits the members of a snapshot in slot order. A member the
// hub cannot read is left out, as dispatch would leave it out. A snapshot none of
// whose members can be read is an error, not an empty pool.
func walkPoolMembers(ctx context.Context, pool types.HubPoolKeeper, snapshot hubtypes.CandidatePoolSnapshotState, visit func(hubtypes.CandidatePoolMemberState)) error {
	_, _, segments, ok := pool.GetCandidatePoolLayout(ctx, snapshot.SnapshotId)
	if !ok {
		return errorsmod.Wrap(types.ErrModelGate, "the candidate pool has no layout")
	}
	visited, read := 0, 0
	for segment := uint32(0); segment < segments; segment++ {
		bitmap, err := pool.CandidatePoolSegmentBitmap(ctx, snapshot.SnapshotId, segment)
		if err != nil {
			return err
		}
		for bit := 0; bit < len(bitmap)*8; bit++ {
			if bitmap[bit/8]&(1<<(bit%8)) == 0 {
				continue
			}
			if visited == types.MaxModelGateMembers {
				sdk.UnwrapSDKContext(ctx).Logger().Error("the model gate left out part of the candidate pool", "limit", types.MaxModelGateMembers)
				return nil
			}
			visited++
			slot := uint64(segment)*uint64(len(bitmap))*8 + uint64(bit)
			if slot > math.MaxUint32 {
				return errorsmod.Wrap(types.ErrModelGate, "candidate slot overflow")
			}
			member, _, err := pool.ResolveCandidatePoolMember(ctx, snapshot.SnapshotId, uint32(slot))
			if err != nil {
				sdk.UnwrapSDKContext(ctx).Logger().Error("the model gate cannot read a pool member", "slot", slot, "err", err)
				continue
			}
			read++
			visit(member)
		}
	}
	if read == 0 {
		return errorsmod.Wrap(types.ErrModelGate, "no member of the candidate pool can be read")
	}
	return nil
}

// addMemberToModels credits one node to the whitelisted models it serves. Its
// stake is divided evenly over them, so one deposit never counts twice, and each
// part counts up to the multiple dispatch honors.
func addMemberToModels(ctx context.Context, pool types.HubPoolKeeper, snapshot hubtypes.CandidatePoolSnapshotState, member hubtypes.CandidatePoolMemberState, index map[string]int, models []modelGateModel) {
	if member.WeightInputs == nil {
		return
	}
	active, err := shared.ParseAmount(member.WeightInputs.ActiveBond)
	if err != nil {
		return
	}
	type service struct {
		model   int
		minimum uint64
	}
	var served []service
	for _, profile := range member.WeightInputs.Profiles {
		if profile == nil {
			continue
		}
		model, listed := index[modelGateIndexKey(profile.ModelId, profile.ProfileVersion)]
		if !listed {
			continue
		}
		// A node dispatch would not choose earns nothing on the model. Where the
		// hub admits nodes without a bond, they still do not count here: they
		// would make entities free.
		weight, err := hubtypes.FrozenWorkerCandidateWeight(snapshot, member.WeightInputs, profile)
		if err != nil || weight == 0 {
			continue
		}
		models[model].workers = append(models[model].workers, workerWeight{operator: member.OperatorAddress, weight: uint64(weight), bond: active})
		minimum, err := shared.ParseAmount(profile.MinStakeSnapshot)
		if err != nil || active < minimum {
			continue
		}
		served = append(served, service{model: model, minimum: minimum})
	}
	if len(served) == 0 {
		return
	}
	part := active / uint64(len(served))
	addresses := modelGateAddresses(ctx, pool, member.OperatorAddress)
	for _, s := range served {
		model := &models[s.model]
		model.stake = shared.SaturatingAddUint64(model.stake, min(part, shared.SaturatingMulUint64(s.minimum, modelGateStakeCap)))
		model.members = append(model.members, addresses)
	}
}

// modelGateAddresses lists the addresses that tie a node to its owner: the
// operator, its service address and the accounts that paid the bond. Addresses a
// node may name without the owner's consent (stake owner, revenue recipient,
// authorized funders) are left out: one node naming the addresses of two others
// would merge them and could push a competitor's model below min_entities.
func modelGateAddresses(ctx context.Context, pool types.HubPoolKeeper, operator string) []string {
	addresses := []string{operator}
	if key, err := pool.GetCurrentServiceKey(ctx, shared.ParticipantTypeCortexNode, operator); err == nil && key.ServiceAddress != "" {
		addresses = append(addresses, key.ServiceAddress)
	}
	if bond, err := pool.GetServiceBondState(ctx, operator); err == nil {
		for _, funder := range bond.BondFunderAddresses {
			if funder != "" {
				addresses = append(addresses, funder)
			}
		}
	}
	return addresses
}

// countEntities counts the groups of nodes that share no address, directly or
// through other nodes.
func countEntities(members [][]string) uint32 {
	parent := make([]int, len(members))
	find := func(i int) int {
		for parent[i] != i {
			parent[i] = parent[parent[i]]
			i = parent[i]
		}
		return i
	}
	owner := make(map[string]int, len(members)*2)
	entities := uint32(0)
	for i, addresses := range members {
		parent[i] = i
		entities++
		for _, address := range addresses {
			first, seen := owner[address]
			if !seen {
				owner[address] = i
				continue
			}
			if a, b := find(first), find(i); a != b {
				parent[b] = a
				entities--
			}
		}
	}
	return entities
}

func newModelGateSample(day uint64, entry types.WhitelistEntry) types.DayModelFlow {
	zero := shared.NewAmount(0)
	return types.DayModelFlow{
		Day: day, ModelId: entry.ModelId, ProfileVersion: entry.ProfileVersion,
		Amount: zero, CountedAmount: zero, LowestPoolStake: zero, ModelCap: zero,
		ConcentrationExcludedAmount: zero, GpuAmount: zero, GatewayAmount: zero,
		MinPoolStake: entry.MinPoolStake, MinEntities: entry.MinEntities, CapMultiplierBps: entry.CapMultiplierBps,
	}
}

// timedValue is a value and the seconds it was in force.
type timedValue struct{ value, seconds uint64 }

// lowPercentile returns the lowest value such that it and the values below it
// were in force for at least bps of the time. values must not be empty.
func lowPercentile(values []timedValue, bps uint64) uint64 {
	sort.Slice(values, func(i, j int) bool { return values[i].value < values[j].value })
	total := uint64(0)
	for _, v := range values {
		total += v.seconds
	}
	passed := uint64(0)
	for _, v := range values {
		passed += v.seconds
		if passed*modelGateBasisPoints >= total*bps {
			return v.value
		}
	}
	return values[len(values)-1].value
}

// modelGateDayValue fills in the stake and the entities a day closes with. from
// is the day they were read on: the day itself, or without a reading the newest
// day before it that had one. It reports false for a model never read.
func (s WhitelistStore) modelGateDayValue(ctx context.Context, row types.DayModelFlow, seen uint64) (filled types.DayModelFlow, from uint64, found bool, err error) {
	key := modelKey(row.ModelId, row.ProfileVersion)
	var starts []uint64
	var stakes, entities []timedValue
	if err := s.ModelGateReadings.Walk(ctx, collections.NewSuperPrefixedTripleRange[uint64, ModelKey, uint64](row.Day, key),
		func(at modelGateReadingKey, reading modelGateReading) (bool, error) {
			starts = append(starts, at.K3())
			stakes = append(stakes, timedValue{value: reading.K1()})
			entities = append(entities, timedValue{value: uint64(reading.K2())})
			return false, nil
		}); err != nil {
		return row, 0, false, err
	}
	if len(starts) == 0 {
		last, err := s.ModelGateLast.Get(ctx, key)
		if errors.Is(err, collections.ErrNotFound) {
			return row, 0, false, nil
		}
		row.LowestPoolStake, row.LowestEntityCount = last.LowestPoolStake, last.LowestEntityCount
		return row, last.Day, err == nil, err
	}
	for i, start := range starts {
		end := seen
		if i+1 < len(starts) {
			end = starts[i+1]
		}
		// A reading counts for a second at least, or a day with a single block
		// would have no time at all.
		seconds := uint64(1)
		if end > start {
			seconds = end - start
		}
		stakes[i].seconds, entities[i].seconds = seconds, seconds
	}
	row.LowestPoolStake = shared.NewAmount(lowPercentile(stakes, types.ModelGatePercentileBps))
	row.LowestEntityCount = uint32(lowPercentile(entities, types.ModelGatePercentileBps))
	return row, row.Day, true, nil
}

// finishModelGateDays fixes the values of the days that have ended. A day keeps
// its readings until this succeeds, and gateModel refuses it until then. A day that
// fails is tried again in the next block and does not hold back the others.
func (k Keeper) finishModelGateDays(ctx context.Context, today uint64) error {
	open, err := k.ModelGateSeen.Iterate(ctx, new(collections.Range[uint64]).EndExclusive(today))
	if err != nil {
		return err
	}
	ended, err := open.Keys()
	if err != nil {
		return err
	}
	for _, day := range ended {
		if err := blockstep.Run(ctx, func(ctx context.Context) error {
			seen, err := k.ModelGateSeen.Get(ctx, day)
			if err != nil {
				return err
			}
			return k.finishModelGateDay(ctx, day, seen)
		}); err != nil {
			reportModelGate(ctx, finishDays, day, err)
		}
	}
	return nil
}

func (k Keeper) finishModelGateDay(ctx context.Context, day, seen uint64) error {
	var rows []types.DayModelFlow
	if err := k.ModelGateSamples.Walk(ctx, collections.NewPrefixedPairRange[uint64, ModelKey](day), func(_ modelGateKey, row types.DayModelFlow) (bool, error) {
		rows = append(rows, row)
		return false, nil
	}); err != nil {
		return err
	}
	total := uint64(0)
	for _, row := range rows {
		model := modelKey(row.ModelId, row.ProfileVersion)
		row, from, found, err := k.modelGateDayValue(ctx, row, seen)
		if err != nil {
			return err
		}
		if !found {
			if err := k.ModelGateSamples.Remove(ctx, collections.Join(day, model)); err != nil {
				return err
			}
			emitModelGateEvent(ctx, types.EventTypeModelGateUnsampled, row)
			continue
		}
		stake, err := shared.ParseAmount(row.LowestPoolStake)
		if err != nil {
			return err
		}
		total = shared.SaturatingAddUint64(total, stake)
		if err := k.ModelGateSamples.Set(ctx, collections.Join(day, model), row); err != nil {
			return err
		}
		if from != day {
			emitModelGateEvent(ctx, types.EventTypeModelGateSampleReused, row, sdk.NewAttribute(types.AttributeKeySampleDay, strconv.FormatUint(from, 10)))
			continue
		}
		// A day that is finished late leaves the sample of a later one. A row that
		// cannot be read is replaced.
		if last, err := k.ModelGateLast.Get(ctx, model); err == nil && last.Day > day {
			continue
		}
		if err := k.ModelGateLast.Set(ctx, model, row); err != nil {
			return err
		}
	}
	if err := k.ModelGateReadings.Clear(ctx, collections.NewPrefixedTripleRange[uint64, ModelKey, uint64](day)); err != nil {
		return err
	}
	if err := k.ModelGateSeen.Remove(ctx, day); err != nil {
		return err
	}
	return k.ModelGateTotals.Set(ctx, day, total)
}

func emitModelGateEvent(ctx context.Context, kind string, row types.DayModelFlow, extra ...sdk.Attribute) {
	sdk.UnwrapSDKContext(ctx).EventManager().EmitEvent(sdk.NewEvent(kind, append([]sdk.Attribute{
		sdk.NewAttribute(types.AttributeKeyDay, strconv.FormatUint(row.Day, 10)),
		sdk.NewAttribute(types.AttributeKeyModelID, hex.EncodeToString(row.ModelId)),
		sdk.NewAttribute(types.AttributeKeyProfileVersion, strconv.FormatUint(uint64(row.ProfileVersion), 10)),
	}, extra...)...))
}

// pruneModelGate removes samples of settled days. The closed DayModelFlow keeps
// their values.
func (k Keeper) pruneModelGate(ctx context.Context, today uint64) error {
	oldest, err := k.oldestUnsettledDay(ctx)
	if errors.Is(err, collections.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	closed := func(day uint64) bool { return day < oldest && day < today }
	var samples []modelGateKey
	if err := k.ModelGateSamples.Walk(ctx, nil, func(key modelGateKey, _ types.DayModelFlow) (bool, error) {
		if !closed(key.K1()) || len(samples) == maxModelGatePrune {
			return true, nil
		}
		samples = append(samples, key)
		return false, nil
	}); err != nil {
		return err
	}
	for _, key := range samples {
		if err := k.ModelGateSamples.Remove(ctx, key); err != nil {
			return err
		}
	}
	var totals []uint64
	if err := k.ModelGateTotals.Walk(ctx, nil, func(day uint64, _ uint64) (bool, error) {
		if !closed(day) || len(totals) == maxModelGatePrune {
			return true, nil
		}
		totals = append(totals, day)
		return false, nil
	}); err != nil {
		return err
	}
	for _, day := range totals {
		if err := k.ModelGateTotals.Remove(ctx, day); err != nil {
			return err
		}
	}
	return nil
}

// modelGateSample returns the values and the limits of a finished day, for the
// closed DayModelFlow. It reports false for a model without any sample.
func (k Keeper) modelGateSample(ctx context.Context, day uint64, key ModelKey) (types.DayModelFlow, bool, error) {
	sample, err := k.ModelGateSamples.Get(ctx, collections.Join(day, key))
	if errors.Is(err, collections.ErrNotFound) {
		return types.DayModelFlow{}, false, nil
	}
	return sample, err == nil, err
}

// gateModel tells how much of a model's flow counts on a day. day must be the
// next day to close, and flow the qualified flow less the concentration
// deduction. The caller settles counted, not flow.
//
//	model_cap = floor(max_out * stake / total stake * cap_multiplier)
//	counted   = min(flow, floor(model_cap * 1000000 / emission_rate_ppm))
//
// stake is the pool stake the day closes with (sampleModelGates) and total stake
// its sum over the whitelisted models. Nothing counts below either minimum. A
// model that was never sampled has no stake to compute a cap from: nothing counts
// either, but its outcome stays UNSPECIFIED, which is not a lack of stake.
func (k Keeper) gateModel(ctx context.Context, day uint64, key ModelKey, flow uint64) (counted, modelCap uint64, outcome types.ModelDayOutcome, err error) {
	fail := func(err error) (uint64, uint64, types.ModelDayOutcome, error) {
		return 0, 0, types.ModelDayOutcome_MODEL_DAY_OUTCOME_UNSPECIFIED, errorsmod.Wrapf(types.ErrModelGate, "day %d: %v", day, err)
	}
	maxOut, ratePPM, err := k.modelGateDayLimits(ctx, day)
	if err != nil {
		return fail(err)
	}
	if unfinished, err := k.ModelGateSeen.Has(ctx, day); err != nil {
		return fail(err)
	} else if unfinished {
		return fail(errors.New("the samples of the day are not finished"))
	}
	sample, found, err := k.modelGateSample(ctx, day, key)
	if err != nil {
		return fail(err)
	}
	if !found {
		return 0, 0, types.ModelDayOutcome_MODEL_DAY_OUTCOME_UNSPECIFIED, nil
	}
	stake, err := shared.ParseAmount(sample.LowestPoolStake)
	if err != nil {
		return fail(err)
	}
	minimum, err := shared.ParseAmount(sample.MinPoolStake)
	if err != nil {
		return fail(err)
	}
	total, err := k.ModelGateTotals.Get(ctx, day)
	if err != nil {
		return fail(err)
	}
	modelCap = modelPayCap(maxOut, stake, total, sample.CapMultiplierBps)
	switch {
	case stake < minimum:
		return 0, modelCap, types.ModelDayOutcome_MODEL_DAY_OUTCOME_LOW_STAKE, nil
	case sample.LowestEntityCount < sample.MinEntities:
		return 0, modelCap, types.ModelDayOutcome_MODEL_DAY_OUTCOME_FEW_ENTITIES, nil
	}
	if limit := flowForPay(modelCap, ratePPM); flow > limit {
		return limit, modelCap, types.ModelDayOutcome_MODEL_DAY_OUTCOME_CAPPED, nil
	}
	return flow, modelCap, types.ModelDayOutcome_MODEL_DAY_OUTCOME_COUNTED, nil
}

// modelGateDayLimits returns the largest order-driven pay of the next day to
// close, or of a day that was set aside, and the emission rate it is computed with.
func (k Keeper) modelGateDayLimits(ctx context.Context, day uint64) (maxOut, ratePPM uint64, err error) {
	bucket, err := k.bucketOfDay(ctx, day)
	if err != nil {
		return 0, 0, err
	}
	if next, overflow := shared.CheckedAddUint64(bucket.Day, 1); overflow || day != next || day < bucket.GenesisDay {
		return 0, 0, fmt.Errorf("the last closed day is %d", bucket.Day)
	}
	state := types.SettlementState{Day: day - bucket.GenesisDay}
	for _, field := range []struct {
		amount shared.Amount
		out    *uint64
	}{
		{bucket.Water, &state.Water}, {bucket.SupplySideStandard, &state.SupplyQuota},
		{bucket.BuilderSideStandard, &state.BuilderQuota}, {bucket.ValidatorFloor, &state.ValidatorFloor},
	} {
		if *field.out, err = shared.ParseAmount(field.amount); err != nil {
			return 0, 0, err
		}
	}
	params, err := k.modelGateParams(ctx, day)
	if err != nil {
		return 0, 0, err
	}
	// The limit does not depend on the flow, and SettleDay applies the decay.
	result, _, err := types.SettleDay(state, params.DailyParams(), 0)
	if err != nil {
		return 0, 0, err
	}
	return result.MaxOut, uint64(params.EmissionRatePpm), nil
}

// modelGateParams returns the parameters the day settles with: the ones already
// written into its record, else an accepted update that is due, else the
// current ones.
func (k Keeper) modelGateParams(ctx context.Context, day uint64) (types.EmissionParamsV1, error) {
	record, err := k.DayRecords.Get(ctx, day)
	if err != nil && !errors.Is(err, collections.ErrNotFound) {
		return types.EmissionParamsV1{}, err
	}
	if err == nil && record.Params.SchemaVersion != 0 {
		return record.Params, nil
	}
	next, err := optional(ctx, k.NextParams)
	if err != nil {
		return types.EmissionParamsV1{}, err
	}
	meta, err := optional(ctx, k.NextParamsMeta)
	if err != nil {
		return types.EmissionParamsV1{}, err
	}
	if next != nil && meta != nil && meta.EffectiveDay <= day {
		return *next, nil
	}
	return k.Params.Get(ctx)
}

// modelPayCap is floor(maxOut * stake * multiplierBps / (total * 10000)), at
// most the largest uint64.
func modelPayCap(maxOut, stake, total uint64, multiplierBps uint32) uint64 {
	if total == 0 {
		return 0
	}
	product := new(big.Int).SetUint64(maxOut)
	product.Mul(product, new(big.Int).SetUint64(stake))
	product.Mul(product, new(big.Int).SetUint64(uint64(multiplierBps)))
	divisor := new(big.Int).SetUint64(total)
	divisor.Mul(divisor, big.NewInt(modelGateBasisPoints))
	return saturatingUint64(product.Quo(product, divisor))
}

// flowForPay is the flow that earns pay at the emission rate. At a rate of zero,
// which the parameters refuse, no flow earns anything and none needs a limit.
func flowForPay(pay, ratePPM uint64) uint64 {
	if ratePPM == 0 {
		return math.MaxUint64
	}
	product := new(big.Int).SetUint64(pay)
	product.Mul(product, new(big.Int).SetUint64(types.EmissionRateDenominator))
	return saturatingUint64(product.Quo(product, new(big.Int).SetUint64(ratePPM)))
}

func saturatingUint64(value *big.Int) uint64 {
	if !value.IsUint64() {
		return math.MaxUint64
	}
	return value.Uint64()
}

// importModelGate restores the open days from day_model_flows. An open row
// carries the limits of the day only when the model has a sample, which becomes a
// reading from the start of the day. The newest row of a model, closed or not, is
// its last sample.
func (s WhitelistStore) importModelGate(ctx context.Context, gs types.GenesisState) error {
	unsettled := unsettledModelFlows(gs)
	for i, flow := range gs.DayModelFlows {
		open := unsettled(flow)
		if flow.CapMultiplierBps == 0 || (!open && flow.Outcome == types.ModelDayOutcome_MODEL_DAY_OUTCOME_UNSPECIFIED) {
			continue
		}
		stake, err := shared.ParseAmount(flow.LowestPoolStake)
		if err != nil {
			return fmt.Errorf("day_model_flows[%d]: %w", i, err)
		}
		key := modelKey(flow.ModelId, flow.ProfileVersion)
		sample := newModelGateSample(flow.Day, types.WhitelistEntry{
			ModelId: flow.ModelId, ProfileVersion: flow.ProfileVersion,
			MinPoolStake: flow.MinPoolStake, MinEntities: flow.MinEntities, CapMultiplierBps: flow.CapMultiplierBps,
		})
		last := sample
		last.LowestPoolStake, last.LowestEntityCount = flow.LowestPoolStake, flow.LowestEntityCount
		known, err := s.ModelGateLast.Get(ctx, key)
		if err != nil && !errors.Is(err, collections.ErrNotFound) {
			return fmt.Errorf("day_model_flows[%d]: %w", i, err)
		}
		if err != nil || known.Day < flow.Day {
			if err := s.ModelGateLast.Set(ctx, key, last); err != nil {
				return fmt.Errorf("day_model_flows[%d]: %w", i, err)
			}
		}
		if !open {
			continue
		}
		if err := s.ModelGateSamples.Set(ctx, collections.Join(flow.Day, key), sample); err != nil {
			return fmt.Errorf("day_model_flows[%d]: %w", i, err)
		}
		if err := s.ModelGateReadings.Set(ctx, collections.Join3(flow.Day, key, uint64(0)), collections.Join(stake, flow.LowestEntityCount)); err != nil {
			return fmt.Errorf("day_model_flows[%d]: %w", i, err)
		}
		if err := s.ModelGateSeen.Set(ctx, flow.Day, 0); err != nil {
			return fmt.Errorf("day_model_flows[%d]: %w", i, err)
		}
	}
	return nil
}

// exportModelGate writes the samples of the open days into day_model_flows, which
// exportDays has filled. A sampled model without flow gets a row of its own.
func (s WhitelistStore) exportModelGate(ctx context.Context, gs *types.GenesisState) error {
	rows := make(map[string]int, len(gs.DayModelFlows))
	rowKey := func(flow types.DayModelFlow) string {
		return string(shared.Uint64BE(flow.Day)) + modelGateIndexKey(flow.ModelId, flow.ProfileVersion)
	}
	for i, flow := range gs.DayModelFlows {
		rows[rowKey(flow)] = i
	}
	unsettled := unsettledModelFlows(*gs)
	if err := s.ModelGateSamples.Walk(ctx, nil, func(_ modelGateKey, sample types.DayModelFlow) (bool, error) {
		if !unsettled(sample) {
			return false, nil
		}
		seen, err := s.ModelGateSeen.Get(ctx, sample.Day)
		if err == nil {
			var found bool
			if sample, _, found, err = s.modelGateDayValue(ctx, sample, seen); err != nil || !found {
				return false, err
			}
		} else if !errors.Is(err, collections.ErrNotFound) {
			return false, err
		}
		i, exists := rows[rowKey(sample)]
		if !exists {
			gs.DayModelFlows = append(gs.DayModelFlows, sample)
			return false, nil
		}
		flow := &gs.DayModelFlows[i]
		if unsettled(*flow) {
			flow.LowestPoolStake, flow.LowestEntityCount = sample.LowestPoolStake, sample.LowestEntityCount
			flow.MinPoolStake, flow.MinEntities, flow.CapMultiplierBps = sample.MinPoolStake, sample.MinEntities, sample.CapMultiplierBps
		}
		return false, nil
	}); err != nil {
		return err
	}
	sort.SliceStable(gs.DayModelFlows, func(i, j int) bool {
		return rowKey(gs.DayModelFlows[i]) < rowKey(gs.DayModelFlows[j])
	})
	return nil
}

// unsettledModelFlows tells which rows belong to a day that is still to be settled.
func unsettledModelFlows(gs types.GenesisState) func(types.DayModelFlow) bool {
	aside := map[uint64]bool{}
	for _, record := range gs.DayRecords {
		if awaitsSettlement(record) {
			aside[record.Day] = true
		}
	}
	return func(flow types.DayModelFlow) bool {
		return (flow.Day > gs.Bucket.Day || aside[flow.Day]) && flow.Outcome == types.ModelDayOutcome_MODEL_DAY_OUTCOME_UNSPECIFIED
	}
}
