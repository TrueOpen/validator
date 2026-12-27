package types

import (
	"fmt"

	shared "github.com/TrueOpen/node/x/shared/types"
)

const (
	// EventTypeDailyRewardCapped reports how many operators reached the daily reward
	// limit on a day, and what stayed in the bucket for it.
	EventTypeDailyRewardCapped = "daily_reward_capped"
	AttributeKeyOperators      = "operators"
	// EventTypeDaySetAside reports a day later days no longer wait for, and the
	// amount reserved for it.
	EventTypeDaySetAside = "day_set_aside"

	// RewardFlowBpsOfBond applies while EmissionParamsV1.reward_flow_bps_of_bond is
	// zero.
	RewardFlowBpsOfBond = uint64(2_500)

	maxDailyRewardCaps = 16
	// maxRewardFlowBpsOfBond is ten times the bond.
	maxRewardFlowBpsOfBond = uint32(100_000)
)

// DailyFlowAllowance is how much of the flow of a node with this bond may earn emission
// on a day. Orders above it are accepted and paid like any other.
func (p EmissionParamsV1) DailyFlowAllowance(bond uint64) uint64 {
	return mulDivSaturating(bond, orConstant(p.RewardFlowBpsOfBond, RewardFlowBpsOfBond), uint64(maxBasisPoints))
}

// DailyRewardCaps is the parsed form of EmissionParamsV1.operator_daily_reward_caps.
type DailyRewardCaps []struct{ fromBond, maxReward uint64 }

// DailyRewardCaps parses and checks the limits. No operator is limited without entries.
func (p EmissionParamsV1) DailyRewardCaps() (DailyRewardCaps, error) {
	if len(p.OperatorDailyRewardCaps) > maxDailyRewardCaps {
		return nil, fmt.Errorf("operator_daily_reward_caps has %d entries, at most %d are allowed", len(p.OperatorDailyRewardCaps), maxDailyRewardCaps)
	}
	caps := make(DailyRewardCaps, len(p.OperatorDailyRewardCaps))
	for i, entry := range p.OperatorDailyRewardCaps {
		var err error
		if caps[i].fromBond, err = shared.ParseAmount(entry.FromBond); err != nil {
			return nil, fmt.Errorf("operator_daily_reward_caps[%d].from_bond: %w", i, err)
		}
		if caps[i].maxReward, err = shared.ParseAmount(entry.MaxReward); err != nil {
			return nil, fmt.Errorf("operator_daily_reward_caps[%d].max_reward: %w", i, err)
		}
		if caps[i].maxReward == 0 {
			return nil, fmt.Errorf("operator_daily_reward_caps[%d].max_reward must be positive", i)
		}
		if i != 0 && (caps[i].fromBond <= caps[i-1].fromBond || caps[i].maxReward < caps[i-1].maxReward) {
			return nil, fmt.Errorf("operator_daily_reward_caps[%d] must have a larger from_bond than the entry before and no smaller max_reward", i)
		}
	}
	return caps, nil
}

// For returns the limit of a bond: that of the last entry it reaches, and of the first
// one when it reaches none. The caller checked that there are entries.
func (c DailyRewardCaps) For(bond uint64) uint64 {
	limit := c[0].maxReward
	for _, entry := range c {
		if bond >= entry.fromBond {
			limit = entry.maxReward
		}
	}
	return limit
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
