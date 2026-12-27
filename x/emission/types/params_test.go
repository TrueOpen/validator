package types

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestEmissionParamsValidate(t *testing.T) {
	require.NoError(t, DefaultParams().Validate())
	for name, mutate := range map[string]func(*EmissionParamsV1){
		"zero rate":                      func(p *EmissionParamsV1) { p.EmissionRatePpm = 0 },
		"equal share too big":            func(p *EmissionParamsV1) { p.ValidatorEqualShareBps = 10_001 },
		"exempt part too big":            func(p *EmissionParamsV1) { p.ConcentrationExemptBondBps = 10_001 },
		"quantity multiple below one":    func(p *EmissionParamsV1) { p.OutlierQuantityMultipleBps = 9_999 },
		"price multiple too big":         func(p *EmissionParamsV1) { p.OutlierPriceCapMultipleBps = 1_000_001 },
		"reward flow too big":            func(p *EmissionParamsV1) { p.RewardFlowBpsOfBond = 100_001 },
		"reward limits not valid":        func(p *EmissionParamsV1) { p.OperatorDailyRewardCaps = rewardCaps(0, 0) },
		"no maturity delay":              func(p *EmissionParamsV1) { p.RewardDelayDays = 0 },
		"no rows per block":              func(p *EmissionParamsV1) { p.MaxRewardRowsPerBlock = 0 },
		"no notice of a new beneficiary": func(p *EmissionParamsV1) { p.BeneficiaryChangeDelaySeconds = 0 },
		"no time to accept":              func(p *EmissionParamsV1) { p.BeneficiaryChangeExpirySeconds = p.BeneficiaryChangeDelaySeconds },
	} {
		t.Run(name, func(t *testing.T) {
			params := DefaultParams()
			mutate(&params)
			require.Error(t, params.Validate())
		})
	}
}
