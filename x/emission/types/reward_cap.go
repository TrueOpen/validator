package types

import "fmt"

const (
	// EventTypeDailyRewardCapped reports how many operators reached the daily reward
	// limit on a day, and what stayed in the bucket for it.
	EventTypeDailyRewardCapped = "daily_reward_capped"
	AttributeKeyOperators      = "operators"
	// EventTypeDaySetAside reports a day later days no longer wait for, and the
	// amount reserved for it.
	EventTypeDaySetAside = "day_set_aside"
	// EventTypeDayVoided reports a day that was given up, and the amount that went back
	// into the bucket.
	EventTypeDayVoided = "day_voided"

	// RewardFlowBpsOfBond applies while EmissionParamsV1.reward_flow_bps_of_bond is
	// zero.
	RewardFlowBpsOfBond = uint64(2_500)

	// RecommendedOperatorDailyRewardBpsOfBond is the value a mainnet genesis starts with.
	RecommendedOperatorDailyRewardBpsOfBond = uint32(500)

	// maxRewardFlowBpsOfBond is ten times the bond.
	maxRewardFlowBpsOfBond = uint32(100_000)
)

// DailyFlowAllowance is how much of the flow of a node with this bond may earn emission
// on a day. Orders above it are accepted and paid like any other.
func (p EmissionParamsV1) DailyFlowAllowance(bond uint64) uint64 {
	return mulDivSaturating(bond, orConstant(p.RewardFlowBpsOfBond, RewardFlowBpsOfBond), uint64(maxBasisPoints))
}

// DailyRewardLimit is the largest INFERENCE and CHECKER reward of an operator with this
// bond on a day. It holds only while operator_daily_reward_bps_of_bond is not zero.
func (p EmissionParamsV1) DailyRewardLimit(bond uint64) uint64 {
	return mulDivSaturating(bond, uint64(p.OperatorDailyRewardBpsOfBond), uint64(maxBasisPoints))
}

// ShareOfRoundedUp is ShareOf, rounded up.
func ShareOfRoundedUp(amount, part, total uint64) (uint64, error) {
	if part > total {
		return 0, fmt.Errorf("part %d exceeds the total %d", part, total)
	}
	if total == 0 {
		return 0, nil
	}
	return mulDivCeil(amount, part, total), nil
}

// HoldBack leaves amount of the GPU node pool in the bucket. The builders are paid for
// what is left of the payout only; the validators and the gateways keep theirs.
func (r DayResult) HoldBack(amount uint64, params DailyParams) (DayResult, error) {
	if amount > r.GPU {
		return r, fmt.Errorf("day %d cannot hold back %d of %d", r.Day, amount, r.GPU)
	}
	r.GPU -= amount
	r.Paid -= amount
	r.settleRest(params)
	return r, r.CheckConservation()
}
