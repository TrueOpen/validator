package types

import (
	"math"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDailyRewardLimit(t *testing.T) {
	params := EmissionParamsV1{OperatorDailyRewardBpsOfBond: 500}
	for bond, want := range map[uint64]uint64{0: 0, 19: 0, 20: 1, 120_000: 6_000, 300_000: 15_000} {
		require.Equal(t, want, params.DailyRewardLimit(bond), "bond %d", bond)
	}
	params.OperatorDailyRewardBpsOfBond = 10_000
	require.Equal(t, uint64(math.MaxUint64), params.DailyRewardLimit(math.MaxUint64))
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
