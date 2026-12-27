package keeper

import (
	"context"
	"testing"

	"cosmossdk.io/collections"
	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/emission/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// tierCapacity is what a model carries at full utilization in these tests.
const tierCapacity = 10_000 * to1

func newTieredLedger(t *testing.T, mutate func(*types.EmissionParamsV1)) *ledgerFixture {
	f := newLedger(t)
	f.bank.quotaBps = 1_000
	params := types.DefaultParams()
	params.EmissionRateTiers = types.RecommendedEmissionRateTiers()
	if mutate != nil {
		mutate(&params)
	}
	require.NoError(t, params.Validate())
	require.NoError(t, f.k.Params.Set(f.ctx, params))
	f.block(testGenesisDay)
	return f
}

// sample stands for the readings of the pool on the last day.
func (f *ledgerFixture) sample(model byte, stake uint64, entities uint32) {
	f.t.Helper()
	day, _ := ledgerDay(f.last)
	require.NoError(f.t, f.k.ModelGateSamples.Set(f.last, collections.Join(day, modelKey(testModel(model), 1)), types.DayModelFlow{
		LowestPoolStake: shared.NewAmount(stake), LowestEntityCount: entities,
	}))
}

// use gives model 1 an order of bps of its capacity and closes the day.
func (f *ledgerFixture) use(bps uint64, entities uint32) types.DayModelFlow {
	f.t.Helper()
	day, _ := ledgerDay(f.last)
	f.sample(1, tierCapacity*10, entities)
	f.send(f.order(1, 10, 20, tierCapacity/10_000*bps))
	f.block(day + 1)
	return f.model(day)
}

func TestModelInUseEarnsALowerRate(t *testing.T) {
	f := newTieredLedger(t, nil)
	row := f.use(549, 3)
	require.Equal(t, uint32(549), row.UtilizationBps)
	require.Equal(t, uint32(330_000), row.EmissionRatePpm)
	require.Equal(t, uint64(549*to1*33/100), units(t, f.record(row.Day).Pay))

	row = f.use(550, 3)
	require.Equal(t, uint32(215_000), row.EmissionRatePpm)
	require.Equal(t, uint64(550*to1), units(t, row.CountedAmount))
	record := f.record(row.Day)
	require.Equal(t, uint64(550*to1), units(t, record.QualifiedFlow))
	require.InDelta(t, float64(550*to1)*0.215, float64(units(t, record.Pay)), 1)
	f.checkBooks()
}

// Two models with the same flow and different rates share the pools by what each earns.
func TestModelsShareThePoolsByRate(t *testing.T) {
	f := newTieredLedger(t, nil)
	f.sample(1, tierCapacity*10, 3)
	f.sample(2, tierCapacity*10_000, 3)
	f.send(f.order(1, 10, 20, 5_000*to1))
	f.send(f.order(2, 11, 21, 5_000*to1))
	f.block(testGenesisDay + 1)
	models, err := f.k.dayModels(f.last, testGenesisDay)
	require.NoError(t, err)
	require.Equal(t, uint32(100_000), models[0].EmissionRatePpm)
	require.Equal(t, uint32(330_000), models[1].EmissionRatePpm)
	require.InDelta(t, 500*float64(to1)*29/33, float64(units(t, models[0].GpuAmount)), 2)
	require.InDelta(t, 1_650*float64(to1)*29/33, float64(units(t, models[1].GpuAmount)), 2)
	require.InDelta(t, 100*float64(to1), float64(units(t, models[1].GatewayAmount)), 2)
	require.InDelta(t, 2_150*float64(to1), float64(units(t, f.record(testGenesisDay).Pay)), 2)
	f.checkBooks()
}

func TestRateFollowsTheAverage(t *testing.T) {
	f := newTieredLedger(t, func(p *types.EmissionParamsV1) { p.EmissionRateAverageDays = 4 })
	require.Equal(t, uint32(100_000), f.use(4_000, 3).EmissionRatePpm, "one busy day is enough")
	for i, want := range []uint32{
		165_000, // (4000 + 100) / 4 = 1025
		165_000, // 1050
		165_000, // 1075
		330_000, // the busy day has left the window
	} {
		row := f.use(100, 3)
		require.Equal(t, uint32(100), row.UtilizationBps)
		require.Equal(t, want, row.EmissionRatePpm, "quiet day %d", i+1)
	}
	// A day without orders counts as unused: (600 + 100 + 100) / 4 = 200.
	day, _ := ledgerDay(f.last)
	f.block(day + 1)
	require.Equal(t, uint32(215_000), f.use(600, 3).EmissionRatePpm)
	f.checkBooks()
}

func TestRateRisesOnlyBelowTheMargin(t *testing.T) {
	f := newTieredLedger(t, func(p *types.EmissionParamsV1) { p.EmissionRateRaiseMarginBps = 1_000 })
	require.Equal(t, uint32(165_000), f.use(1_000, 3).EmissionRatePpm)
	require.Equal(t, uint32(165_000), f.use(950, 3).EmissionRatePpm)
	require.Equal(t, uint32(215_000), f.use(900, 3).EmissionRatePpm)
	require.Equal(t, uint32(165_000), f.use(1_000, 3).EmissionRatePpm)
}

func TestFewEntitiesEarnTheLastTier(t *testing.T) {
	f := newTieredLedger(t, func(p *types.EmissionParamsV1) { p.EmissionRateMinEntities = 3 })
	require.Equal(t, uint32(100_000), f.use(1, 2).EmissionRatePpm)
	require.Equal(t, uint32(330_000), f.use(1, 3).EmissionRatePpm)
}

// Flow the limits exclude is no use of the model.
func TestUtilizationLeavesOutExcludedFlow(t *testing.T) {
	f := newTieredLedger(t, nil)
	f.sample(1, tierCapacity*10, 3)
	f.send(f.order(1, 10, 20, 1_000*to1))
	key := collections.Join(testGenesisDay, modelKey(testModel(1), 1))
	row, err := f.k.DayModelFlows.Get(f.last, key)
	require.NoError(t, err)
	require.NoError(t, f.k.setModelRate(f.last, f.record(testGenesisDay).Params, &row, 400*to1))
	require.Equal(t, uint32(400), row.UtilizationBps)
	// Without a sample the stake is not known, and the lowest rate applies.
	require.NoError(t, f.k.ModelGateSamples.Remove(f.last, key))
	require.NoError(t, f.k.setModelRate(f.last, f.record(testGenesisDay).Params, &row, 1))
	require.Equal(t, types.MaxUtilizationBps, row.UtilizationBps)
	require.Equal(t, uint32(100_000), row.EmissionRatePpm)
}

func TestWithoutTiersTheRowHasNoRate(t *testing.T) {
	f := newTieredLedger(t, func(p *types.EmissionParamsV1) { p.EmissionRateTiers = nil })
	row := f.use(9_000, 1)
	require.Zero(t, row.EmissionRatePpm)
	require.Zero(t, row.UtilizationBps)
	require.Equal(t, uint64(9_000*to1*33/100), units(t, f.record(row.Day).Pay))
}

// The cap of a model bounds its pay, so at a lower rate more flow fits under it.
func TestModelCapUsesTheRateOfTheModel(t *testing.T) {
	k, ctx, host := newGateFixture(t, gateGenesis(gateEntry(1, 1, 1, 10_000)))
	host.snapshot(1, threeNodes(300, 1))
	require.NoError(t, k.sampleModelGates(ctx))
	finishGateDay(t, k, ctx)
	key := modelKey(gateModelID(1), 1)
	base, limit, _, err := k.gateModel(ctx, gateDay, key, ^uint64(0), 0)
	require.NoError(t, err)
	require.Equal(t, flowForPay(limit, 330_000), base)
	counted, same, _, err := k.gateModel(ctx, gateDay, key, ^uint64(0), 100_000)
	require.NoError(t, err)
	require.Equal(t, limit, same)
	require.Equal(t, flowForPay(limit, 100_000), counted)
	var passed uint32
	_, err = applyModelGate(ctx, rateGate{&passed}, &types.DayModelFlow{ModelId: gateModelID(1), ProfileVersion: 1, EmissionRatePpm: 7}, 1)
	require.NoError(t, err)
	require.Equal(t, uint32(7), passed)
}

// rateGate records the rate it is called with.
type rateGate struct{ rate *uint32 }

func (g rateGate) gateModel(_ context.Context, _ uint64, _ ModelKey, flow uint64, rate uint32) (uint64, uint64, types.ModelDayOutcome, error) {
	*g.rate = rate
	return flow, 0, 0, nil
}

func (g rateGate) modelGateSample(context.Context, uint64, ModelKey) (types.DayModelFlow, bool, error) {
	return types.DayModelFlow{}, false, nil
}
