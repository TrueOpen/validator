package types

import (
	"math"
	"testing"

	"github.com/stretchr/testify/require"
)

func tieredParams() EmissionParamsV1 {
	params := DefaultParams()
	params.EmissionRateTiers = RecommendedEmissionRateTiers()
	params.EmissionRateMinEntities = RecommendedEmissionRateMinEntities
	params.EmissionRateAverageDays = RecommendedEmissionRateAverageDays
	params.EmissionRateRaiseMarginBps = RecommendedEmissionRateRaiseMarginBps
	return params
}

func TestUtilization(t *testing.T) {
	for _, tc := range []struct {
		flow, capacity uint64
		want           uint32
	}{
		{0, 0, 0}, {0, 5, 0}, {1, 0, MaxUtilizationBps}, {1, 1, 10_000}, {1, 3, 3_334}, {3, 2, 15_000}, {2, 1, MaxUtilizationBps},
		{9, 1, MaxUtilizationBps}, {1, math.MaxUint64, 1}, {math.MaxUint64, 1, MaxUtilizationBps}, {math.MaxUint64, math.MaxUint64, 10_000},
	} {
		require.Equal(t, tc.want, UtilizationBps(tc.flow, tc.capacity), "%d of %d", tc.flow, tc.capacity)
	}
}

func TestModelEmissionRate(t *testing.T) {
	plain := DefaultParams()
	require.Equal(t, plain.EmissionRatePpm, plain.ModelEmissionRate(MaxUtilizationBps, 0, 1), "without tiers there is one rate")

	params := tieredParams()
	require.NoError(t, params.Validate())
	for _, tc := range []struct {
		name                            string
		utilization, entities, previous uint32
		want                            uint32
	}{
		{"unused", 0, 3, 0, 330_000},
		{"below the first tier", 549, 3, 0, 330_000},
		{"at a tier", 550, 3, 0, 215_000},
		{"below the next", 999, 3, 0, 215_000},
		{"last tier", 2_500, 3, 0, 100_000},
		{"above everything", MaxUtilizationBps, 3, 0, 100_000},
		{"few entities", 0, 2, 330_000, 100_000},
		{"falls at once", 1_000, 3, 330_000, 165_000},
		{"stays", 1_000, 3, 165_000, 165_000},
		{"too close to rise", 999, 3, 165_000, 165_000},
		{"the margin is part of the tier above", 910, 3, 165_000, 165_000},
		{"rises below the margin", 909, 3, 165_000, 215_000},
		{"rises only as far as the margin lets it", 540, 3, 100_000, 215_000},
		{"rises over several tiers", 100, 3, 100_000, 330_000},
		{"a previous rate that is no tier any more", 999, 3, 200_000, 200_000},
	} {
		require.Equal(t, tc.want, params.ModelEmissionRate(tc.utilization, tc.entities, tc.previous), tc.name)
	}
	params.EmissionRateRaiseMarginBps = 0
	require.Equal(t, uint32(215_000), params.ModelEmissionRate(999, 3, 165_000), "without a margin it rises at the tier")
	params.EmissionRateMinEntities = 0
	require.Equal(t, uint32(330_000), params.ModelEmissionRate(0, 0, 0), "zero turns the entity rule off")
}

func TestEmissionRateRulesValidate(t *testing.T) {
	for name, mutate := range map[string]func(*EmissionParamsV1){
		"tier from zero": func(p *EmissionParamsV1) { p.EmissionRateTiers[0].FromUtilizationBps = 0 },
		"same tier twice": func(p *EmissionParamsV1) {
			p.EmissionRateTiers[1].FromUtilizationBps = p.EmissionRateTiers[0].FromUtilizationBps
		},
		"tier out of reach": func(p *EmissionParamsV1) { p.EmissionRateTiers[4].FromUtilizationBps = 10_001 },
		"no rate":           func(p *EmissionParamsV1) { p.EmissionRateTiers[4].EmissionRatePpm = 0 },
		"rate does not fall": func(p *EmissionParamsV1) {
			p.EmissionRateTiers[1].EmissionRatePpm = p.EmissionRateTiers[0].EmissionRatePpm
		},
		"first rate is the base": func(p *EmissionParamsV1) { p.EmissionRateTiers[0].EmissionRatePpm = p.EmissionRatePpm },
		"too many days":          func(p *EmissionParamsV1) { p.EmissionRateAverageDays = 91 },
		"margin too large":       func(p *EmissionParamsV1) { p.EmissionRateRaiseMarginBps = 10_001 },
		"too many tiers": func(p *EmissionParamsV1) {
			p.EmissionRateTiers = nil
			for i := range uint32(17) {
				p.EmissionRateTiers = append(p.EmissionRateTiers, EmissionRateTierV1{FromUtilizationBps: i + 1, EmissionRatePpm: 1_000 - i})
			}
		},
		"unused minimum samples":   func(p *EmissionParamsV1) { p.OutlierMinSamples = 1 },
		"unused quantity multiple": func(p *EmissionParamsV1) { p.OutlierQuantityMultipleBps = 1 },
		"unused price multiple":    func(p *EmissionParamsV1) { p.OutlierPriceCapMultipleBps = 1 },
		"unused exempt part":       func(p *EmissionParamsV1) { p.ConcentrationExemptBondBps = 1 },
		"entities without tiers":   func(p *EmissionParamsV1) { *p = DefaultParams(); p.EmissionRateMinEntities = 1 },
		"average without tiers":    func(p *EmissionParamsV1) { *p = DefaultParams(); p.EmissionRateAverageDays = 1 },
		"margin without tiers":     func(p *EmissionParamsV1) { *p = DefaultParams(); p.EmissionRateRaiseMarginBps = 1 },
	} {
		t.Run(name, func(t *testing.T) {
			params := tieredParams()
			mutate(&params)
			require.Error(t, params.Validate())
		})
	}
	params := tieredParams()
	params.EmissionRateTiers = nil
	for i := range uint32(16) {
		params.EmissionRateTiers = append(params.EmissionRateTiers, EmissionRateTierV1{FromUtilizationBps: i + 1, EmissionRatePpm: 1_000 - i})
	}
	require.NoError(t, params.Validate(), "sixteen tiers are allowed")
}

func TestGenesisRefusesRowsNothingReads(t *testing.T) {
	require.NoError(t, DefaultGenesis().Validate())
	for name, mutate := range map[string]func(*GenesisState){
		"shares":  func(gs *GenesisState) { gs.NodeWeightShares = []NodeWeightShare{{}} },
		"weights": func(gs *GenesisState) { gs.DayModelPoolWeights = []DayModelPoolWeight{{}} },
		"bonds":   func(gs *GenesisState) { gs.NodeDayBonds = []NodeDayBond{{}} },
		"quotas":  func(gs *GenesisState) { gs.DayNodeQuotas = []DayNodeQuota{{}} },
	} {
		gs := DefaultGenesis()
		mutate(gs)
		require.ErrorContains(t, gs.Validate(), "not supported yet", name)
	}
}
