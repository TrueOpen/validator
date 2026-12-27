package types

import (
	"fmt"
	"math/bits"
)

const (
	// FullUtilizationBps is a model whose stake carried as much as the order quota lets it.
	FullUtilizationBps = uint32(10_000)
	// MaxUtilizationBps bounds the utilization recorded for a day, so that one day
	// cannot outweigh the others in the average.
	MaxUtilizationBps = 2 * FullUtilizationBps

	maxEmissionRateTiers       = 16
	maxEmissionRateAverageDays = uint32(90)
)

// Recommended values of the rate rules. DefaultParams leaves them unset, which keeps
// one rate for every model and day.
const (
	RecommendedEmissionRateMinEntities    = uint32(3)
	RecommendedEmissionRateAverageDays    = uint32(28)
	RecommendedEmissionRateRaiseMarginBps = uint32(1_000)
)

// RecommendedEmissionRateTiers go with an emission_rate_ppm of 330000
// and a concentration_multiple_bps of 30000.
func RecommendedEmissionRateTiers() []EmissionRateTierV1 {
	return []EmissionRateTierV1{
		{FromUtilizationBps: 200, EmissionRatePpm: 260_000},
		{FromUtilizationBps: 400, EmissionRatePpm: 200_000},
		{FromUtilizationBps: 700, EmissionRatePpm: 165_000},
		{FromUtilizationBps: 1_000, EmissionRatePpm: 140_000},
		{FromUtilizationBps: 1_500, EmissionRatePpm: 120_000},
		{FromUtilizationBps: 2_000, EmissionRatePpm: 110_000},
		{FromUtilizationBps: 2_500, EmissionRatePpm: 100_000},
	}
}

// UtilizationBps is flow as a part of capacity, rounded up, at most
// MaxUtilizationBps.
func UtilizationBps(flow, capacity uint64) uint32 {
	if flow == 0 {
		return 0
	}
	high, low := bits.Mul64(flow, uint64(FullUtilizationBps))
	if high >= capacity {
		return MaxUtilizationBps
	}
	quotient, remainder := bits.Div64(high, low, capacity)
	if quotient >= uint64(MaxUtilizationBps) {
		return MaxUtilizationBps
	}
	if remainder != 0 {
		quotient++
	}
	return uint32(quotient)
}

// ModelEmissionRate is the rate of a model with tiers set. previous is the rate it
// earned last, zero when there is none. A rate falls at once and rises only when the
// utilization is below the tier by the margin.
func (p EmissionParamsV1) ModelEmissionRate(utilizationBps, entities, previous uint32) uint32 {
	if len(p.EmissionRateTiers) == 0 {
		return p.EmissionRatePpm
	}
	if entities < p.EmissionRateMinEntities {
		return p.EmissionRateTiers[len(p.EmissionRateTiers)-1].EmissionRatePpm
	}
	// In units of 1/10000 basis point.
	exact := uint64(utilizationBps) * uint64(maxBasisPoints)
	rate := p.tierRate(exact)
	if previous == 0 || rate <= previous {
		return rate
	}
	return max(previous, p.tierRate(exact+uint64(utilizationBps)*uint64(p.EmissionRateRaiseMarginBps)))
}

func (p EmissionParamsV1) tierRate(utilization uint64) uint32 {
	rate := p.EmissionRatePpm
	for _, tier := range p.EmissionRateTiers {
		if utilization < uint64(tier.FromUtilizationBps)*uint64(maxBasisPoints) {
			break
		}
		rate = tier.EmissionRatePpm
	}
	return rate
}

func (p EmissionParamsV1) validateRateTiers() error {
	if len(p.EmissionRateTiers) > maxEmissionRateTiers {
		return fmt.Errorf("emission_rate_tiers must have at most %d entries", maxEmissionRateTiers)
	}
	from, rate := uint32(0), p.EmissionRatePpm
	for i, tier := range p.EmissionRateTiers {
		if tier.FromUtilizationBps <= from || tier.FromUtilizationBps > FullUtilizationBps {
			return fmt.Errorf("emission_rate_tiers[%d]: from_utilization_bps must rise and be in [1, %d]", i, FullUtilizationBps)
		}
		if tier.EmissionRatePpm == 0 || tier.EmissionRatePpm >= rate {
			return fmt.Errorf("emission_rate_tiers[%d]: emission_rate_ppm must be positive and below the rate before it", i)
		}
		from, rate = tier.FromUtilizationBps, tier.EmissionRatePpm
	}
	if len(p.EmissionRateTiers) == 0 && (p.EmissionRateMinEntities != 0 || p.EmissionRateAverageDays != 0 || p.EmissionRateRaiseMarginBps != 0) {
		return fmt.Errorf("the emission rate rules need emission_rate_tiers")
	}
	if p.EmissionRateAverageDays > maxEmissionRateAverageDays {
		return fmt.Errorf("emission_rate_average_days must be at most %d", maxEmissionRateAverageDays)
	}
	if p.EmissionRateRaiseMarginBps > maxBasisPoints {
		return fmt.Errorf("emission_rate_raise_margin_bps must be at most %d", maxBasisPoints)
	}
	return nil
}
