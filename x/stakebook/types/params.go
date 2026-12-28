package types

import (
	"fmt"

	shared "github.com/TrueOpen/node/x/shared/types"
)

const (
	// StakebookParamsSchemaVersionV1 is the only parameter body version.
	StakebookParamsSchemaVersionV1 = uint32(1)

	utoPerTO1      = uint64(1_000_000)
	maxBasisPoints = uint32(10_000)
	maxParamDays   = uint32(365)
	// minUnbondDays is the shortest unbonding time governance may set for channels,
	// gateways and validators. Hub has the same limit for GPU nodes.
	minUnbondDays       = uint32(14)
	maxExpiriesPerBlock = uint32(1_000)
	// MaxBootstrapTermDays is the longest time bootstrap funds are lent for at once.
	MaxBootstrapTermDays   = uint64(180)
	maxStakeParamsMultiple = uint32(1_000_000)
)

func to1(amount uint64) shared.Amount { return shared.NewAmount(amount * utoPerTO1) }

// DefaultParams are the preset values of the economic model. Bootstrap funds
// cannot be allocated until bootstrap_operator_address is set.
func DefaultParams() StakebookParamsV1 {
	zero := shared.NewAmount(0)
	return StakebookParamsV1{
		SchemaVersion:             StakebookParamsSchemaVersionV1,
		ChannelStakeMultiple:      15,
		FeeInQuotaBps:             600,
		FeeOverQuotaBps:           2_100,
		ChannelUnbondDays:         14,
		ChannelTier2MinReal:       to1(10_000_000),
		ChannelTier3MinReal:       to1(50_000_000),
		SingleCardAverageBond:     to1(300_000),
		OperatorThresholdMultiple: 100,
		GatewayUnbondDays:         21,
		ValidatorUnbondDays:       21,
		DelegationCapMultiple:     10,
		MinCommissionBps:          500,
		MaxCommissionBps:          1_000,
		CommissionNoticeDays:      7,
		BootstrapRoleCaps: []RoleCap{
			// One GPU address gets at most the bond of the largest card.
			{Role: StakeRole_STAKE_ROLE_GPU, Cap: to1(315_000_000), PerAddressCap: to1(300_000), PerClusterCap: zero},
			// Validators and gateways share 210 million; the split follows the
			// preset of seven seats at 30 million each.
			{Role: StakeRole_STAKE_ROLE_VALIDATOR, Cap: to1(120_000_000), PerAddressCap: zero, PerClusterCap: zero},
			{Role: StakeRole_STAKE_ROLE_GATEWAY, Cap: to1(90_000_000), PerAddressCap: zero, PerClusterCap: zero},
			{Role: StakeRole_STAKE_ROLE_CHANNEL, Cap: to1(525_000_000), PerAddressCap: zero, PerClusterCap: zero},
		},
		BootstrapDailyAllocationCap:  to1(105_000_000),
		MaxBootstrapExpiriesPerBlock: 50,
		CheckerBountyBps:             0,
		RoutineTier:                  VoteTierParams{QuorumBps: 1_500, ThresholdNumerator: 1, ThresholdDenominator: 2},
		HighTier:                     VoteTierParams{QuorumBps: 2_500, ThresholdNumerator: 2, ThresholdDenominator: 3},
		StakeVotingActivationTotal:   to1(210_000_000),
		StakeVotingActivationDays:    14,
		MinVotePower:                 to1(1),
	}
}

// ClusterCap returns per_cluster_cap, and zero for parameters stored before it existed.
func (c RoleCap) ClusterCap() (uint64, error) {
	if c.PerClusterCap.AtomicUnits == "" {
		return 0, nil
	}
	return shared.ParseAmount(c.PerClusterCap)
}

// Validate refuses a parameter body whose rules contradict each other.
func (p StakebookParamsV1) Validate() error {
	if p.SchemaVersion != StakebookParamsSchemaVersionV1 {
		return fmt.Errorf("schema_version must be %d", StakebookParamsSchemaVersionV1)
	}
	if p.ValidatorSlashOwnStakeOnly || p.GatewayFaultDoubleDispatchHeight != 0 || p.GatewayFaultDrawHeight != 0 || p.GatewayFaultInputMismatchHeight != 0 ||
		p.GatewayFaultSlashTier1Bps != 0 || p.GatewayFaultSlashTier2Bps != 0 || p.GatewayFaultDelayBlocks != 0 ||
		p.GatewayFaultPayMultipleBps != 0 || p.GatewayFaultHoldMaxBlocks != 0 {
		return fmt.Errorf("fields 28-36 are not supported by this version")
	}
	if p.ChannelStakeMultiple == 0 || p.ChannelStakeMultiple > maxStakeParamsMultiple ||
		p.OperatorThresholdMultiple == 0 || p.OperatorThresholdMultiple > maxStakeParamsMultiple ||
		p.DelegationCapMultiple > maxStakeParamsMultiple {
		return fmt.Errorf("a stake multiple is out of range")
	}
	if p.FeeInQuotaBps > p.FeeOverQuotaBps || p.FeeOverQuotaBps > maxBasisPoints {
		return fmt.Errorf("fee_in_quota_bps must not exceed fee_over_quota_bps, and neither may exceed %d", maxBasisPoints)
	}
	for _, days := range []struct {
		name  string
		value uint32
		least uint32
	}{
		{"channel_unbond_days", p.ChannelUnbondDays, minUnbondDays},
		{"gateway_unbond_days", p.GatewayUnbondDays, minUnbondDays},
		{"validator_unbond_days", p.ValidatorUnbondDays, minUnbondDays},
		{"commission_notice_days", p.CommissionNoticeDays, 0},
		{"stake_voting_activation_days", p.StakeVotingActivationDays, 0},
	} {
		if days.value < days.least || days.value > maxParamDays {
			return fmt.Errorf("%s must be in [%d, %d]", days.name, days.least, maxParamDays)
		}
	}
	if p.MinCommissionBps > p.MaxCommissionBps || p.MaxCommissionBps > maxBasisPoints || p.CheckerBountyBps > maxBasisPoints {
		return fmt.Errorf("commission bounds or checker_bounty_bps are invalid")
	}
	if p.BootstrapOperatorAddress != "" {
		if _, err := shared.CanonicalBech32Address("bootstrap_operator_address", p.BootstrapOperatorAddress); err != nil {
			return err
		}
	}
	previous := StakeRole_STAKE_ROLE_UNSPECIFIED
	for _, roleCap := range p.BootstrapRoleCaps {
		if _, known := StakeRole_name[int32(roleCap.Role)]; !known || roleCap.Role <= previous {
			return fmt.Errorf("bootstrap_role_caps must name each role once, ascending")
		}
		previous = roleCap.Role
		cluster, err := roleCap.ClusterCap()
		if err != nil {
			return fmt.Errorf("bootstrap_role_caps: per_cluster_cap: %w", err)
		}
		if cluster == 0 {
			continue
		}
		one, err := shared.ParseAmount(roleCap.PerAddressCap)
		if err != nil || roleCap.Role != StakeRole_STAKE_ROLE_GPU || one == 0 || cluster < one {
			return fmt.Errorf("per_cluster_cap is only for GPU nodes and at least per_address_cap, which it needs")
		}
	}
	if p.MaxBootstrapExpiriesPerBlock == 0 || p.MaxBootstrapExpiriesPerBlock > maxExpiriesPerBlock {
		return fmt.Errorf("max_bootstrap_expiries_per_block must be in [1, %d]", maxExpiriesPerBlock)
	}
	for _, tier := range []VoteTierParams{p.RoutineTier, p.HighTier} {
		if tier.QuorumBps == 0 || tier.QuorumBps > maxBasisPoints ||
			tier.ThresholdDenominator == 0 || tier.ThresholdNumerator >= tier.ThresholdDenominator {
			return fmt.Errorf("a vote tier is invalid")
		}
	}
	for _, positive := range []struct {
		name   string
		amount shared.Amount
	}{
		{"single_card_average_bond", p.SingleCardAverageBond},
		{"stake_voting_activation_total", p.StakeVotingActivationTotal},
		{"min_vote_power", p.MinVotePower},
	} {
		if value, err := shared.ParseAmount(positive.amount); err != nil || value == 0 {
			return fmt.Errorf("%s must be a positive amount", positive.name)
		}
	}
	tier2, err := shared.ParseAmount(p.ChannelTier2MinReal)
	if err != nil {
		return fmt.Errorf("channel_tier2_min_real: %w", err)
	}
	tier3, err := shared.ParseAmount(p.ChannelTier3MinReal)
	if err != nil {
		return fmt.Errorf("channel_tier3_min_real: %w", err)
	}
	if tier2 > tier3 {
		return fmt.Errorf("channel_tier2_min_real exceeds channel_tier3_min_real")
	}
	return nil
}
