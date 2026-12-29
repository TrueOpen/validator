package keeper

import (
	"context"
	"fmt"
	"testing"
	"time"

	"cosmossdk.io/collections"
	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/emission/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// newRecordLedger has the recommended limit on the flow: a quarter of the bond.
func newRecordLedger(t testing.TB, bps uint32) *ledgerFixture {
	f := newCappedLedger(t, bps)
	params, err := f.k.Params.Get(f.ctx)
	require.NoError(t, err)
	params.RewardFlowBpsOfBond = 0
	require.NoError(t, f.k.Params.Set(f.ctx, params))
	return f
}

// sendRecorded reports an order that was recorded for dispatch on recordDay.
func (f *ledgerFixture) sendRecorded(recordDay uint64, flow types.OrderFlow) types.OrderFlow {
	f.t.Helper()
	flow.RecordDay = recordDay
	f.send(flow)
	return flow
}

func (f *ledgerFixture) recordDayRow(day uint64, operator byte, recordDay uint64) types.NodeRecordDayFlow {
	f.t.Helper()
	row, err := f.k.RecordDayFlows.Get(f.last, collections.Join3(day, who(operator).String(), recordDay))
	require.NoError(f.t, err)
	return row
}

func (f *ledgerFixture) recordDayRows() (rows []types.NodeRecordDayFlow) {
	f.t.Helper()
	require.NoError(f.t, f.k.RecordDayFlows.Walk(f.last, nil, func(_ recordDayKey, row types.NodeRecordDayFlow) (bool, error) {
		rows = append(rows, row)
		return false, nil
	}))
	return rows
}

func (f *ledgerFixture) closeDay(day uint64) {
	f.t.Helper()
	for blocks := 0; f.record(day).ClosedHeight == 0; blocks++ {
		require.Less(f.t, blocks, 50)
		f.block(day + 1)
		require.Empty(f.t, f.failures())
	}
	f.block(day + 1)
}

// Two days of work that become final together have the limits of both days, and an order
// whose record day is not known counts for the day it became final on.
func TestLimitsBelongToTheRecordDay(t *testing.T) {
	first := testGenesisDay
	final := first + 2
	run := func(recordDays ...uint64) *ledgerFixture {
		f := newRecordLedger(t, 500)
		f.run(first, final)
		for day := first; day <= final; day++ {
			f.bond(day, 20, 60_000)
		}
		for _, recordDay := range recordDays {
			f.sendRecorded(recordDay, f.order(1, 10, 20, 100_000*to1))
		}
		f.closeDay(final)
		f.checkExclusions(final)
		f.checkBooks()
		return f
	}
	for name, test := range map[string]struct {
		recordDays []uint64
		days       uint64
	}{
		"two days":          {[]uint64{first, first + 1}, 2},
		"three days":        {[]uint64{first, first + 1, final}, 3},
		"one day":           {[]uint64{first, first}, 1},
		"not known":         {[]uint64{0, 0}, 1},
		"known and unknown": {[]uint64{first, 0}, 2},
	} {
		t.Run(name, func(t *testing.T) {
			f := run(test.recordDays...)
			sent := uint64(len(test.recordDays)) * 100_000 * to1
			require.InDelta(t, float64(test.days*15_000*to1), float64(sent-f.excluded(final, 10, 20)), 5)
			reward := f.reward(final, 20, inferenceRole)
			require.LessOrEqual(t, reward, test.days*3_000*to1)
			require.InDelta(t, float64(test.days*3_000*to1), float64(reward), 20)
			for _, row := range f.recordDayRows() {
				require.InDelta(t, float64(15_000*to1), float64(units(t, row.CountedAmount)), 5)
				require.InDelta(t, float64(3_000*to1), float64(row.Reward), 5)
			}
		})
	}
}

// The orders of a record day share its limits whatever days they become final on, and
// do not take from those of another one.
func TestRecordDayLimitsAreUsedOnce(t *testing.T) {
	first := testGenesisDay
	f := newRecordLedger(t, 500)
	f.block(first)
	f.bond(first, 20, 60_000)
	counted, reward := uint64(0), uint64(0)
	for i, want := range []uint64{0, 10_000, 5_000, 0} {
		day := first + uint64(i)
		if i == 0 {
			f.closeDay(day)
			continue
		}
		f.bond(day, 20, 4_000_000)
		f.sendRecorded(first, f.order(1, 10, 20, 10_000*to1))
		if i == 3 {
			f.sendRecorded(day, f.order(1, 10, 20, 20_000*to1))
		}
		f.closeDay(day)
		row := f.recordDayRow(day, 20, first)
		require.InDelta(t, float64(want*to1), float64(units(t, row.CountedAmount)), 5, "day %d", i)
		counted, reward = counted+units(t, row.CountedAmount), reward+row.Reward
		if i == 3 {
			require.Equal(t, 20_000*to1, units(t, f.recordDayRow(day, 20, day).CountedAmount))
			require.InDelta(t, float64(10_000*to1), float64(f.excluded(day, 10, 20)), 5)
			require.Greater(t, f.reward(day, 20, inferenceRole), 3_000*to1, "the later day has its own limit")
		}
	}
	require.LessOrEqual(t, counted, 15_000*to1)
	require.LessOrEqual(t, reward, 3_000*to1)
	require.InDelta(t, float64(3_000*to1), float64(reward), 20)
	f.checkBooks()
}

// The flow a record day used is kept without a limit on the reward, too.
func TestRecordDayFlowWithoutARewardLimit(t *testing.T) {
	first := testGenesisDay
	f := newRecordLedger(t, 0)
	f.run(first, first+1)
	f.bond(first, 20, 60_000)
	for day := first + 1; day <= first+2; day++ {
		f.sendRecorded(first, f.order(1, 10, 20, 10_000*to1))
		f.closeDay(day)
	}
	require.InDelta(t, float64(5_000*to1), float64(f.excluded(first+2, 10, 20)), 5)
}

func TestLimitDay(t *testing.T) {
	const day = uint64(20_000)
	for recordDay, want := range map[uint64]uint64{
		0: day, day: day, day - 1: day - 1, day - types.RecordLagDays: day - types.RecordLagDays,
		day - types.RecordLagDays - 1: day, day + 1: day, 1: day,
	} {
		require.Equal(t, want, types.OrderFlow{Day: day, RecordDay: recordDay}.LimitDay(), "recorded on %d", recordDay)
	}
}

// Only days that are settled take from the limits of a record day: before or after the
// one being closed, but not one that was left halfway.
func TestUnsettledDaysUseNothing(t *testing.T) {
	first := testGenesisDay
	f := newRecordLedger(t, 500)
	f.run(first, first+4)
	for day := first; day <= first+3; day++ {
		require.NoError(t, f.k.RecordDayFlows.Set(f.last, collections.Join3(day, who(20).String(), first), types.NodeRecordDayFlow{
			Day: day, OperatorAddress: who(20).String(), RecordDay: first, Amount: shared.NewAmount(100), CountedAmount: shared.NewAmount(1 << (day - first)), Reward: 10 << (day - first),
		}))
	}
	used := func(closing uint64) (uint64, uint64) {
		flow, reward, err := f.k.usedOfRecordDay(f.last, closing, first+3, who(20).String(), first)
		require.NoError(t, err)
		return flow, reward
	}
	flow, reward := used(first + 1)
	require.Equal(t, uint64(1+4+8), flow)
	require.Equal(t, uint64(130), reward)
	open := f.record(first + 2)
	open.ClosedHeight = 0
	require.NoError(t, f.k.DayRecords.Set(f.last, open.Day, open))
	flow, reward = used(first + 1)
	require.Equal(t, uint64(1+8), flow)
	require.Equal(t, uint64(90), reward)
}

// The rows go once no order can count for their record day any more.
func TestRecordDaysArePruned(t *testing.T) {
	first := testGenesisDay
	f := newRecordLedger(t, 500)
	f.block(first)
	f.bond(first, 20, 60_000)
	f.send(f.order(1, 10, 20, 100*to1, types.CheckerFee{Checker: who(21), Amount: to1}))
	has := func(name string, get func(context.Context) (bool, error)) bool {
		t.Helper()
		found, err := get(f.last)
		require.NoError(t, err, name)
		return found
	}
	for day := first + 1; day <= first+types.RecordLagDays+types.ShareWindowDays+2; day++ {
		f.closeDay(day - 1)
		require.NoError(t, f.k.pruneEligibility(f.last))
		next := day // the oldest day that is not closed
		require.Equal(t, next <= first+types.RecordLagDays, has("flow", func(ctx context.Context) (bool, error) {
			return f.k.RecordDayFlows.Has(ctx, collections.Join3(first, who(20).String(), first))
		}), "the flow on day %d", day-first)
		require.Equal(t, next < first+types.RecordLagDays+types.ShareWindowDays, has("bond", func(ctx context.Context) (bool, error) {
			return f.k.WorkerBonds.Has(ctx, collections.Join(first, who(20).String()))
		}), "the bond on day %d", day-first)
		require.False(t, has("fee", func(ctx context.Context) (bool, error) {
			return f.k.DayCheckFees.Has(ctx, collections.Join4(first, modelKey(testModel(1), 1), who(20).String(), who(21).String()))
		}))
	}
}

// The check fees of flow above the limit of its node have no weight, in proportion. Those
// of other nodes and of orders that were not paid keep theirs.
func TestCheckFeesFollowTheFlowLimit(t *testing.T) {
	day := testGenesisDay
	f := newRecordLedger(t, 0)
	f.block(day)
	f.bond(day, 20, 40_000) // allows 10,000
	fee := func(checker byte, amount uint64) types.CheckerFee {
		return types.CheckerFee{Checker: who(checker), Amount: amount * to1}
	}
	f.send(f.order(1, 10, 20, 20_000*to1, fee(21, 400), fee(23, 100)))
	extra := f.order(1, 10, 20, 20_000*to1, fee(21, 400))
	f.send(extra)
	f.send(f.order(1, 10, 22, 20_000*to1, fee(21, 300)))
	unpaid := f.order(1, 10, 20, 0, fee(21, 50))
	f.send(unpaid)
	excluded := func(checker byte) uint64 { return f.weight(day, checker, checkerRole).ExcludedWeight }
	limit := func() {
		t.Helper()
		record := f.record(day)
		for _, step := range []func(context.Context, types.DayRecord) (bool, error){f.k.limitConcentration, f.k.limitCheckFees} {
			done, err := step(f.last, record)
			require.NoError(t, err)
			require.True(t, done)
		}
		f.checkExclusions(day)
	}
	f.last = f.at(day+1, 5)
	limit()
	require.Equal(t, 600*to1, excluded(21))
	require.Equal(t, 75*to1, excluded(23))
	require.Equal(t, 1_150*to1, f.weight(day, 21, checkerRole).Weight)
	limit()
	require.Equal(t, 600*to1, excluded(21), "applied again")

	// Half of what is left is above the limit. The fee of the order taken back stays.
	revoked := extra
	revoked.CheckerFees = nil
	require.NoError(t, f.k.RevokeOrderFlow(f.last, revoked, who(20)))
	limit()
	require.Equal(t, 400*to1, excluded(21))
	require.Equal(t, 50*to1, excluded(23))
	f.closeDay(day)
	require.Equal(t, 400*to1, excluded(21))
	f.checkExclusions(day)
	f.checkBooks()
}

// What is taken out of a pool can be more than what is left of it. Limits that change
// before the day is closed are applied again all the same.
func TestLargeExclusionsAreReplaced(t *testing.T) {
	day := testGenesisDay
	f := newRecordLedger(t, 500)
	f.block(day)
	f.bond(day, 20, 80) // allows 20
	fee := types.CheckerFee{Checker: who(21), Amount: 500 * to1}
	f.send(f.order(1, 10, 20, 90*to1, fee))
	extra := f.order(1, 10, 20, 10*to1)
	f.send(extra)
	f.send(f.order(1, 11, 20, 100*to1, fee))
	limit := func(kept uint64) {
		t.Helper()
		for _, step := range []func(context.Context, types.DayRecord) (bool, error){f.k.limitConcentration, f.k.limitCheckFees} {
			done, err := step(f.last, f.record(day))
			require.NoError(t, err)
			require.True(t, done)
		}
		f.checkExclusions(day)
		require.InDelta(t, float64(kept*to1), float64(f.excluded(day, 10, 20)+f.excluded(day, 11, 20)), 5)
	}
	f.last = f.at(day+1, 5)
	limit(180)
	require.NoError(t, f.k.RevokeOrderFlow(f.last, extra, who(10)))
	limit(170)
	f.closeDay(day)
	f.checkBooks()
}

func TestCheckFeesAreLimitedInParts(t *testing.T) {
	const workers, checkers = 100, 50
	day := testGenesisDay
	f := newRecordLedger(t, 0)
	f.block(day)
	for i := uint64(0); i < workers; i++ {
		order := f.order(1, 10, 20, 1_000*to1)
		order.Worker = node(i)
		for c := uint64(0); c < checkers; c++ {
			order.CheckerFees = append(order.CheckerFees, types.CheckerFee{Checker: node(workers + c), Amount: 4 * to1})
		}
		f.send(order)
		if i%2 == 0 {
			require.NoError(t, f.k.WorkerBonds.Set(f.last, collections.Join(day, node(i).String()), 1_000*to1))
		}
	}
	f.last = f.at(day+1, 5)
	record := f.record(day)
	done, err := f.k.limitConcentration(f.last, record)
	require.NoError(t, err)
	require.True(t, done)
	blocks := 0
	for done = false; !done; blocks++ {
		done, err = f.k.limitCheckFees(f.last, record)
		require.NoError(t, err)
		require.Less(t, blocks, 10)
	}
	require.Equal(t, workers*checkers/maxCheckFeeRowsPerBlock+1, blocks)
	f.checkExclusions(day)
	for c := uint64(0); c < checkers; c++ {
		row, err := f.k.DayPayeeWeights.Get(f.last, collections.Join4(day, modelKey(testModel(1), 1), node(workers+c).String(), uint32(checkerRole)))
		require.NoError(t, err)
		require.Equal(t, uint64(workers/2*3)*to1, row.ExcludedWeight)
	}
}

// An order taken back leaves its record day as if it had never been there.
func TestRevokedOrderLeavesItsRecordDay(t *testing.T) {
	first := testGenesisDay
	run := func(revoke bool) *ledgerFixture {
		f := newRecordLedger(t, 500)
		f.run(first, first+1)
		f.bond(first, 20, 60_000)
		f.sendRecorded(first, f.order(1, 10, 20, 9_000*to1))
		if revoke {
			extra := f.sendRecorded(first, f.order(1, 10, 20, 50_000*to1))
			late := f.sendRecorded(first, f.order(1, 10, 20, 70_000*to1))
			require.NoError(t, f.k.RevokeOrderFlow(f.last, extra, who(10)))
			f.last = f.at(first+2, 5)
			for _, step := range []func(context.Context, types.DayRecord) (bool, error){f.k.limitConcentration, f.k.limitCheckFees} {
				_, err := step(f.last, f.record(first+1))
				require.NoError(t, err)
			}
			require.NoError(t, f.k.RevokeOrderFlow(f.last, late, who(10)))
		}
		f.closeDay(first + 1)
		f.sendRecorded(first, f.order(1, 10, 20, 9_000*to1))
		f.closeDay(first + 2)
		return f
	}
	want, got := run(false), run(true)
	require.Equal(t, want.recordDayRows(), got.recordDayRows())
	for day := first + 1; day <= first+2; day++ {
		require.Equal(t, want.reward(day, 20, inferenceRole), got.reward(day, 20, inferenceRole))
	}
	require.InDelta(t, float64(6_000*to1), float64(units(t, got.recordDayRow(first+2, 20, first).CountedAmount)), 5)
}

// The rows survive an export, at any point of a close, and the days that follow come out
// the same.
func TestRecordDaysSurviveGenesis(t *testing.T) {
	first := testGenesisDay
	start := func() *ledgerFixture {
		f := newRecordLedger(t, 500)
		f.run(first, first+1)
		for day := first; day <= first+2; day++ {
			f.bond(day, 20, 60_000)
		}
		f.sendRecorded(first, f.order(1, 10, 20, 10_000*to1, types.CheckerFee{Checker: who(21), Amount: 90 * to1}))
		f.closeDay(first + 1)
		f.sendRecorded(first, f.order(1, 10, 20, 10_000*to1, types.CheckerFee{Checker: who(21), Amount: 90 * to1}))
		f.sendRecorded(first+1, f.order(2, 10, 20, 20_000*to1, types.CheckerFee{Checker: who(21), Amount: 70 * to1}))
		return f
	}
	fees := func(f *ledgerFixture) (rows []types.DayCheckFee) {
		require.NoError(t, f.k.DayCheckFees.Walk(f.last, nil, func(_ checkFeeKey, row types.DayCheckFee) (bool, error) {
			rows = append(rows, row)
			return false, nil
		}))
		return rows
	}
	for name, limited := range map[string]bool{"open": false, "halfway": true} {
		t.Run(name, func(t *testing.T) {
			f := start()
			if limited {
				f.last = f.at(first+3, 5)
				for _, step := range []func(context.Context, types.DayRecord) (bool, error){f.k.limitConcentration, f.k.limitCheckFees} {
					done, err := step(f.last, f.record(first+2))
					require.NoError(t, err)
					require.True(t, done)
				}
			}
			copied := newStore(t)
			importInto(t, f, copied)
			require.NotEmpty(t, fees(f))
			require.Equal(t, f.recordDayRows(), copied.recordDayRows())
			require.Equal(t, fees(f), fees(copied))
			last, err := f.k.LastBlockTime.Get(f.last)
			require.NoError(t, err)
			require.NoError(t, copied.k.LastBlockTime.Set(copied.last, last))
			for _, g := range []*ledgerFixture{f, copied} {
				g.closeDay(first + 2)
				g.checkBooks()
			}
			require.Equal(t, f.recordDayRows(), copied.recordDayRows())
			require.Equal(t, fees(f), fees(copied))
			require.Equal(t, f.record(first+2).Pay, copied.record(first+2).Pay)
			require.InDelta(t, float64(5_000*to1), float64(units(t, copied.recordDayRow(first+2, 20, first).CountedAmount)), 5)
		})
	}
}

func TestRecordDayRowsAreValidated(t *testing.T) {
	flow := types.NodeRecordDayFlow{Day: 20_020, OperatorAddress: who(20).String(), RecordDay: 20_010, Amount: shared.NewAmount(10), InferenceWeight: 9, CheckerWeight: 100, CountedAmount: shared.NewAmount(10), Reward: 5}
	fee := types.DayCheckFee{Day: 20_020, ModelId: testModel(1), ProfileVersion: 1, WorkerAddress: who(20).String(), CheckerAddress: who(21).String(), Weight: 5, ExcludedWeight: 5}
	f := newRecordLedger(t, 500)
	f.block(testGenesisDay)
	record := f.record(testGenesisDay)
	record.Day = 20_020
	validate := func(change func(*types.NodeRecordDayFlow, *types.DayCheckFee)) error {
		gs := ledgerGenesis()
		gs.DayRecords = []types.DayRecord{record}
		flow, fee := flow, fee
		change(&flow, &fee)
		gs.NodeRecordDayFlows, gs.DayCheckFees = []types.NodeRecordDayFlow{flow}, []types.DayCheckFee{fee}
		return gs.Validate()
	}
	require.NoError(t, validate(func(*types.NodeRecordDayFlow, *types.DayCheckFee) {}))
	for name, change := range map[string]func(*types.NodeRecordDayFlow, *types.DayCheckFee){
		"no day":           func(r *types.NodeRecordDayFlow, _ *types.DayCheckFee) { r.Day, r.RecordDay = 20_021, 20_021 },
		"later record day": func(r *types.NodeRecordDayFlow, _ *types.DayCheckFee) { r.RecordDay = r.Day + 1 },
		"old record day":   func(r *types.NodeRecordDayFlow, _ *types.DayCheckFee) { r.RecordDay = r.Day - types.RecordLagDays - 1 },
		"operator":         func(r *types.NodeRecordDayFlow, _ *types.DayCheckFee) { r.OperatorAddress = "x" },
		"amount":           func(r *types.NodeRecordDayFlow, _ *types.DayCheckFee) { r.Amount = shared.Amount{} },
		"inference weight": func(r *types.NodeRecordDayFlow, _ *types.DayCheckFee) { r.InferenceWeight = 11 },
		"counted":          func(r *types.NodeRecordDayFlow, _ *types.DayCheckFee) { r.CountedAmount = shared.NewAmount(11) },
		"model":            func(_ *types.NodeRecordDayFlow, r *types.DayCheckFee) { r.ModelId = nil },
		"profile":          func(_ *types.NodeRecordDayFlow, r *types.DayCheckFee) { r.ProfileVersion = 0 },
		"weight":           func(_ *types.NodeRecordDayFlow, r *types.DayCheckFee) { r.Weight, r.ExcludedWeight = 0, 0 },
		"excluded":         func(_ *types.NodeRecordDayFlow, r *types.DayCheckFee) { r.ExcludedWeight = 6 },
		"worker":           func(_ *types.NodeRecordDayFlow, r *types.DayCheckFee) { r.WorkerAddress = "" },
		"checker":          func(_ *types.NodeRecordDayFlow, r *types.DayCheckFee) { r.CheckerAddress = "" },
	} {
		require.Error(t, validate(change), name)
	}
}

// BenchmarkCloseOfALargeDay closes a day of 4,096 nodes that each take orders and check
// for three models: 24,576 rows in the GPU node pools. The orders of a node come from 3 or
// from 12 record days. It reports each block of the close. The store is in memory, so the
// times are below those of a node.
func BenchmarkCloseOfALargeDay(b *testing.B) {
	for _, recordDays := range []uint64{3, 12} {
		b.Run(fmt.Sprintf("record_days_%d", recordDays), func(b *testing.B) { closeLargeDay(b, recordDays) })
	}
}

func closeLargeDay(b *testing.B, recordDays uint64) {
	const nodes, models = 4_096, 3
	for range b.N {
		b.StopTimer()
		f := newRecordLedger(b, 500)
		first := testGenesisDay
		final := first + recordDays - 1
		f.run(first, final)
		for i := uint64(0); i < nodes; i++ {
			for day := first; day <= final; day++ {
				require.NoError(b, f.k.WorkerBonds.Set(f.last, collections.Join(day, node(i).String()), (100+i%400)*to1))
			}
			for n := uint64(0); n < recordDays; n++ {
				order := f.order(byte(n%models+1), byte(10+i%8), 20, (100+i%50)*to1, types.CheckerFee{Checker: node((i + 1) % nodes), Amount: 2 * to1})
				order.Worker = node(i)
				f.sendRecorded(first+n, order)
			}
		}
		b.StartTimer()
		for block := 1; f.record(final).ClosedHeight == 0; block++ {
			gas, start := f.ctx.GasMeter().GasConsumed(), time.Now()
			f.block(final + 1)
			b.Logf("block %d: %d ms, %d gas", block, time.Since(start).Milliseconds(), f.ctx.GasMeter().GasConsumed()-gas)
			require.Empty(b, f.failures())
			require.Less(b, block, 100)
		}
	}
}

// The reward of a Checker is charged to the record days by the check fees of each.
func TestCheckerRewardIsDividedOverItsRecordDays(t *testing.T) {
	first := testGenesisDay
	final := first + 1
	f := newRecordLedger(t, 500)
	f.run(first, final)
	for _, day := range []uint64{first, final} {
		f.bond(day, 20, 40_000_000)
		f.bond(day, 21, 40_000_000)
	}
	f.sendRecorded(first, f.order(1, 10, 20, 1_000*to1, types.CheckerFee{Checker: who(21), Amount: 90 * to1}))
	f.sendRecorded(final, f.order(1, 10, 20, 1_000*to1, types.CheckerFee{Checker: who(21), Amount: 30 * to1}))
	f.closeDay(final)
	early, late := f.recordDayRow(final, 21, first).Reward, f.recordDayRow(final, 21, final).Reward
	require.NotZero(t, late)
	require.InDelta(t, float64(3*late), float64(early), 5)
	require.InDelta(t, float64(f.reward(final, 21, checkerRole)), float64(early+late), 5)
	f.checkBooks()
}

// A revoked order also takes back what a close that is not finished set for its record
// day, so that the state can be exported at any time.
func TestRevokeResetsWhatAnUnfinishedCloseCounted(t *testing.T) {
	day := testGenesisDay
	f := newRecordLedger(t, 500)
	f.block(day)
	order := f.order(1, 10, 20, 100*to1)
	f.send(order)
	f.send(f.order(1, 10, 20, 50*to1))
	row := f.recordDayRow(day, 20, day)
	row.CountedAmount, row.Reward = row.Amount, 7
	require.NoError(t, f.k.RecordDayFlows.Set(f.last, collections.Join3(day, who(20).String(), day), row))
	f.last = f.at(day+1, 5)
	require.NoError(t, f.k.RevokeOrderFlow(f.last, order, who(10)))
	row = f.recordDayRow(day, 20, day)
	require.Equal(t, 50*to1, units(t, row.Amount))
	require.Zero(t, units(t, row.CountedAmount))
	require.Zero(t, row.Reward)
	gs, err := f.k.ExportGenesis(f.last)
	require.NoError(t, err)
	require.NoError(t, gs.Validate())
}

// setAsideRecordLedger cannot settle its second day while *broken is set. That day has
// flow above the limit, with check fees, of the record day before it.
func setAsideRecordLedger(t *testing.T, broken *bool) (*ledgerFixture, uint64) {
	first := testGenesisDay
	bad := first + 1
	f := newRecordLedger(t, 500)
	f.broken = func(day uint64) bool { return *broken && day == bad }
	f.run(first, bad)
	f.bond(first, 20, 60_000) // allows 15,000
	f.sendRecorded(first, f.order(1, 10, 20, 20_000*to1, types.CheckerFee{Checker: who(21), Amount: 400 * to1}))
	return f, bad
}

func (f *ledgerFixture) blocks(day uint64, count int) {
	for range count {
		f.block(day)
	}
}

// A day that is settled late has the same limits as any other, the one of the check fees
// included, and gets what the days settled before it left of them.
func TestDaySetAsideIsLimitedWhenItIsSettled(t *testing.T) {
	broken := true
	f, bad := setAsideRecordLedger(t, &broken)
	first := bad - 1
	f.blocks(bad+1, 2*closeAttempts)
	require.Equal(t, types.DayStatus_DAY_STATUS_SET_ASIDE, f.record(bad).Status)

	f.sendRecorded(first, f.order(1, 10, 20, 9_000*to1))
	f.blocks(bad+2, 2)
	require.NotZero(t, f.record(bad+1).ClosedHeight)
	require.Equal(t, 9_000*to1, units(t, f.recordDayRow(bad+1, 20, first).CountedAmount), "the day set aside uses nothing")

	broken = false
	f.retryNow(bad + 2)
	f.blocks(bad+2, 2)
	require.NotZero(t, f.record(bad).ClosedHeight)
	require.InDelta(t, float64(6_000*to1), float64(units(t, f.recordDayRow(bad, 20, first).CountedAmount)), 5)
	require.Equal(t, 280*to1, f.weight(bad, 21, checkerRole).ExcludedWeight, "14,000 of 20,000")
	f.checkExclusions(bad)
	reward := f.recordDayRow(bad, 20, first).Reward + f.recordDayRow(bad+1, 20, first).Reward
	require.LessOrEqual(t, reward, 3_000*to1)
	_, found, err := f.k.limitedDay(f.last)
	require.NoError(t, err)
	require.False(t, found, "nothing is left of the retry")
	has, err := f.k.CheckFeeCursor.Has(f.last)
	require.NoError(t, err)
	require.False(t, has)
	f.checkBooks()
}

// A retry that fails starts over completely: what the days since used counts in all of
// its steps.
func TestFailedRetryStartsOver(t *testing.T) {
	broken := true
	f, bad := setAsideRecordLedger(t, &broken)
	first := bad - 1
	f.blocks(bad+1, 2*closeAttempts)
	stale := collections.Join4(bad, modelKey(testModel(1), 1), who(20).String(), who(21).String())
	require.NoError(t, f.k.CheckFeeCursor.Set(f.last, stale))
	require.NoError(t, f.k.CapSummed.Set(f.last, collections.Join(bad+1, uint64(7))))
	f.retryNow(bad + 1)
	for name, has := range map[string]func(context.Context) (bool, error){
		"flow": f.k.ConcentrationCursor.Has, "fees": f.k.CheckFeeCursor.Has, "sum": f.k.CapCursor.Has, "summed": f.k.CapSummed.Has,
	} {
		left, err := has(f.last)
		require.NoError(t, err)
		require.False(t, left, name)
	}
	f.sendRecorded(first, f.order(1, 10, 20, 9_000*to1))
	f.blocks(bad+2, 2)
	broken = false
	require.NoError(t, f.k.CheckFeeCursor.Set(f.last, stale))
	f.retryNow(bad + 2)
	f.blocks(bad+2, 2)
	require.NotZero(t, f.record(bad).ClosedHeight)
	require.Equal(t, 280*to1, f.weight(bad, 21, checkerRole).ExcludedWeight)
	f.checkBooks()
}

// The retry of a day with more rows than a block reads goes on in the next blocks, also
// when only Checkers have rewards.
func TestLargeDaySetAsideIsSettled(t *testing.T) {
	const operators = 3_000
	for name, paid := range map[string]bool{"orders": true, "checks only": false} {
		t.Run(name, func(t *testing.T) {
			broken := true
			bad := testGenesisDay
			f := newRecordLedger(t, 500)
			f.broken = func(day uint64) bool { return broken && day == bad }
			f.block(bad)
			for i := uint64(0); i < operators; i++ {
				for model := byte(1); model <= 2; model++ {
					order := f.order(model, 10, 20, 0, types.CheckerFee{Checker: node(i), Amount: to1})
					if paid {
						order = f.order(model, 10, 20, 100*to1)
						order.Worker = node(i)
					}
					f.send(order)
				}
			}
			f.blocks(bad+1, 2*closeAttempts+10)
			require.Equal(t, types.DayStatus_DAY_STATUS_SET_ASIDE, f.record(bad).Status)
			attempts := f.record(bad).FailedAttempts
			f.retryNow(bad + 1)
			f.blocks(bad+1, 20)
			require.Equal(t, attempts+1, f.record(bad).FailedAttempts, "a retry that fails waits for the next one")
			broken = false
			f.retryNow(bad + 1)
			require.Zero(t, f.record(bad).ClosedHeight, "it takes several blocks")
			f.blocks(bad+1, 10)
			require.NotZero(t, f.record(bad).ClosedHeight)
			f.checkBooks()
		})
	}
}
