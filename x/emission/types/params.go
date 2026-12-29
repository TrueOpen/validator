package types

import (
	"fmt"

	shared "github.com/TrueOpen/node/x/shared/types"
)

const (
	// EmissionParamsSchemaVersionV1 is the only parameter body version.
	EmissionParamsSchemaVersionV1 = uint32(1)

	maxBasisPoints      = uint32(10_000)
	maxParamDays        = uint32(3_650)
	maxRewardRowsPerBlk = uint32(1_000)
)

// Rates that fix the total supply. They are not parameters on purpose.
const (
	builderTeamRate       = uint64(9_375)
	builderInvestorRate   = uint64(9_375)
	builderFoundationRate = uint64(9_375)
	decayNumerator        = uint64(97)
	decayDenominator      = uint64(100)
	decayPeriodDays       = uint64(30)
)

func to1(amount uint64) shared.Amount { return shared.NewAmount(amount * UTO1PerTO1) }

// DefaultParams are the preset rates of the economic model.
func DefaultParams() EmissionParamsV1 {
	return EmissionParamsV1{
		SchemaVersion:             EmissionParamsSchemaVersionV1,
		EmissionRatePpm:           330_000,
		GpuSplitParts:             29,
		ValidatorSplitParts:       2,
		GatewaySplitParts:         2,
		BucketCapDays:             60,
		ReliefMultiple:            10,
		RewardDelayDays:           7,
		OverflowAnnualSpendCap:    to1(420_000_000),
		ClaimExpiryDays:           90,
		MaxRewardRowsPerBlock:     50,
		MaxClaimDays:              90,
		OutlierPercentileBps:      9_500,
		OutlierWindowDays:         7,
		OutlierBucketWidthBps:     500,
		OutlierPayerDailySamples:  100,
		ConcentrationMultipleBps:  30_000,
		ConcentrationExemptAmount: to1(3_000),
		ValidatorEqualShareBps:    5_000,
		MaxOrderAmount:            shared.NewAmount(0),

		BeneficiaryChangeDelaySeconds:  PresetBeneficiaryChangeDelay,
		BeneficiaryChangeExpirySeconds: PresetBeneficiaryChangeExpiry,
	}
}

// DailyParams combines the governed rates with the fixed ones.
func (p EmissionParamsV1) DailyParams() DailyParams {
	return DailyParams{
		EmissionRatePPM:   uint64(p.EmissionRatePpm),
		SplitGPU:          uint64(p.GpuSplitParts),
		SplitGateway:      uint64(p.GatewaySplitParts),
		SplitValidator:    uint64(p.ValidatorSplitParts),
		BuilderTeam:       builderTeamRate,
		BuilderInvestor:   builderInvestorRate,
		BuilderFoundation: builderFoundationRate,
		BucketCapDays:     uint64(p.BucketCapDays),
		ReliefMultiple:    uint64(p.ReliefMultiple),
		DecayNum:          decayNumerator,
		DecayDen:          decayDenominator,
		PeriodDays:        decayPeriodDays,
	}
}

// Validate refuses a parameter body the daily settlement cannot run with.
func (p EmissionParamsV1) Validate() error {
	if p.SchemaVersion != EmissionParamsSchemaVersionV1 {
		return fmt.Errorf("schema_version must be %d", EmissionParamsSchemaVersionV1)
	}
	if p.MintedDayClawbackFromDay != 0 {
		return fmt.Errorf("minted_day_clawback_from_day is not supported by this version")
	}
	if err := p.DailyParams().Validate(); err != nil {
		return err
	}
	for _, days := range []struct {
		name  string
		value uint32
	}{
		{"bucket_cap_days", p.BucketCapDays}, {"relief_multiple", p.ReliefMultiple},
		{"reward_delay_days", p.RewardDelayDays}, {"claim_expiry_days", p.ClaimExpiryDays},
		{"max_claim_days", p.MaxClaimDays}, {"outlier_window_days", p.OutlierWindowDays},
	} {
		if days.value == 0 || days.value > maxParamDays {
			return fmt.Errorf("%s must be in [1, %d]", days.name, maxParamDays)
		}
	}
	if p.MaxRewardRowsPerBlock == 0 || p.MaxRewardRowsPerBlock > maxRewardRowsPerBlk {
		return fmt.Errorf("max_reward_rows_per_block must be in [1, %d]", maxRewardRowsPerBlk)
	}
	if p.OutlierPercentileBps == 0 || p.OutlierPercentileBps > maxBasisPoints ||
		p.OutlierBucketWidthBps == 0 || p.OutlierBucketWidthBps > maxBasisPoints || p.OutlierPayerDailySamples == 0 {
		return fmt.Errorf("outlier parameters are invalid")
	}
	if p.OutlierBucketWidthBps < minOutlierBucketWidthBps {
		return fmt.Errorf("outlier_bucket_width_bps must be at least %d", minOutlierBucketWidthBps)
	}
	// The model cap is divided by the rate, so a rate of zero has no meaning.
	if p.EmissionRatePpm == 0 {
		return fmt.Errorf("emission_rate_ppm must be positive")
	}
	for _, multiple := range []struct {
		name  string
		value uint32
	}{{"outlier_quantity_multiple_bps", p.OutlierQuantityMultipleBps}, {"outlier_price_cap_multiple_bps", p.OutlierPriceCapMultipleBps}} {
		if multiple.value != 0 && (multiple.value < maxBasisPoints || multiple.value > maxOutlierMultipleBps) {
			return fmt.Errorf("%s must be 0 or in [%d, %d]", multiple.name, maxBasisPoints, maxOutlierMultipleBps)
		}
	}
	if p.ConcentrationExemptBondBps > maxBasisPoints {
		return fmt.Errorf("concentration_exempt_bond_bps must be at most %d", maxBasisPoints)
	}
	if p.RewardFlowBpsOfBond > maxRewardFlowBpsOfBond {
		return fmt.Errorf("reward_flow_bps_of_bond must be at most %d", maxRewardFlowBpsOfBond)
	}
	if p.OperatorDailyRewardBpsOfBond > maxBasisPoints {
		return fmt.Errorf("operator_daily_reward_bps_of_bond must be at most %d", maxBasisPoints)
	}
	if p.ValidatorEqualShareBps > maxBasisPoints {
		return fmt.Errorf("validator_equal_share_bps must be at most %d", maxBasisPoints)
	}
	if p.ConcentrationMultipleBps != 0 && p.ConcentrationMultipleBps < maxBasisPoints {
		return fmt.Errorf("concentration_multiple_bps must be 0 or at least %d", maxBasisPoints)
	}
	if _, err := shared.ParseAmount(p.OverflowAnnualSpendCap); err != nil {
		return fmt.Errorf("overflow_annual_spend_cap: %w", err)
	}
	if _, err := shared.ParseAmount(p.ConcentrationExemptAmount); err != nil {
		return fmt.Errorf("concentration_exempt_amount: %w", err)
	}
	if _, err := p.OrderCap(); err != nil {
		return fmt.Errorf("max_order_amount: %w", err)
	}
	if err := ValidateBeneficiaryChangeWindow(p.BeneficiaryChangeDelaySeconds, p.BeneficiaryChangeExpirySeconds); err != nil {
		return fmt.Errorf("beneficiary change: %w", err)
	}
	return nil
}
