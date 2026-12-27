package keeper

import (
	"testing"

	"cosmossdk.io/collections"
	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/emission/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

const checkerRole = types.RewardRole_REWARD_ROLE_CHECKER

// rewardCaps takes pairs of a bond and a limit in TO1.
func rewardCaps(pairs ...uint64) (caps []types.OperatorDailyRewardCapV1) {
	for i := 0; i < len(pairs); i += 2 {
		caps = append(caps, types.OperatorDailyRewardCapV1{FromBond: shared.NewAmount(pairs[i] * to1), MaxReward: shared.NewAmount(pairs[i+1] * to1)})
	}
	return caps
}

func newCappedLedger(t *testing.T, caps ...uint64) *ledgerFixture {
	f := newLedger(t)
	f.addValidator(100, 500_000*to1, 0, 0)
	params, err := f.k.Params.Get(f.ctx)
	require.NoError(t, err)
	params.OperatorDailyRewardCaps = rewardCaps(caps...)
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
	run := func(caps ...uint64) *ledgerFixture {
		f := newCappedLedger(t, caps...)
		f.block(testGenesisDay)
		f.send(f.order(1, 10, 20, 100_000*to1, types.CheckerFee{Checker: who(21), Amount: 2_000 * to1}))
		f.send(f.order(2, 10, 20, 50_000*to1, types.CheckerFee{Checker: who(20), Amount: 1_000 * to1}))
		f.send(f.order(1, 11, 21, 5_000*to1))
		f.send(f.order(3, 11, 22, 1_000*to1, types.CheckerFee{Checker: who(20), Amount: 500 * to1}))
		f.block(testGenesisDay + 1)
		f.block(testGenesisDay + 1)
		require.Empty(t, f.failures())
		return f
	}
	free, capped := run(), run(0, 3_000)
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

// The limit goes by the largest bond of the days before. An operator without a known
// bond has the lowest one.
func TestDailyRewardCapFollowsTheBond(t *testing.T) {
	f := newCappedLedger(t, 120_000, 1_000, 180_000, 1_500, 300_000, 2_500)
	f.block(testGenesisDay)
	f.bond(testGenesisDay-1, 21, 300_000)
	f.bond(testGenesisDay, 21, 180_000)
	f.bond(testGenesisDay, 22, 180_000)
	f.bond(testGenesisDay, 23, 299_999)
	f.bond(testGenesisDay, 24, 5_000)
	for worker := byte(20); worker <= 24; worker++ {
		f.send(f.order(1, 10, worker, 100_000*to1))
	}
	f.bond(testGenesisDay-3, 22, 300_000)
	f.block(testGenesisDay + 1)
	for worker, want := range map[byte]uint64{20: 1_000, 21: 2_500, 22: 1_500, 23: 1_500, 24: 1_000} {
		got := f.reward(testGenesisDay, worker, inferenceRole)
		require.LessOrEqual(t, got, want*to1)
		require.InDelta(t, float64(want*to1), float64(got), 10, "worker %d", worker)
	}
	f.block(testGenesisDay + 1)
	f.checkBooks()
}

// Taking an order back from a capped operator takes its part of the capped reward, and
// a forfeited one gives up no more than it had.
func TestCappedRewardIsRevokedInPart(t *testing.T) {
	for name, forfeit := range map[string]bool{"revoked": false, "and forfeited": true} {
		t.Run(name, func(t *testing.T) {
			f := newCappedLedger(t, 0, 1_000)
			f.block(testGenesisDay)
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

// Every limit is far above the rewards: the day is the same as without any.
func TestDailyRewardCapOutOfReach(t *testing.T) {
	var records []types.DayRecord
	for _, caps := range [][]uint64{nil, {0, 1_000_000}} {
		f := newCappedLedger(t, caps...)
		f.block(testGenesisDay)
		f.send(f.order(1, 10, 20, 100_000*to1))
		f.block(testGenesisDay + 1)
		f.block(testGenesisDay + 1)
		record := f.record(testGenesisDay)
		record.Params = types.EmissionParamsV1{}
		records = append(records, record)
	}
	require.Equal(t, records[0], records[1])
}
