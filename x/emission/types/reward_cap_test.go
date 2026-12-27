package types

import (
	"math"
	"testing"

	"github.com/stretchr/testify/require"

	shared "github.com/TrueOpen/node/x/shared/types"
)

// rewardCaps takes pairs of a bond and a limit.
func rewardCaps(pairs ...uint64) (caps []OperatorDailyRewardCapV1) {
	for i := 0; i < len(pairs); i += 2 {
		caps = append(caps, OperatorDailyRewardCapV1{FromBond: shared.NewAmount(pairs[i]), MaxReward: shared.NewAmount(pairs[i+1])})
	}
	return caps
}

func TestDailyRewardCaps(t *testing.T) {
	params := EmissionParamsV1{OperatorDailyRewardCaps: rewardCaps(120, 10, 180, 15, 300, 15)}
	caps, err := params.DailyRewardCaps()
	require.NoError(t, err)
	for bond, want := range map[uint64]uint64{0: 10, 119: 10, 120: 10, 179: 10, 180: 15, 300: 15, math.MaxUint64: 15} {
		require.Equal(t, want, caps.For(bond), "bond %d", bond)
	}
	caps, err = EmissionParamsV1{}.DailyRewardCaps()
	require.NoError(t, err)
	require.Empty(t, caps)

	many := make([]uint64, 0, 34)
	for i := uint64(0); i < 17; i++ {
		many = append(many, i, 1)
	}
	for name, entries := range map[string][]OperatorDailyRewardCapV1{
		"no reward":           rewardCaps(1, 0),
		"the same bond twice": rewardCaps(1, 1, 1, 2),
		"bonds descend":       rewardCaps(2, 1, 1, 2),
		"limits descend":      rewardCaps(1, 2, 2, 1),
		"too many":            rewardCaps(many...),
		"no amount":           {{FromBond: shared.NewAmount(1)}},
		"no bond":             {{MaxReward: shared.NewAmount(1)}},
	} {
		_, err := EmissionParamsV1{OperatorDailyRewardCaps: entries}.DailyRewardCaps()
		require.Error(t, err, name)
	}
	_, err = EmissionParamsV1{OperatorDailyRewardCaps: rewardCaps(many[:32]...)}.DailyRewardCaps()
	require.NoError(t, err)
}

func TestDailyFlowAllowance(t *testing.T) {
	require.Equal(t, uint64(75_000), EmissionParamsV1{}.DailyFlowAllowance(300_000))
	require.Equal(t, uint64(30_000), EmissionParamsV1{RewardFlowBpsOfBond: 1_000}.DailyFlowAllowance(300_000))
	require.Zero(t, EmissionParamsV1{}.DailyFlowAllowance(0))
	require.Equal(t, uint64(math.MaxUint64), EmissionParamsV1{RewardFlowBpsOfBond: 100_000}.DailyFlowAllowance(math.MaxUint64))
}

// What is held back is water again, overflow included, and the builders are paid for
// the rest only.
func TestHoldBack(t *testing.T) {
	params := DefaultParams().DailyParams()
	for name, water := range map[string]uint64{"an empty bucket": 0, "a full bucket": 60_000_000_000} {
		t.Run(name, func(t *testing.T) {
			result, _, err := SettleDay(SettlementState{Water: water, SupplyQuota: 1_000_000_000, BuilderQuota: 1, ValidatorFloor: 7}, params, 1_000_000_000)
			require.NoError(t, err)
			held, err := result.HoldBack(100_000_000, params)
			require.NoError(t, err)
			require.Equal(t, result.GPU-100_000_000, held.GPU)
			require.Equal(t, result.Paid-100_000_000, held.Paid)
			require.Equal(t, result.WaterAfter+result.Overflow+100_000_000, held.WaterAfter+held.Overflow)
			require.Equal(t, []uint64{result.Gateway, result.ValidatorShare, result.ValidatorTopUp}, []uint64{held.Gateway, held.ValidatorShare, held.ValidatorTopUp})
			want := result.Team + result.Investor + result.Foundation - mulDivFloor(100_000_000, params.builderRate(), BuilderRateDenominator)
			require.InDelta(t, float64(want), float64(held.Team+held.Investor+held.Foundation), 1)
			require.LessOrEqual(t, held.WaterAfter, max(result.WaterAfter+100_000_000, 1_000_000_000*params.BucketCapDays))
			require.LessOrEqual(t, held.WaterAfter, 1_000_000_000*params.BucketCapDays)

			same, err := result.HoldBack(0, params)
			require.NoError(t, err)
			require.Equal(t, result, same)
			_, err = result.HoldBack(result.GPU+1, params)
			require.Error(t, err)
		})
	}
}
