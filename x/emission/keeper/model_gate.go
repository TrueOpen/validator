package keeper

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"math/big"
	"sort"

	"cosmossdk.io/collections"
	errorsmod "cosmossdk.io/errors"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/emission/types"
	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

const (
	// modelGateStakeCap is where dispatch stops counting a worker's stake, as a
	// multiple of the model's minimum (x/shared candidate_weight.go).
	modelGateStakeCap = uint64(3)
	// maxModelGatePrune bounds the samples of closed days removed per block.
	maxModelGatePrune = 1_024

	modelGateBasisPoints = 10_000
)

// sampleModelGates records the lowest pool stake and entity count of the day.
//
// Every pool snapshot is sampled once on each UTC day it is in force, and a
// day's value is the lowest over its snapshots. Stake or nodes added around the
// close of a day therefore change nothing: the day keeps its lowest value.
func (k Keeper) sampleModelGates(ctx context.Context) error {
	day, ok := whitelistDay(ctx)
	if !ok {
		return nil
	}
	if err := k.applyPendingWhitelist(ctx, day); err != nil {
		return err
	}
	if err := k.pruneModelGate(ctx, day); err != nil {
		return err
	}
	pool, ok := k.hubKeeper.(types.HubPoolKeeper)
	if !ok {
		return errorsmod.Wrap(types.ErrModelGate, "the hub keeper cannot read the candidate pool")
	}
	// A snapshot without members dispatches nothing, so it says nothing about a
	// model. The first snapshot of a chain is one.
	snapshot, ok := pool.GetCurrentCandidatePool(sdk.UnwrapSDKContext(ctx))
	if !ok || snapshot.ActiveCount == 0 {
		return nil
	}
	current := collections.Join(day, snapshot.SnapshotId)
	last, err := k.ModelGateScan.Get(ctx)
	if err == nil && last.K1() == day && bytes.Equal(last.K2(), snapshot.SnapshotId) {
		return nil
	}
	if err != nil && !errors.Is(err, collections.ErrNotFound) {
		return err
	}
	// Under a header dispatch refuses every node would weigh zero, and each model
	// would keep that false low for the day.
	if err := snapshot.ValidateWorkerWeightPolicy(); err != nil {
		return errorsmod.Wrap(types.ErrModelGate, err.Error())
	}
	if err := k.samplePool(ctx, pool, snapshot, day); err != nil {
		return err
	}
	return k.ModelGateScan.Set(ctx, current)
}

// modelGateModel gathers one whitelisted model while a snapshot is read.
type modelGateModel struct {
	entry types.WhitelistEntry
	stake uint64
	// members holds the addresses each counted node is known by.
	members [][]string
}

func (k Keeper) samplePool(ctx context.Context, pool types.HubPoolKeeper, snapshot hubtypes.CandidatePoolSnapshotState, day uint64) error {
	var models []modelGateModel
	index := map[string]int{}
	if err := k.Whitelist.Walk(ctx, nil, func(_ ModelKey, entry types.WhitelistEntry) (bool, error) {
		if entry.Status == types.WhitelistStatus_WHITELIST_STATUS_ACTIVE {
			index[modelGateIndexKey(entry.ModelId, entry.ProfileVersion)] = len(models)
			models = append(models, modelGateModel{entry: entry})
		}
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
		if err := k.lowerModelGateSample(ctx, day, model.entry, model.stake, countEntities(model.members)); err != nil {
			return err
		}
	}
	return k.sumModelGateDay(ctx, day)
}

func modelGateIndexKey(modelID []byte, profileVersion uint32) string {
	return string(modelID) + string(shared.Uint32BE(profileVersion))
}

// walkPoolMembers visits the members of a snapshot in slot order. A member the
// hub cannot read is left out, as dispatch would leave it out.
func walkPoolMembers(ctx context.Context, pool types.HubPoolKeeper, snapshot hubtypes.CandidatePoolSnapshotState, visit func(hubtypes.CandidatePoolMemberState)) error {
	_, _, segments, ok := pool.GetCandidatePoolLayout(ctx, snapshot.SnapshotId)
	if !ok {
		return errorsmod.Wrap(types.ErrModelGate, "the candidate pool has no layout")
	}
	visited := 0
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
			visit(member)
		}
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

// lowerModelGateSample keeps the lowest values of the day. The row takes the
// limits in force on the day, which a later whitelist change does not touch.
func (k Keeper) lowerModelGateSample(ctx context.Context, day uint64, entry types.WhitelistEntry, stake uint64, entities uint32) error {
	key := collections.Join(day, whitelistKey(entry))
	sample, err := k.ModelGateSamples.Get(ctx, key)
	if errors.Is(err, collections.ErrNotFound) {
		sample = newModelGateSample(day, entry)
	} else if err != nil {
		return err
	} else {
		lowest, err := shared.ParseAmount(sample.LowestPoolStake)
		if err != nil {
			return err
		}
		stake, entities = min(stake, lowest), min(entities, sample.LowestEntityCount)
	}
	sample.LowestPoolStake, sample.LowestEntityCount = shared.NewAmount(stake), entities
	return k.ModelGateSamples.Set(ctx, key, sample)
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

func (s WhitelistStore) sumModelGateDay(ctx context.Context, day uint64) error {
	total := uint64(0)
	if err := s.ModelGateSamples.Walk(ctx, collections.NewPrefixedPairRange[uint64, ModelKey](day), func(_ modelGateKey, sample types.DayModelFlow) (bool, error) {
		stake, err := shared.ParseAmount(sample.LowestPoolStake)
		total = shared.SaturatingAddUint64(total, stake)
		return false, err
	}); err != nil {
		return err
	}
	return s.ModelGateTotals.Set(ctx, day, total)
}

// pruneModelGate removes samples of closed days. The closed DayModelFlow keeps
// their values.
func (k Keeper) pruneModelGate(ctx context.Context, today uint64) error {
	bucket, err := k.Bucket.Get(ctx)
	if errors.Is(err, collections.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	closed := func(day uint64) bool { return day <= bucket.Day && day < today }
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

// modelGateSample returns the lowest values and the limits of the day, for the
// closed DayModelFlow. It reports false for a model that was never sampled.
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
// stake is the lowest pool stake of the day and total stake its sum over the
// whitelisted models. Nothing counts below either minimum, or without a sample.
func (k Keeper) gateModel(ctx context.Context, day uint64, key ModelKey, flow uint64) (counted, modelCap uint64, outcome types.ModelDayOutcome, err error) {
	fail := func(err error) (uint64, uint64, types.ModelDayOutcome, error) {
		return 0, 0, types.ModelDayOutcome_MODEL_DAY_OUTCOME_UNSPECIFIED, errorsmod.Wrapf(types.ErrModelGate, "day %d: %v", day, err)
	}
	maxOut, ratePPM, err := k.modelGateDayLimits(ctx, day)
	if err != nil {
		return fail(err)
	}
	sample, found, err := k.modelGateSample(ctx, day, key)
	if err != nil {
		return fail(err)
	}
	if !found {
		return 0, 0, types.ModelDayOutcome_MODEL_DAY_OUTCOME_LOW_STAKE, nil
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
// close and the emission rate it is computed with.
func (k Keeper) modelGateDayLimits(ctx context.Context, day uint64) (maxOut, ratePPM uint64, err error) {
	bucket, err := k.Bucket.Get(ctx)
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

// importModelGate restores the samples of the open days from day_model_flows. An
// open row carries the limits of the day only when the model was sampled.
func (s WhitelistStore) importModelGate(ctx context.Context, gs types.GenesisState) error {
	for i, flow := range gs.DayModelFlows {
		if flow.CapMultiplierBps == 0 || !openModelFlow(flow, gs.Bucket) {
			continue
		}
		sample := newModelGateSample(flow.Day, types.WhitelistEntry{
			ModelId: flow.ModelId, ProfileVersion: flow.ProfileVersion,
			MinPoolStake: flow.MinPoolStake, MinEntities: flow.MinEntities, CapMultiplierBps: flow.CapMultiplierBps,
		})
		sample.LowestPoolStake, sample.LowestEntityCount = flow.LowestPoolStake, flow.LowestEntityCount
		if err := s.ModelGateSamples.Set(ctx, collections.Join(flow.Day, modelKey(flow.ModelId, flow.ProfileVersion)), sample); err != nil {
			return fmt.Errorf("day_model_flows[%d]: %w", i, err)
		}
	}
	var ordered []uint64
	if err := s.ModelGateSamples.Walk(ctx, nil, func(key modelGateKey, _ types.DayModelFlow) (bool, error) {
		if len(ordered) == 0 || ordered[len(ordered)-1] != key.K1() {
			ordered = append(ordered, key.K1())
		}
		return false, nil
	}); err != nil {
		return err
	}
	for _, day := range ordered {
		if err := s.sumModelGateDay(ctx, day); err != nil {
			return err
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
	if err := s.ModelGateSamples.Walk(ctx, nil, func(_ modelGateKey, sample types.DayModelFlow) (bool, error) {
		if !openModelFlow(sample, gs.Bucket) {
			return false, nil
		}
		i, exists := rows[rowKey(sample)]
		if !exists {
			gs.DayModelFlows = append(gs.DayModelFlows, sample)
			return false, nil
		}
		flow := &gs.DayModelFlows[i]
		if openModelFlow(*flow, gs.Bucket) {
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

func openModelFlow(flow types.DayModelFlow, bucket types.BucketState) bool {
	return flow.Day > bucket.Day && flow.Outcome == types.ModelDayOutcome_MODEL_DAY_OUTCOME_UNSPECIFIED
}
