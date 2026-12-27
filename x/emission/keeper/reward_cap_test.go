package keeper

import (
	"math/rand"
	"testing"

	"cosmossdk.io/collections"
	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/emission/types"
)

const checkerRole = types.RewardRole_REWARD_ROLE_CHECKER

// newCappedLedger limits the reward of a day to bps of the bond.
func newCappedLedger(t *testing.T, bps uint32) *ledgerFixture {
	f := newLedger(t)
	f.addValidator(100, 500_000*to1, 0, 0)
	params, err := f.k.Params.Get(f.ctx)
	require.NoError(t, err)
	params.OperatorDailyRewardBpsOfBond = bps
	require.NoError(t, f.k.Params.Set(f.ctx, params))
	return f
}

func (f *ledgerFixture) bond(day uint64, worker byte, amount uint64) {
	f.t.Helper()
	require.NoError(f.t, f.k.WorkerBonds.Set(f.last, collections.Join(day, who(worker).String()), amount*to1))
}

func (f *ledgerFixture) reward(day uint64, payee byte, roles ...types.RewardRole) (amount uint64) {
	f.t.Helper()
	for _, role := range roles {
		reward, err := f.k.earnedReward(f.last, day, who(payee).String(), role)
		require.NoError(f.t, err)
		amount += reward.amount
	}
	return amount
}

// The limit is one for all models and both roles of an operator. What is above it stays
// in the bucket, and nobody else's reward changes. The orders are recorded in full.
func TestDailyRewardCap(t *testing.T) {
	run := func(bps uint32) *ledgerFixture {
		f := newCappedLedger(t, bps)
		f.block(testGenesisDay)
		f.bond(testGenesisDay, 20, 60_000)
		f.bond(testGenesisDay, 21, 300_000)
		f.send(f.order(1, 10, 20, 100_000*to1, types.CheckerFee{Checker: who(21), Amount: 2_000 * to1}))
		f.send(f.order(2, 10, 20, 50_000*to1, types.CheckerFee{Checker: who(20), Amount: 1_000 * to1}))
		f.send(f.order(1, 11, 21, 5_000*to1))
		f.send(f.order(3, 11, 22, 1_000*to1, types.CheckerFee{Checker: who(20), Amount: 500 * to1}))
		f.block(testGenesisDay + 1)
		f.block(testGenesisDay + 1)
		require.Empty(t, f.failures())
		return f
	}
	free, capped := run(0), run(500)
	day := testGenesisDay
	require.Greater(t, free.reward(day, 20, inferenceRole, checkerRole), 40_000*to1)
	require.LessOrEqual(t, capped.reward(day, 20, inferenceRole, checkerRole), 3_000*to1)
	require.InDelta(t, float64(3_000*to1), float64(capped.reward(day, 20, inferenceRole, checkerRole)), 10)
	require.NotZero(t, capped.reward(day, 20, checkerRole))
	for _, payee := range []byte{10, 11, 21, 22} {
		require.InDelta(t, float64(free.reward(day, payee, inferenceRole, checkerRole, gatewayRole)),
			float64(capped.reward(day, payee, inferenceRole, checkerRole, gatewayRole)), 2, "payee %d", payee)
	}

	before, after := free.record(day), capped.record(day)
	held := units(t, before.Pay) - units(t, after.Pay)
	require.InDelta(t, float64(free.reward(day, 20, inferenceRole, checkerRole)-3_000*to1), float64(held), 10)
	require.Equal(t, units(t, before.WaterAfter)+held, units(t, after.WaterAfter))
	bucket, err := capped.k.Bucket.Get(capped.last)
	require.NoError(t, err)
	require.Equal(t, after.WaterAfter, bucket.Water)
	require.Equal(t, before.GatewayAmount, after.GatewayAmount)
	require.Equal(t, before.ValidatorAmount, after.ValidatorAmount)
	require.Equal(t, before.QualifiedFlow, after.QualifiedFlow)
	require.Less(t, units(t, after.TeamAmount), units(t, before.TeamAmount))
	require.Less(t, units(t, after.RemainderCarried), uint64(20), "nothing of it goes to the nodes of the next day")

	require.Equal(t, free.weight(day, 20, inferenceRole).Weight, capped.weight(day, 20, inferenceRole).Weight)
	require.NotZero(t, capped.weight(day, 20, inferenceRole).CappedWeight)
	require.Zero(t, capped.weight(day, 21, inferenceRole).CappedWeight)
	require.Zero(t, free.model(day).CappedGpuWeight)
	for _, f := range []*ledgerFixture{free, capped} {
		f.checkBooks()
		f.run(day+2, day+9)
		f.checkBooks()
	}
}

// The limit goes by the largest bond of the days before, however large it is. An
// operator without a known bond is not limited, one with a bond of zero earns nothing.
func TestDailyRewardCapFollowsTheBond(t *testing.T) {
	f := newCappedLedger(t, 500)
	f.block(testGenesisDay)
	f.bond(testGenesisDay-1, 21, 300_000)
	f.bond(testGenesisDay, 21, 180_000)
	f.bond(testGenesisDay-3, 22, 300_000)
	f.bond(testGenesisDay, 22, 180_000)
	f.bond(testGenesisDay, 23, 0)
	f.bond(testGenesisDay, 24, 20)
	f.bond(testGenesisDay, 25, 3_000_000)
	for worker := byte(20); worker <= 24; worker++ {
		f.send(f.order(1, 10, worker, 100_000*to1))
	}
	f.send(f.order(1, 10, 25, 400_000*to1))
	f.block(testGenesisDay + 1)
	for worker, want := range map[byte]uint64{21: 15_000, 22: 9_000, 23: 0, 24: 1} {
		got := f.reward(testGenesisDay, worker, inferenceRole)
		require.LessOrEqual(t, got, want*to1)
		require.InDelta(t, float64(want*to1), float64(got), 10, "worker %d", worker)
	}
	for worker, least := range map[byte]uint64{20: 28_000, 25: 112_000} {
		require.Greater(t, f.reward(testGenesisDay, worker, inferenceRole), least*to1, "worker %d", worker)
		require.Zero(t, f.weight(testGenesisDay, worker, inferenceRole).CappedWeight)
	}
	f.block(testGenesisDay + 1)
	f.checkBooks()
}

// The days a bond is taken from can differ between the models of an operator: one that
// was not read on the day goes by the first read after it. The largest bond counts,
// whichever model has it.
func TestDailyRewardCapTakesTheLargestBondOfTheModels(t *testing.T) {
	for _, late := range []byte{1, 2} {
		f := newCappedLedger(t, 500)
		params, err := f.k.Params.Get(f.ctx)
		require.NoError(t, err)
		params.RewardFlowBpsOfBond = 100_000
		require.NoError(t, f.k.Params.Set(f.ctx, params))
		f.block(testGenesisDay)
		f.send(f.order(1, 10, 20, 100_000*to1))
		f.send(f.order(2, 10, 20, 100_000*to1))
		f.bond(testGenesisDay, 20, 300_000)
		f.bond(testGenesisDay+1, 20, 60_000)
		key := modelKey(testModel(late), 1)
		require.NoError(t, f.k.ShareTotals.Remove(f.last, collections.Join(testGenesisDay, key)))
		require.NoError(t, f.k.ShareTotals.Set(f.last, collections.Join(testGenesisDay+1, key), 1))
		require.NoError(t, f.k.WorkerShares.Set(f.last, collections.Join3(testGenesisDay+1, key, who(20).String()), types.ShareDenominator))
		f.block(testGenesisDay + 1)
		for model := byte(1); model <= 2; model++ {
			row, err := f.k.DayPayeeWeights.Get(f.last, collections.Join4(testGenesisDay, modelKey(testModel(model), 1), who(20).String(), uint32(inferenceRole)))
			require.NoError(t, err)
			require.NotZero(t, row.CappedWeight)
		}
		got := f.reward(testGenesisDay, 20, inferenceRole)
		require.LessOrEqual(t, got, 15_000*to1)
		require.InDelta(t, float64(15_000*to1), float64(got), 10, "model %d was read late", late)
	}
}

// Taking an order back from a capped operator takes its part of the capped reward, and
// a forfeited one gives up no more than it had.
func TestCappedRewardIsRevokedInPart(t *testing.T) {
	for name, forfeit := range map[string]bool{"revoked": false, "and forfeited": true} {
		t.Run(name, func(t *testing.T) {
			f := newCappedLedger(t, 500)
			f.block(testGenesisDay)
			f.bond(testGenesisDay, 20, 20_000)
			bad := f.order(1, 10, 20, 25_000*to1)
			f.send(bad)
			f.send(f.order(1, 10, 20, 75_000*to1))
			f.block(testGenesisDay + 1)
			f.block(testGenesisDay + 1)
			require.NoError(t, f.k.RevokeOrderFlow(f.last, bad, who(20)))
			revoked, err := f.k.revokedPart(f.last, testGenesisDay, who(20).String(), inferenceRole)
			require.NoError(t, err)
			require.InDelta(t, float64(250*to1), float64(revoked), 10)
			if forfeit {
				_, err := f.k.ForfeitDayReward(f.last, testGenesisDay, who(20), inferenceRole)
				require.NoError(t, err)
			}
			f.run(testGenesisDay+2, testGenesisDay+9)
			f.checkBooks()
		})
	}
}

// A capped day goes on alike after an export and import: revoking an order of it and
// claiming its reward give the same, before the mint and after it.
func TestCappedDayAfterAnImport(t *testing.T) {
	for _, days := range []uint64{1, 7} {
		f := newCappedLedger(t, 500)
		f.block(testGenesisDay)
		f.bond(testGenesisDay, 20, 20_000)
		bad := f.order(1, 10, 20, 25_000*to1)
		f.send(bad)
		f.send(f.order(1, 10, 20, 75_000*to1))
		f.run(testGenesisDay+1, testGenesisDay+days)
		f.block(testGenesisDay + days)
		require.NotZero(t, f.weight(testGenesisDay, 20, inferenceRole).CappedWeight)

		copied := newStore(t)
		importInto(t, f, copied)
		requireSameExport(t, f, copied)
		last, err := f.k.LastBlockTime.Get(f.last)
		require.NoError(t, err)
		require.NoError(t, copied.k.LastBlockTime.Set(copied.last, last))
		var claimed []uint64
		for _, ledger := range []*ledgerFixture{f, copied} {
			require.NoError(t, ledger.k.RevokeOrderFlow(ledger.last, bad, who(20)))
			ledger.run(testGenesisDay+days+1, testGenesisDay+9)
			claimed = append(claimed, units(t, ledger.claim(who(20), 9).Amount))
			ledger.checkBooks()
		}
		require.Equal(t, claimed[0], claimed[1])
		require.InDelta(t, float64(750*to1), float64(claimed[0]), 10)
	}
}

// Every limit is far above the rewards: the day is the same as without any.
func TestDailyRewardCapOutOfReach(t *testing.T) {
	var records []types.DayRecord
	for _, bps := range []uint32{0, 500} {
		f := newCappedLedger(t, bps)
		f.block(testGenesisDay)
		f.bond(testGenesisDay, 20, 1_000_000)
		f.send(f.order(1, 10, 20, 100_000*to1))
		f.block(testGenesisDay + 1)
		f.block(testGenesisDay + 1)
		record := f.record(testGenesisDay)
		record.Params = types.EmissionParamsV1{}
		records = append(records, record)
	}
	require.Equal(t, records[0], records[1])
}

// However the reward of an operator is spread over the models, rounding never takes it
// above the limit.
func TestDailyRewardCapIsNeverExceeded(t *testing.T) {
	f := newCappedLedger(t, 500)
	random := rand.New(rand.NewSource(1))
	capped := 0
	for i := uint64(0); i < 200; i++ {
		day, limits := testGenesisDay+i, map[byte]uint64{}
		if i == 0 {
			f.block(day)
		}
		for _, worker := range []byte{20, 21} {
			limits[worker] = uint64(random.Intn(1_500) + 1)
			require.NoError(t, f.k.WorkerBonds.Clear(f.last, collections.NewPrefixedPairRange[uint64, string](day-1)))
			require.NoError(t, f.k.WorkerBonds.Set(f.last, collections.Join(day, who(worker).String()), limits[worker]*20))
		}
		for model := byte(1); model <= 3; model++ {
			f.send(f.order(model, 10, 20, uint64(random.Intn(2_000)+50)))
			f.send(f.order(model, 10, 21, uint64(random.Intn(2_000)+50)))
		}
		f.block(day + 1)
		for worker, limit := range limits {
			got := f.reward(day, worker, inferenceRole)
			require.LessOrEqual(t, got, limit)
			if f.weight(day, worker, inferenceRole).CappedWeight != 0 {
				capped++
				require.InDelta(t, float64(limit), float64(got), 10)
			}
		}
	}
	require.Greater(t, capped, 100)
}

// A limit just below the reward is where rounding matters most.
func TestDailyRewardCapJustBelowTheReward(t *testing.T) {
	random := rand.New(rand.NewSource(2))
	for range 30 {
		var amounts [6]uint64
		for i := range amounts {
			amounts[i] = uint64(random.Intn(2_000) + 50)
		}
		run := func(limit uint64) uint64 {
			f := newCappedLedger(t, 500)
			f.block(testGenesisDay)
			require.NoError(t, f.k.WorkerBonds.Set(f.last, collections.Join(testGenesisDay, who(20).String()), limit*20))
			for i, amount := range amounts {
				f.send(f.order(byte(i%3)+1, 10, 20+byte(i/3), amount))
			}
			f.block(testGenesisDay + 1)
			return f.reward(testGenesisDay, 20, inferenceRole)
		}
		limit := run(1<<40) - 1
		require.LessOrEqual(t, run(limit), limit)
	}
}
