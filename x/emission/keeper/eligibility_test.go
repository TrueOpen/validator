package keeper

import (
	"errors"
	"testing"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/emission/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// weigh records the dispatch weights of the nodes of model 1 for the last day.
func (f *ledgerFixture) weigh(weights map[byte]uint64) {
	f.t.Helper()
	day, _ := ledgerDay(f.last)
	var workers []workerWeight
	for b := byte(0); b < 255; b++ {
		if weights[b] != 0 {
			workers = append(workers, workerWeight{operator: who(b).String(), weight: weights[b]})
		}
	}
	require.NoError(f.t, f.k.recordWorkerShares(f.last, day, modelKey(testModel(1), 1), workers))
}

func (f *ledgerFixture) model(day uint64) types.DayModelFlow {
	f.t.Helper()
	row, err := f.k.DayModelFlows.Get(f.last, collections.Join(day, modelKey(testModel(1), 1)))
	require.NoError(f.t, err)
	return row
}

func (f *ledgerFixture) weight(day uint64, payee byte, role types.RewardRole) types.DayPayeeWeight {
	f.t.Helper()
	row, err := f.k.DayPayeeWeights.Get(f.last, collections.Join4(day, modelKey(testModel(1), 1), who(payee).String(), uint32(role)))
	require.NoError(f.t, err)
	return row
}

func (f *ledgerFixture) excluded(day uint64, gateway, worker byte) uint64 {
	f.t.Helper()
	row, err := f.k.DayDispatchFlows.Get(f.last, collections.Join4(day, who(gateway).String(), modelKey(testModel(1), 1), who(worker).String()))
	require.NoError(f.t, err)
	return units(f.t, row.ExcludedAmount)
}

// checkExclusions proves that the excluded amounts of a day are the same in the
// flows, the weights and the model.
func (f *ledgerFixture) checkExclusions(day uint64) {
	f.t.Helper()
	model := f.model(day)
	excluded, gpu, gateway := uint64(0), uint64(0), uint64(0)
	require.NoError(f.t, f.k.DayDispatchFlows.Walk(f.last, collections.NewPrefixedQuadRange[uint64, string, ModelKey, string](day), func(_ dispatchFlowKey, row types.DayDispatchFlow) (bool, error) {
		excluded += units(f.t, row.ExcludedAmount)
		return false, nil
	}))
	require.Equal(f.t, excluded, units(f.t, model.ConcentrationExcludedAmount))
	require.NoError(f.t, f.k.DayPayeeWeights.Walk(f.last, nil, func(key collections.Quad[uint64, ModelKey, string, uint32], row types.DayPayeeWeight) (bool, error) {
		if key.K1() != day {
			return false, nil
		}
		require.LessOrEqual(f.t, row.ExcludedWeight, row.Weight)
		switch row.Role {
		case types.RewardRole_REWARD_ROLE_GATEWAY:
			gateway += row.Weight - row.ExcludedWeight
		case types.RewardRole_REWARD_ROLE_CHECKER:
			require.Zero(f.t, row.ExcludedWeight)
			gpu += row.Weight
		default:
			gpu += row.Weight - row.ExcludedWeight
		}
		return false, nil
	}))
	require.Equal(f.t, gpu, model.GpuTotalWeight)
	require.Equal(f.t, gateway, model.GatewayTotalWeight)
}

const (
	inferenceRole = types.RewardRole_REWARD_ROLE_INFERENCE
	gatewayRole   = types.RewardRole_REWARD_ROLE_GATEWAY
)

// Flow above the limit leaves the totals of the day. A gateway within the limit,
// and its large node, keep all.
func TestConcentrationLimitAtTheClose(t *testing.T) {
	f := newLedger(t)
	day := testGenesisDay
	f.block(day)
	f.weigh(map[byte]uint64{10: 10, 11: 50, 12: 40})
	f.send(f.order(1, 20, 10, 900_000*to1))
	f.send(f.order(1, 20, 11, 100_000*to1, types.CheckerFee{Checker: who(12), Amount: 7 * to1}))
	f.send(f.order(1, 21, 11, 500_000*to1))
	f.send(f.order(1, 21, 12, 400_000*to1))
	f.send(f.order(1, 21, 10, 100_000*to1))
	f.block(day + 1)

	// x = 0.3 * (x + 100000)
	kept := 900_000*to1 - f.excluded(day, 20, 10)
	require.InDelta(t, 42_857.14*float64(to1), float64(kept), float64(to1))
	require.Zero(t, f.excluded(day, 20, 11))
	for _, worker := range []byte{10, 11, 12} {
		require.Zero(t, f.excluded(day, 21, worker), "honest dispatch is not limited")
	}
	f.checkExclusions(day)
	require.Equal(t, 2_000_000*to1, units(t, f.model(day).Amount), "what was paid stays")
	require.Equal(t, 900_000*to1-kept, f.weight(day, 20, gatewayRole).ExcludedWeight)
	require.Zero(t, f.weight(day, 21, gatewayRole).ExcludedWeight)
	require.Equal(t, types.DayStatus_DAY_STATUS_PUBLISHED, f.record(day).Status)
	require.Equal(t, 1_100_000*to1+kept, units(t, f.model(day).CountedAmount))
	require.Empty(t, f.failures())
	found := 0
	for _, event := range f.last.EventManager().Events() {
		if event.Type == types.EventTypeConcentrationLimited {
			found++
		}
	}
	require.Equal(t, 1, found)
	f.run(day+2, day+9)
	f.checkBooks()
}

// Without a pool read there is nothing to compare with, and a multiple of zero
// turns the limit off.
func TestConcentrationLimitStaysAwayWithoutData(t *testing.T) {
	f := newLedger(t)
	f.block(testGenesisDay)
	f.send(f.order(1, 20, 10, 900_000*to1))
	f.block(testGenesisDay + 1)
	require.Zero(t, f.excluded(testGenesisDay, 20, 10))
	require.Equal(t, types.DayStatus_DAY_STATUS_PUBLISHED, f.record(testGenesisDay).Status)

	f = newLedger(t)
	params, err := f.k.Params.Get(f.ctx)
	require.NoError(t, err)
	params.ConcentrationMultipleBps = 0
	require.NoError(t, f.k.Params.Set(f.ctx, params))
	f.block(testGenesisDay)
	f.weigh(map[byte]uint64{10: 1, 11: 99})
	f.send(f.order(1, 20, 10, 900_000*to1))
	f.block(testGenesisDay + 1)
	require.Zero(t, f.excluded(testGenesisDay, 20, 10))
}

// An order becomes final after its node left the pool: the share of the days
// before still holds. A node nobody saw is not limited until the pool was read on
// every day of the window.
func TestConcentrationShareWindow(t *testing.T) {
	f := newLedger(t)
	day := testGenesisDay
	f.block(day)
	f.weigh(map[byte]uint64{10: 60, 11: 40})
	f.block(day + 1)
	f.weigh(map[byte]uint64{11: 40})
	f.send(f.order(1, 20, 10, 900_000*to1))
	f.send(f.order(1, 21, 15, 900_000*to1))
	f.block(day + 2)
	require.Zero(t, f.excluded(day+1, 20, 10), "it had more than a third the day before")
	require.Zero(t, f.excluded(day+1, 21, 15), "one day of the window was not read")
	f.weigh(map[byte]uint64{11: 40})
	f.send(f.order(1, 20, 10, 900_000*to1))
	f.send(f.order(1, 21, 15, 900_000*to1))
	f.block(day + 3)
	require.Zero(t, f.excluded(day+2, 20, 10))
	require.Equal(t, 897_000*to1, f.excluded(day+2, 21, 15))
	f.weigh(map[byte]uint64{11: 40})
	f.send(f.order(1, 20, 10, 900_000*to1))
	f.block(day + 4)
	require.Equal(t, 897_000*to1, f.excluded(day+3, 20, 10), "its last share is too old")
	f.checkExclusions(day + 3)

	// Old rows go, those the next close reads stay.
	require.NoError(t, f.k.BeginBlocker(f.last))
	for back, want := range map[uint64]bool{0: false, 1: false, 2: true, 3: true} {
		has, err := f.k.ShareTotals.Has(f.last, collections.Join(day+back, modelKey(testModel(1), 1)))
		require.NoError(t, err)
		require.Equal(t, want, has, "day %d", back)
	}
}

// An order revoked between the limit and the close leaves the day as if it had
// never been there.
func TestRevokedOrderIsLimitedAgain(t *testing.T) {
	closed := func(revoke bool) *ledgerFixture {
		f := newLedger(t)
		f.block(testGenesisDay)
		f.weigh(map[byte]uint64{10: 10, 11: 90})
		extra := f.order(1, 20, 11, 50_000*to1)
		f.send(f.order(1, 20, 10, 900_000*to1))
		f.send(f.order(1, 20, 11, 100_000*to1))
		if revoke {
			f.send(extra)
		}
		// The gate fails, so the day waits with its exclusions.
		f.last = f.at(testGenesisDay+1, 5)
		require.NoError(t, f.k.openDays(f.last, testGenesisDay+1))
		done, err := f.k.limitConcentration(f.last, f.record(testGenesisDay))
		require.NoError(t, err)
		require.True(t, done)
		f.checkExclusions(testGenesisDay)
		if revoke {
			before := f.excluded(testGenesisDay, 20, 10)
			require.NoError(t, f.k.RevokeOrderFlow(f.last, extra, who(20)))
			require.Greater(t, f.excluded(testGenesisDay, 20, 10), before)
			f.checkExclusions(testGenesisDay)
		}
		return f
	}
	want, got := closed(false), closed(true)
	require.Equal(t, want.model(testGenesisDay).ConcentrationExcludedAmount, got.model(testGenesisDay).ConcentrationExcludedAmount)
	require.Equal(t, want.weight(testGenesisDay, 10, inferenceRole), got.weight(testGenesisDay, 10, inferenceRole))
	require.Equal(t, want.weight(testGenesisDay, 20, gatewayRole), got.weight(testGenesisDay, 20, gatewayRole))
}

// A day with more rows than one block takes is limited over several, one gateway
// and model at a time, and closes only then. Doing it again changes nothing.
func TestConcentrationLimitInParts(t *testing.T) {
	f := newLedger(t)
	day := testGenesisDay
	f.block(day)
	f.weigh(map[byte]uint64{1: 1, 2: 99})
	const gateways, workers = 30, 200
	for gateway := byte(0); gateway < gateways; gateway++ {
		for worker := byte(1); worker <= workers; worker++ {
			amount := 10 * to1
			if worker == 1 {
				amount = 50_000 * to1
			}
			f.send(f.order(1, 210+gateway, worker, amount))
		}
	}
	f.block(day + 1)
	require.Equal(t, types.DayStatus_DAY_STATUS_OPEN, f.record(day).Status)
	require.NotZero(t, f.excluded(day, 210, 1))
	f.checkExclusions(day)
	f.block(day + 1)
	require.Equal(t, types.DayStatus_DAY_STATUS_PUBLISHED, f.record(day).Status)
	for gateway := byte(0); gateway < gateways; gateway++ {
		require.NotZero(t, f.excluded(day, 210+gateway, 1))
	}
	f.checkExclusions(day)
	before := f.model(day)
	require.NoError(t, f.k.ConcentrationCursor.Remove(f.last))
	for done := false; !done; {
		var err error
		done, err = f.k.limitConcentration(f.last, f.record(day))
		require.NoError(t, err)
	}
	require.Equal(t, before.ConcentrationExcludedAmount, f.model(day).ConcentrationExcludedAmount)
	require.Equal(t, before.GpuTotalWeight, f.model(day).GpuTotalWeight)
}

// The pool read of the model gate records the shares, with the weight dispatch
// draws with.
func TestPoolReadRecordsWorkerShares(t *testing.T) {
	k, ctx, host := newGateFixture(t, gateGenesis(gateEntry(1, 600, 3, 10_000)))
	host.snapshot(1, threeNodes(300, 1))
	require.NoError(t, k.sampleModelGates(ctx))
	key := modelKey(gateModelID(1), 1)
	for _, slot := range []uint32{0, 1, 40} {
		share, err := k.WorkerShares.Get(ctx, collections.Join3(gateDay, key, nodeName(slot)))
		require.NoError(t, err)
		require.Equal(t, types.ShareDenominator/3+1, share)
	}
	// The largest share of the day is kept.
	host.snapshot(2, map[uint32]gateNode{0: {bond: 300, models: []byte{1}}})
	require.NoError(t, k.sampleModelGates(atDay(ctx, gateDay, 50_000)))
	for slot, want := range map[uint32]uint64{0: types.ShareDenominator, 1: types.ShareDenominator/3 + 1} {
		share, err := k.WorkerShares.Get(ctx, collections.Join3(gateDay, key, nodeName(slot)))
		require.NoError(t, err)
		require.Equal(t, want, share)
	}
}

func (f *ledgerFixture) limit(payer byte, price, quantity, amount uint64) uint64 {
	f.t.Helper()
	counted, err := f.k.LimitOrder(f.last, types.OrderSize{
		ModelID: testModel(1), ProfileVersion: 1, Payer: who(payer), UnitPrice: price, Units: quantity, Amount: amount,
	})
	require.NoError(f.t, err)
	return counted
}

func newOutlierLedger(t *testing.T) *ledgerFixture {
	f := newLedger(t)
	key := modelKey(testModel(1), 1)
	entry, err := f.k.Whitelist.Get(f.ctx, key)
	require.NoError(t, err)
	entry.ReferenceUnitPrice, entry.ReferenceQuantity = shared.NewAmount(100), 1_000
	require.NoError(t, f.k.Whitelist.Set(f.ctx, key, entry))
	return f
}

// The reference values hold until every day of the window has samples. Then the
// percentile of the seven days before does, and never less than the reference.
func TestOrderLimitFollowsTheWindow(t *testing.T) {
	f := newOutlierLedger(t)
	for day := testGenesisDay; day < testGenesisDay+7; day++ {
		f.block(day)
		require.Equal(t, uint64(500), f.limit(1, 200, 1_000, 1_000), "day %d", day)
		for payer := byte(2); payer < 22; payer++ {
			f.limit(payer, 200, 5_000, 1)
		}
	}
	f.block(testGenesisDay + 7)
	require.Equal(t, uint64(1_000), f.limit(1, 200, 5_000, 1_000))
	half := f.limit(1, 200, 10_000, 1_000)
	require.GreaterOrEqual(t, half, uint64(500))
	require.LessOrEqual(t, half, uint64(526), "a bucket is five percent wide")

	// A day without any sample leaves the reference values.
	f.block(testGenesisDay + 8)
	f.block(testGenesisDay + 9)
	require.Equal(t, uint64(500), f.limit(1, 200, 1_000, 1_000))
}

// One payer counts for a bounded number of samples, and the limit is never under
// the reference values.
func TestOrderLimitResistsSamples(t *testing.T) {
	f := newOutlierLedger(t)
	for day := testGenesisDay; day < testGenesisDay+7; day++ {
		f.block(day)
		for i := 0; i < 150; i++ {
			f.limit(1, 1_000_000, 1_000_000, 1)
			f.limit(byte(2+i%100), 1, 1, 1)
		}
		samples, err := f.k.DayPayerSamples.Get(f.last, collections.Join3(day, modelKey(testModel(1), 1), who(1).String()))
		require.NoError(t, err)
		require.Equal(t, uint64(100), uint64(samples.Count))
	}
	f = newOutlierLedger(t)
	for day := testGenesisDay; day < testGenesisDay+7; day++ {
		f.block(day)
		for i := 0; i < 200; i++ {
			f.limit(byte(2+i%100), 1, 1, 1)
		}
	}
	f.block(testGenesisDay + 7)
	require.Equal(t, uint64(1_000), f.limit(1, 100, 1_000, 1_000))

	require.NoError(t, f.k.BeginBlocker(f.last))
	first := true
	require.NoError(t, f.k.DayPayerSamples.Walk(f.last, nil, func(key collections.Triple[uint64, ModelKey, string], _ types.DayPayerSamples) (bool, error) {
		first = first && key.K1() == testGenesisDay+7
		return false, nil
	}))
	require.True(t, first, "payer rows go with their day")
	has, err := f.k.DayModelSamples.Has(f.last, collections.Join(testGenesisDay, modelKey(testModel(1), 1)))
	require.NoError(t, err)
	require.True(t, has, "the window still reads it")
}

func TestLimitOrderRefusals(t *testing.T) {
	f := newOutlierLedger(t)
	f.block(testGenesisDay)
	good := types.OrderSize{ModelID: testModel(1), ProfileVersion: 1, Payer: who(1), UnitPrice: 1, Units: 1, Amount: 1}
	for name, change := range map[string]func(*types.OrderSize){
		"model": func(o *types.OrderSize) { o.ModelID = testModel(9) }, "payer": func(o *types.OrderSize) { o.Payer = sdk.AccAddress{} },
		"price": func(o *types.OrderSize) { o.UnitPrice = 0 }, "units": func(o *types.OrderSize) { o.Units = 0 },
	} {
		order := good
		change(&order)
		_, err := f.k.LimitOrder(f.last, order)
		require.ErrorIs(t, err, types.ErrInvalidRequest, name)
	}
	f.bank.disabled = true
	_, err := f.k.LimitOrder(f.last, good)
	require.True(t, errors.Is(err, types.ErrDisabled))
}

// The samples travel with genesis: the limits after an import are the same.
func TestOrderSamplesSurviveGenesis(t *testing.T) {
	f := newOutlierLedger(t)
	for day := testGenesisDay; day < testGenesisDay+7; day++ {
		f.block(day)
		for payer := byte(2); payer < 22; payer++ {
			f.limit(payer, 200, 5_000, 1)
		}
	}
	f.block(testGenesisDay + 7)
	gs, err := f.k.ExportGenesis(f.last)
	require.NoError(t, err)
	want := f.limit(1, 400, 9_000, 1_000_000)
	imported := newStore(t)
	require.NoError(t, imported.k.InitGenesis(imported.ctx, *gs))
	imported.last = imported.ctx.WithBlockHeight(f.last.BlockHeight()).WithBlockTime(f.last.BlockTime())
	require.Equal(t, want, imported.limit(1, 400, 9_000, 1_000_000))
}
