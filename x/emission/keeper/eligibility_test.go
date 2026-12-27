package keeper

import (
	"bytes"
	"errors"
	"testing"

	"cosmossdk.io/collections"
	storetypes "cosmossdk.io/store/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/emission/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// newUnreadLedger is a ledger whose pool is read only where the test says so.
func newUnreadLedger(t *testing.T) *ledgerFixture {
	f := newLedger(t)
	f.unread = true
	return f
}

// weigh records the dispatch weights of the nodes of model 1 for the last day. Each
// has a bond large enough for the whole exempt amount.
func (f *ledgerFixture) weigh(weights map[byte]uint64) { f.weighBonded(300_000*to1, weights) }

func (f *ledgerFixture) weighBonded(bond uint64, weights map[byte]uint64) {
	f.t.Helper()
	day, _ := ledgerDay(f.last)
	// Shares are kept only while there is some flow.
	flow := collections.Join4(uint64(0), who(1).String(), modelKey(testModel(1), 1), who(1).String())
	require.NoError(f.t, f.k.DayDispatchFlows.Set(f.last, flow, types.DayDispatchFlow{Amount: shared.NewAmount(0)}))
	defer func() { require.NoError(f.t, f.k.DayDispatchFlows.Remove(f.last, flow)) }()
	var workers []workerStake
	for b := byte(0); b < 255; b++ {
		if weights[b] != 0 {
			workers = append(workers, workerStake{operator: who(b).String(), stake: weights[b], models: 1, bond: bond})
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
	f := newUnreadLedger(t)
	day := testGenesisDay
	f.block(day)
	f.weigh(map[byte]uint64{10: 10, 11: 50, 12: 40})
	f.send(f.order(1, 20, 10, 900_000*to1))
	f.send(f.order(1, 20, 11, 100_000*to1, types.CheckerFee{Checker: who(12), Amount: 7 * to1}))
	f.send(f.order(1, 21, 11, 500_000*to1))
	f.send(f.order(1, 21, 12, 400_000*to1))
	f.send(f.order(1, 21, 10, 100_000*to1))
	f.block(day + 1)

	// A tenth of the 1,000,000 sent is more than 0.3 * (x + 100000).
	kept := 900_000*to1 - f.excluded(day, 20, 10)
	require.InDelta(t, float64(100_000*to1), float64(kept), float64(to1))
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

// A multiple of zero turns the limit off.
func TestConcentrationLimitWithoutAMultiple(t *testing.T) {
	f := newUnreadLedger(t)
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
	f := newUnreadLedger(t)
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

// The exempt amount is one for a node and a day, however many gateways and models
// its flow is spread over, and each part of the flow has its part of it.
func TestExemptAmountIsOnePerNode(t *testing.T) {
	f := newUnreadLedger(t)
	day := testGenesisDay
	f.block(day)
	sent, excluded := uint64(0), uint64(0)
	for model := byte(1); model <= 3; model++ {
		for gateway := byte(20); gateway < 27; gateway++ {
			// The pool was read on every day and never had node 10.
			for back := uint64(0); back < types.ShareWindowDays; back++ {
				require.NoError(t, f.k.ShareTotals.Set(f.last, collections.Join(day-back, modelKey(testModel(model), 1)), 1))
			}
			f.send(f.order(model, gateway, 10, uint64(gateway)*100*to1))
			sent += uint64(gateway) * 100 * to1
		}
	}
	f.block(day + 1)
	require.Equal(t, types.DayStatus_DAY_STATUS_PUBLISHED, f.record(day).Status)
	require.NoError(t, f.k.DayDispatchFlows.Walk(f.last, collections.NewPrefixedQuadRange[uint64, string, ModelKey, string](day), func(_ dispatchFlowKey, row types.DayDispatchFlow) (bool, error) {
		excluded += units(t, row.ExcludedAmount)
		return false, nil
	}))
	require.InDelta(t, float64(3_000*to1), float64(sent-excluded), 21)

	// The sums are built again from the flows of a genesis file.
	gs, err := f.k.ExportGenesis(f.last)
	require.NoError(t, err)
	imported := newStore(t)
	require.NoError(t, imported.k.InitGenesis(imported.ctx, *gs))
	whole, one, err := imported.k.workerDayFlow(imported.ctx, day, who(10).String(), modelKey(testModel(1), 1))
	require.NoError(t, err)
	require.Equal(t, sent, whole)
	require.LessOrEqual(t, one, whole)
}

// A chain whose orders earn no emission keeps no shares.
func TestNoSharesBeforeTheFirstFlow(t *testing.T) {
	f := newUnreadLedger(t)
	f.block(testGenesisDay)
	require.NoError(t, f.k.recordWorkerShares(f.last, testGenesisDay, modelKey(testModel(1), 1), []workerStake{{operator: who(10).String(), stake: 1, models: 1}}))
	has, err := f.k.ShareTotals.Has(f.last, collections.Join(testGenesisDay, modelKey(testModel(1), 1)))
	require.NoError(t, err)
	require.False(t, has)
}

// The first order that earns emission has the pool read again, also when the pool of
// the day was read before it.
func TestFirstFlowReadsThePoolAgain(t *testing.T) {
	k, ctx, host := newGateFixture(t, gateGenesis(gateEntry(1, 600, 3, 10_000)))
	host.snapshot(1, threeNodes(300, 1))
	require.NoError(t, k.sampleModelGates(ctx))
	key := modelKey(gateModelID(1), 1)
	read := func(day uint64) bool {
		has, err := k.ShareTotals.Has(ctx, collections.Join(day, key))
		require.NoError(t, err)
		return has
	}
	require.False(t, read(gateDay))
	flow := types.OrderFlow{ModelID: gateModelID(1), ProfileVersion: 1, Gateway: who(1), Worker: who(2), ComputeAmount: 1, InferenceFee: 1}
	require.NoError(t, k.addDispatchFlow(ctx, gateDay, key, flow))
	require.NoError(t, k.sampleModelGates(ctx))
	require.True(t, read(gateDay))
	bond, err := k.WorkerBonds.Get(ctx, collections.Join(gateDay, nodeName(1)))
	require.NoError(t, err)
	require.Equal(t, uint64(300), bond)

	// Later orders do not.
	reads := host.reads
	flow.Worker = who(3)
	require.NoError(t, k.addDispatchFlow(ctx, gateDay, key, flow))
	require.NoError(t, k.sampleModelGates(ctx))
	require.Equal(t, reads, host.reads)
}

// The read of the next day limits a day that ended before any read of its own.
func TestDayWithoutAReadUsesTheNextOne(t *testing.T) {
	f := newUnreadLedger(t)
	f.block(testGenesisDay)
	f.send(f.order(1, 20, 10, 900_000*to1))
	f.last = f.at(testGenesisDay+1, 5)
	f.weigh(map[byte]uint64{10: 1, 11: 99})
	f.block(testGenesisDay + 1)
	require.Equal(t, 891_000*to1, f.excluded(testGenesisDay, 20, 10))
	f.checkExclusions(testGenesisDay)
}

// blockAt runs a block at a second of a day.
func (f *ledgerFixture) blockAt(day, second uint64) {
	f.t.Helper()
	f.last = f.at(day, second)
	f.keepRunning(f.last)
	require.NoError(f.t, f.k.advanceDays(f.last, f.gate))
}

// A day whose pool was never read waits for a read, also over a halt and a read that
// fails. The first one there is limits it, and a node it does not have counts for its
// exempt amount only.
func TestDayWaitsForAReadOfThePool(t *testing.T) {
	f := newUnreadLedger(t)
	day, later := testGenesisDay, testGenesisDay+5
	f.block(day)
	f.send(f.order(1, 20, 10, 900_000*to1))
	f.send(f.order(1, 21, 15, 900_000*to1))
	// Neither a read of the day before nor one of another model is what it waits for.
	require.NoError(t, f.k.ModelGateScan.Set(f.last, collections.Join3(day-1, uint64(100), shared.Hash32Key(testModel(9)))))
	require.NoError(t, f.k.ShareTotals.Set(f.last, collections.Join(later, modelKey(testModel(2), 1)), 1))
	for _, second := range []uint64{100, 200, 3_699} {
		f.blockAt(later, second)
		require.Equal(t, types.DayStatus_DAY_STATUS_OPEN, f.record(day).Status)
		require.Zero(t, f.excluded(day, 20, 10))
	}
	f.weigh(map[byte]uint64{10: 1, 11: 99})
	f.blockAt(later, 3_699)
	require.Equal(t, types.DayStatus_DAY_STATUS_PUBLISHED, f.record(day).Status)
	require.Equal(t, 891_000*to1, f.excluded(day, 20, 10))
	require.Equal(t, 897_000*to1, f.excluded(day, 21, 15))
	require.Empty(t, f.missingShares())
	f.checkExclusions(day)
}

func (f *ledgerFixture) missingShares() (days []string) {
	for _, event := range f.last.EventManager().Events() {
		if event.Type == types.EventTypeSharesMissing {
			attribute, _ := event.GetAttribute(types.AttributeKeyDay)
			days = append(days, attribute.Value)
		}
	}
	return days
}

// The wait ends after an hour, or with a read that does not have the model. Then only
// the exempt amounts count, and later days are not held back.
func TestDayWithoutAnyReadCountsTheExemptAmount(t *testing.T) {
	for name, scanned := range map[string]bool{"after an hour": false, "read without the model": true} {
		t.Run(name, func(t *testing.T) {
			f := newUnreadLedger(t)
			day := testGenesisDay
			f.block(day)
			f.send(f.order(1, 20, 10, 900_000*to1))
			f.blockAt(day+1, 100)
			require.Equal(t, types.DayStatus_DAY_STATUS_OPEN, f.record(day).Status)
			second := uint64(3_700)
			if scanned {
				second = 101
				require.NoError(t, f.k.ModelGateScan.Set(f.last, collections.Join3(day+1, uint64(100), shared.Hash32Key(testModel(9)))))
			}
			f.blockAt(day+1, second)
			require.Equal(t, types.DayStatus_DAY_STATUS_PUBLISHED, f.record(day).Status)
			require.Equal(t, 897_000*to1, f.excluded(day, 20, 10))
			require.Len(t, f.missingShares(), 1)
			f.checkExclusions(day)

			// The next day has a wait of its own.
			f.send(f.order(1, 20, 10, 900_000*to1))
			f.blockAt(day+2, 100)
			require.Equal(t, types.DayStatus_DAY_STATUS_OPEN, f.record(day+1).Status)
		})
	}
}

// The quota of the hub binds a day as it was when the day opened. A quota of zero does
// not take the bound away.
func TestDailyBoundIsFrozenWithTheDay(t *testing.T) {
	for _, c := range []struct {
		name            string
		opened, closing uint32
		counted         uint64
	}{
		{"lowered after the day", 1_000, 1, 60_000},
		{"turned off after the day", 1_000, 0, 60_000},
		{"raised after the day", 1_000, 100_000, 60_000},
		{"off all along", 0, 0, 85_680},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newUnreadLedger(t)
			f.bank.quotaBps = c.opened
			f.block(testGenesisDay)
			f.weigh(map[byte]uint64{10: 1})
			f.send(f.order(1, 20, 10, 100_000*to1))
			f.bank.quotaBps = c.closing
			f.block(testGenesisDay + 1)
			require.Equal(t, (100_000-c.counted)*to1, f.excluded(testGenesisDay, 20, 10))
			require.NoError(t, f.k.BeginBlocker(f.last))
			for back, want := range map[uint64]bool{0: true, 1: false} {
				has, err := f.k.DayQuotaBps.Has(f.last, testGenesisDay+1-back)
				require.NoError(t, err)
				require.Equal(t, want, has)
			}
		})
	}

	// A day from a genesis file takes the first value it is closed with.
	f := newUnreadLedger(t)
	f.bank.quotaBps = 1_000
	require.NoError(t, f.k.DayQuotaBps.Clear(f.ctx, nil))
	for _, live := range []uint32{1_000, 1} {
		f.bank.quotaBps = live
		bps, err := f.k.dayQuotaBps(f.ctx, testGenesisDay)
		require.NoError(t, err)
		require.Equal(t, uint32(1_000), bps)
	}
}

// A small bond has a small exempt amount.
func TestExemptAmountFollowsTheBond(t *testing.T) {
	for bond, exempt := range map[uint64]uint64{0: 0, 120_000 * to1: 1_200 * to1, 300_000 * to1: 3_000 * to1, 900_000 * to1: 3_000 * to1} {
		f := newUnreadLedger(t)
		f.block(testGenesisDay)
		f.weighBonded(bond, map[byte]uint64{10: 1, 11: 999_999_999})
		f.send(f.order(1, 20, 10, 100_000*to1))
		f.block(testGenesisDay + 1)
		require.InDelta(t, float64(100_000*to1-exempt), float64(f.excluded(testGenesisDay, 20, 10)), 1_000, "bond %d", bond)
	}
}

// What counts for a node on a day follows its bond, over all its gateways, and what
// the day before left. The multiple of the concentration limit does not matter.
func TestFlowOfANodeIsBoundedPerDay(t *testing.T) {
	f := newUnreadLedger(t)
	f.bank.quotaBps = 1_000
	params, err := f.k.Params.Get(f.ctx)
	require.NoError(t, err)
	params.ConcentrationMultipleBps = 0
	require.NoError(t, f.k.Params.Set(f.ctx, params))
	// The bond of 300,000 allows 30,000 per day.
	day := testGenesisDay
	for i, step := range []struct{ sent, counted uint64 }{
		{100_000, 60_000}, {100_000, 30_000}, {20_000, 20_000}, {100_000, 40_000}, {0, 0}, {100_000, 60_000},
	} {
		at := day + uint64(i)
		f.block(at)
		// The rows of the day before are still needed.
		require.NoError(t, f.k.BeginBlocker(f.last))
		// The largest bond of the day is the one that counts.
		for _, bond := range []uint64{1, 300_000 * to1, 1} {
			f.weighBonded(bond, map[byte]uint64{10: 1})
		}
		if step.sent == 0 {
			continue
		}
		f.send(f.order(1, 20, 10, step.sent/4*to1))
		f.send(f.order(1, 21, 10, step.sent/4*3*to1))
		f.block(at + 1)
		excluded := f.excluded(at, 20, 10) + f.excluded(at, 21, 10)
		require.InDelta(t, float64((step.sent-step.counted)*to1), float64(excluded), 2, "day %d", i)
		f.checkExclusions(at)
	}
	require.NoError(t, f.k.BeginBlocker(f.last))
	for back, want := range map[uint64]bool{1: true, 2: true, 3: false} {
		has, err := f.k.WorkerBonds.Has(f.last, collections.Join(day+6-back, who(10).String()))
		require.NoError(t, err)
		require.Equal(t, want, has, "the bond of %d days before", back)
	}
}

// The bond is divided over the models a node serves, so what counts for one of them is
// bounded by its part, however the flow is spread. What the day before left of the part
// is added.
func TestFlowOfANodeIsBoundedPerModel(t *testing.T) {
	f := newUnreadLedger(t)
	f.bank.quotaBps = 1_000
	params, err := f.k.Params.Get(f.ctx)
	require.NoError(t, err)
	params.ConcentrationMultipleBps = 0
	require.NoError(t, f.k.Params.Set(f.ctx, params))
	counted := func(day uint64, model, gateway byte) uint64 {
		row, err := f.k.DayDispatchFlows.Get(f.last, collections.Join4(day, who(gateway).String(), modelKey(testModel(model), 1), who(10).String()))
		require.NoError(t, err)
		return units(t, row.Amount) - units(t, row.ExcludedAmount)
	}
	// The bond of 300,000 allows 30,000 per day, 10,000 for each of three models.
	for i, step := range []struct{ one, two, countedOne, countedTwo uint64 }{
		{40_000, 4_000, 20_000, 4_000},
		{40_000, 4_000, 10_000, 4_000},
		{4_000, 40_000, 4_000, 16_000},
	} {
		at := testGenesisDay + uint64(i)
		f.block(at)
		f.weigh(map[byte]uint64{10: 1})
		for model := byte(1); model <= 3; model++ {
			key := modelKey(testModel(model), 1)
			require.NoError(t, f.k.WorkerShares.Set(f.last, collections.Join3(at, who(10).String(), key), 3*types.ShareDenominator))
			require.NoError(t, f.k.ShareTotals.Set(f.last, collections.Join(at, key), 1))
		}
		f.send(f.order(1, 20, 10, step.one/4*to1))
		f.send(f.order(1, 21, 10, step.one/4*3*to1))
		f.send(f.order(2, 20, 10, step.two*to1))
		f.block(at + 1)
		require.InDelta(t, float64(step.countedOne*to1), float64(counted(at, 1, 20)+counted(at, 1, 21)), 2, "day %d", i)
		require.InDelta(t, float64(step.countedTwo*to1), float64(counted(at, 2, 20)), 2, "day %d", i)
	}
}

// An order revoked between the limit and the close leaves the day as if it had
// never been there, for every gateway of the node.
func TestRevokedOrderIsLimitedAgain(t *testing.T) {
	limit := func(f *ledgerFixture) {
		for done := false; !done; {
			var err error
			done, err = f.k.limitConcentration(f.last, f.record(testGenesisDay))
			require.NoError(t, err)
		}
		f.checkExclusions(testGenesisDay)
	}
	limited := func(revoke bool) *ledgerFixture {
		f := newUnreadLedger(t)
		f.block(testGenesisDay)
		f.weigh(map[byte]uint64{10: 1, 11: 999_999})
		extra := f.order(1, 20, 10, 50_000*to1)
		f.send(f.order(1, 20, 10, 900_000*to1))
		f.send(f.order(1, 20, 11, 100_000*to1))
		f.send(f.order(1, 21, 10, 100_000*to1))
		if revoke {
			f.send(extra)
		}
		// The day has ended and is not closed yet.
		f.last = f.at(testGenesisDay+1, 5)
		limit(f)
		if revoke {
			before := f.excluded(testGenesisDay, 21, 10)
			require.NoError(t, f.k.RevokeOrderFlow(f.last, extra, who(20)))
			f.checkExclusions(testGenesisDay)
			limit(f)
			require.Less(t, f.excluded(testGenesisDay, 21, 10), before, "the exempt amount moved")
		}
		return f
	}
	want, got := limited(false), limited(true)
	require.NotZero(t, want.excluded(testGenesisDay, 20, 10))
	require.Equal(t, want.model(testGenesisDay), got.model(testGenesisDay))
	require.Equal(t, want.weight(testGenesisDay, 10, inferenceRole), got.weight(testGenesisDay, 10, inferenceRole))
	for gateway := byte(20); gateway <= 21; gateway++ {
		require.Equal(t, want.weight(testGenesisDay, gateway, gatewayRole), got.weight(testGenesisDay, gateway, gatewayRole))
		require.Equal(t, want.excluded(testGenesisDay, gateway, 10), got.excluded(testGenesisDay, gateway, 10))
	}
}

// A store that cannot be read stops the block. Going on without the limit or the
// close would give this node a state of its own.
func TestConcentrationLimitPassesAStoreFaultOn(t *testing.T) {
	f := newUnreadLedger(t)
	f.block(testGenesisDay)
	f.weigh(map[byte]uint64{10: 1, 11: 99})
	f.send(f.order(1, 20, 10, 900_000*to1))
	fault := errors.New("read failed")
	broken := f.at(testGenesisDay+1, 5)
	store := &faultyStore{MultiStore: broken.MultiStore(), fault: fault}
	broken = broken.WithMultiStore(store)
	require.PanicsWithValue(t, fault, func() { _ = f.k.closeNextDay(broken, testGenesisDay+1, f.gate) })
	store.fault = nil
	require.NoError(t, f.k.closeNextDay(broken, testGenesisDay+1, f.gate))
	require.Equal(t, types.DayStatus_DAY_STATUS_PUBLISHED, f.record(testGenesisDay).Status)
	require.NotZero(t, f.excluded(testGenesisDay, 20, 10))
}

// faultyStore panics with fault when a share of a node is read, as a store does
// whose database fails.
type faultyStore struct {
	storetypes.MultiStore
	fault error
}

func (s *faultyStore) CacheMultiStore() storetypes.CacheMultiStore {
	return faultyCache{cacheStores: s.MultiStore.CacheMultiStore(), source: s}
}

// cacheStores is embedded under a name that is not one of its methods.
type cacheStores = storetypes.CacheMultiStore

type faultyCache struct {
	cacheStores
	source *faultyStore
}

func (s faultyCache) GetKVStore(key storetypes.StoreKey) storetypes.KVStore {
	return faultyKV{KVStore: s.cacheStores.GetKVStore(key), source: s.source}
}

type faultyKV struct {
	storetypes.KVStore
	source *faultyStore
}

func (s faultyKV) Get(key []byte) []byte {
	if s.source.fault != nil && bytes.HasPrefix(key, types.WorkerSharesPrefix) {
		panic(s.source.fault)
	}
	return s.KVStore.Get(key)
}

// A day with more rows than one block takes is limited over several, one gateway
// and model at a time, and closes only then. Doing it again changes nothing.
func TestConcentrationLimitInParts(t *testing.T) {
	f := newUnreadLedger(t)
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

// The pool read of the model gate records the shares of the stake that counts for each
// model.
func TestPoolReadRecordsWorkerShares(t *testing.T) {
	k, ctx, host := newGateFixture(t, gateGenesis(gateEntry(1, 600, 3, 10_000)))
	host.snapshot(1, threeNodes(300, 1))
	require.NoError(t, k.DayDispatchFlows.Set(ctx, collections.Join4(gateDay, gateAddress(t, k, who(1)), modelKey(gateModelID(1), 1), gateAddress(t, k, who(2))), types.DayDispatchFlow{Amount: shared.NewAmount(1)}))
	require.NoError(t, k.sampleModelGates(ctx))
	key := modelKey(gateModelID(1), 1)
	for _, slot := range []uint32{0, 1, 40} {
		share, err := k.WorkerShares.Get(ctx, collections.Join3(gateDay, nodeName(slot), key))
		require.NoError(t, err)
		require.Equal(t, types.ShareDenominator/3+1, share)
	}
	// The largest share of the day is kept.
	host.snapshot(2, map[uint32]gateNode{0: {bond: 300, models: []byte{1}}})
	require.NoError(t, k.sampleModelGates(atDay(ctx, gateDay, 50_000)))
	for slot, want := range map[uint32]uint64{0: types.ShareDenominator, 1: types.ShareDenominator/3 + 1} {
		share, err := k.WorkerShares.Get(ctx, collections.Join3(gateDay, nodeName(slot), key))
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
	f := newUnreadLedger(t)
	key := modelKey(testModel(1), 1)
	entry, err := f.k.Whitelist.Get(f.ctx, key)
	require.NoError(t, err)
	entry.ReferenceUnitPrice, entry.ReferenceQuantity = shared.NewAmount(100), 1_000
	require.NoError(t, f.k.Whitelist.Set(f.ctx, key, entry))
	return f
}

// The reference values hold until the days of the window have enough samples
// together. Then twice the percentile quantity counts, and the percentile price up
// to three times the reference. A day without samples changes nothing.
func TestOrderLimitFollowsTheWindow(t *testing.T) {
	f := newOutlierLedger(t)
	reference := func() (found bool) {
		for _, event := range f.last.EventManager().Events() {
			found = found || event.Type == types.EventTypeOrderLimitReference
		}
		return found
	}
	f.block(testGenesisDay)
	require.Equal(t, uint64(500), f.limit(1, 200, 1_000, 1_000))
	require.True(t, reference())
	for payer := byte(2); payer < 202; payer++ {
		f.limit(payer, 200, 5_000, 1)
	}
	require.Equal(t, uint64(500), f.limit(1, 200, 1_000, 1_000), "the orders of a day do not move its limit")

	f.block(testGenesisDay + 1)
	require.Equal(t, uint64(1_000), f.limit(1, 200, 10_000, 1_000))
	require.False(t, reference())
	half := f.limit(1, 200, 20_000, 1_000)
	require.GreaterOrEqual(t, half, uint64(500))
	require.LessOrEqual(t, half, uint64(526), "a bucket is five percent wide")
	for payer := byte(2); payer < 202; payer++ {
		f.limit(payer, 1_000_000, 5_000, 1)
	}
	f.block(testGenesisDay + 2)
	require.Equal(t, uint64(500), f.limit(1, 600, 1_000, 1_000), "three times the reference price is the most")

	f.run(testGenesisDay+3, testGenesisDay+8)
	require.Equal(t, uint64(1_000), f.limit(1, 200, 10_000, 1_000), "the last day of the window that has samples")
	f.run(testGenesisDay+10, testGenesisDay+16)
	f.block(testGenesisDay + 17)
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

// servedShares returns the share of node 0 in each model at the close of the day.
func servedShares(t *testing.T, k Keeper, ctx sdk.Context, day uint64, models ...byte) (shares []uint64) {
	t.Helper()
	for _, model := range models {
		key := modelKey(gateModelID(model), 1)
		window, err := k.shareWindowOf(ctx, day, key)
		require.NoError(t, err)
		require.NotNil(t, window)
		share, _, err := k.workerShare(ctx, *window, key, nodeName(0))
		require.NoError(t, err)
		shares = append(shares, share)
	}
	return shares
}

// A node divides its bond over its models, whatever it lists or drops during the
// window: its parts of the pools never add up to more than its bond.
func TestShareIsDividedOverTheServedModels(t *testing.T) {
	type read struct {
		day    uint64
		second int64
		models []byte
	}
	for name, tc := range map[string]struct {
		bond  uint64
		reads []read
		want  []uint64
	}{
		// Every pool holds three times the largest stake that counts besides node 0.
		"one model":                      {300, []read{{0, 0, []byte{1}}}, []uint64{250_000_000, 0, 0}},
		"three models":                   {300, []read{{0, 0, []byte{1, 2, 3}}}, []uint64{100_000_000, 100_000_000, 100_000_000}},
		"a bond for all three":           {900, []read{{0, 0, []byte{1, 2, 3}}}, []uint64{250_000_000, 250_000_000, 250_000_000}},
		"one after another within a day": {300, []read{{0, 0, []byte{1}}, {0, 1_000, []byte{2}}, {0, 2_000, []byte{3}}}, []uint64{250_000_000 / 3, 250_000_000 / 3, 250_000_000 / 3}},
		"one after another over days":    {300, []read{{0, 0, []byte{1}}, {1, 0, []byte{2}}, {2, 0, []byte{3}}}, []uint64{250_000_000 / 3, 250_000_000 / 3, 250_000_000 / 3}},
		"dropped before the last read":   {300, []read{{0, 0, []byte{1, 2, 3}}, {0, 80_000, []byte{1}}}, []uint64{100_000_000, 100_000_000, 100_000_000}},
		"dropped three days ago":         {300, []read{{0, 0, []byte{1, 2, 3}}, {1, 0, []byte{1}}, {2, 0, []byte{1}}, {3, 0, []byte{1}}}, []uint64{250_000_000, 0, 0}},
		"a model it cannot be drawn for": {300, []read{{0, 0, []byte{1, 9}}}, []uint64{250_000_000, 0, 0}},
	} {
		t.Run(name, func(t *testing.T) {
			k, ctx, host := newGateFixture(t, gateGenesis(gateEntry(1, 1, 1, 10_000), gateEntry(2, 1, 1, 10_000), gateEntry(3, 1, 1, 10_000)))
			require.NoError(t, k.DayDispatchFlows.Set(ctx, collections.Join4(gateDay, gateAddress(t, k, who(1)), modelKey(gateModelID(1), 1), gateAddress(t, k, who(2))), types.DayDispatchFlow{Amount: shared.NewAmount(1)}))
			last := uint64(0)
			for i, r := range tc.reads {
				nodes := map[uint32]gateNode{0: {bond: tc.bond, models: r.models}}
				for slot := range uint32(9) {
					nodes[slot+1] = gateNode{bond: 300, models: []byte{byte(slot%3) + 1}}
				}
				host.snapshot(byte(i+1), nodes)
				last = gateDay + r.day
				require.NoError(t, k.sampleModelGates(atDay(ctx, last, r.second)))
			}
			got, whole := servedShares(t, k, ctx, last, 1, 2, 3), uint64(0)
			for i := range got {
				require.InDelta(t, float64(tc.want[i]), float64(got[i]), 2, "model %d", i+1)
				whole += got[i]
			}
			if tc.bond == 300 {
				require.LessOrEqual(t, whole, types.ShareDenominator*3/10+3, "never more than a node with one bond")
			}
		})
	}
}

// The limit goes by the bond, not by the weight dispatch draws with: a node with the
// least bond has more weight for it than one with a large bond.
func TestShareFollowsTheBond(t *testing.T) {
	k, ctx, host := newGateFixture(t, gateGenesis(gateEntry(1, 1, 1, 10_000)))
	require.NoError(t, k.DayDispatchFlows.Set(ctx, collections.Join4(gateDay, gateAddress(t, k, who(1)), modelKey(gateModelID(1), 1), gateAddress(t, k, who(2))), types.DayDispatchFlow{Amount: shared.NewAmount(1)}))
	host.snapshot(1, map[uint32]gateNode{0: {bond: gateMinStake, models: []byte{1}}, 1: {bond: 3 * gateMinStake, models: []byte{1}}})
	require.NoError(t, k.sampleModelGates(ctx))
	require.Equal(t, []uint64{types.ShareDenominator / 4}, servedShares(t, k, ctx, gateDay, 1))
}

// A chain started from an export limits the open day as the one it came from: the
// shares, the bonds and the quota of the day are in the file.
func TestLimitsAreTheSameAfterAnImport(t *testing.T) {
	f := newUnreadLedger(t)
	f.bank.quotaBps = 1_000
	f.block(testGenesisDay)
	f.send(f.order(1, 10, 20, 50_000*to1))
	f.send(f.order(1, 10, 21, 45_000*to1))
	f.send(f.order(1, 10, 22, 10_000*to1))
	f.weighBonded(200_000*to1, map[byte]uint64{20: 5, 21: 45, 22: 50})
	// The quota that is in force at the import is not the one of the day.
	copied := newStore(t)
	copied.unread, copied.bank.quotaBps = true, 5_000
	gs, err := f.k.ExportGenesis(f.last)
	require.NoError(t, err)
	require.Len(t, gs.NodeWeightShares, 3)
	require.Len(t, gs.DayModelPoolWeights, 1)
	require.Len(t, gs.NodeDayBonds, 3)
	require.Len(t, gs.DayNodeQuotas, 1)
	importInto(t, f, copied)
	requireSameExport(t, f, copied)
	last, err := f.k.LastBlockTime.Get(f.last)
	require.NoError(t, err)
	require.NoError(t, copied.k.LastBlockTime.Set(copied.last, last))
	for _, ledger := range []*ledgerFixture{f, copied} {
		ledger.block(testGenesisDay + 1)
		ledger.checkExclusions(testGenesisDay)
		require.Empty(t, ledger.missingShares())
	}
	require.NotZero(t, f.excluded(testGenesisDay, 10, 20), "the share limits this node")
	require.NotZero(t, f.excluded(testGenesisDay, 10, 21), "and the bond this one")
	for _, worker := range []byte{20, 21, 22} {
		require.Equal(t, f.excluded(testGenesisDay, 10, worker), copied.excluded(testGenesisDay, 10, worker))
	}
	require.Equal(t, f.record(testGenesisDay).Pay, copied.record(testGenesisDay).Pay)

	for name, duplicate := range map[string]func(*types.GenesisState){
		"shares": func(gs *types.GenesisState) {
			gs.NodeWeightShares = append(gs.NodeWeightShares, gs.NodeWeightShares[0])
		},
		"totals": func(gs *types.GenesisState) {
			gs.DayModelPoolWeights = append(gs.DayModelPoolWeights, gs.DayModelPoolWeights[0])
		},
		"bonds":  func(gs *types.GenesisState) { gs.NodeDayBonds = append(gs.NodeDayBonds, gs.NodeDayBonds[0]) },
		"quotas": func(gs *types.GenesisState) { gs.DayNodeQuotas = append(gs.DayNodeQuotas, gs.DayNodeQuotas[0]) },
	} {
		changed := *gs
		duplicate(&changed)
		fresh := newStore(t)
		require.ErrorContains(t, fresh.k.InitGenesis(fresh.ctx, changed), "duplicate key", name)
	}
}

// The limits are computed with the parameters of the day.
func TestLimitsUseTheParametersOfTheDay(t *testing.T) {
	f := newOutlierLedger(t)
	params := types.DefaultParams()
	params.OutlierMinSamples, params.OutlierQuantityMultipleBps, params.ConcentrationExemptBondBps = 1, 10_000, 50
	require.NoError(t, f.k.Params.Set(f.ctx, params))
	f.block(testGenesisDay)
	require.Equal(t, uint64(500), f.limit(1, 100, 2_000, 1_000), "the reference quantity is 1000")
	f.send(f.order(1, 10, 20, 5_000*to1))
	f.send(f.order(1, 10, 21, 5_000*to1))
	f.weigh(map[byte]uint64{20: 1, 21: 999_999_999})
	f.block(testGenesisDay + 1)
	require.InDelta(t, float64(1_500*to1), float64(5_000*to1-f.excluded(testGenesisDay, 10, 20)), 1_000, "half a percent of the bond is exempt")
	require.Greater(t, f.limit(1, 100, 2_000, 1_000), uint64(900), "one sample is enough")
	require.Less(t, f.limit(1, 100, 4_000, 1_000), uint64(600), "and the percentile counts once, not twice")
}
