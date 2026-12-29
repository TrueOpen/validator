package types

import (
	"testing"

	"github.com/stretchr/testify/require"

	shared "github.com/TrueOpen/node/x/shared/types"
)

func noBondTestParams() HubParamsV2 {
	params := DefaultHubParams().WithV1C3Recommended()
	params.SchemaVersion = HubParamsSchemaVersionV4
	params.Economics = &EconomicsParamsV1{
		ServiceUnbondingSeconds: 1_209_600, ModelRegistrationDeposit: shared.NewAmount(0),
		TreasuryAnnualSpendCap: shared.NewAmount(1_000), TreasuryLargeSpendAmount: shared.NewAmount(100),
		RoleFaultRetentionSeconds: 2_592_000,
	}
	params.NoBond = &NoBondParamsV1{WaivedBond: shared.NewAmount(1_000_000_000)}
	return params
}

func TestNoBondParams(t *testing.T) {
	params := noBondTestParams()
	require.NoError(t, params.Validate())
	require.Equal(t, uint64(1_000_000_000), params.WaivedBondUnits())
	require.Zero(t, DefaultHubParams().WaivedBondUnits())
	require.False(t, params.AdmissionCheckRuleOn())
	checked := noBondTestParams()
	checked.NoBond.AdmissionCheckRule, checked.NoBond.AdmissionCheckDeadlineBlocks, checked.NoBond.AdmissionCheckRetryBlocks = 1, 9_000, 1_500
	require.NoError(t, checked.Validate())
	require.True(t, checked.AdmissionCheckRuleOn())
	checked.NoBond.WaivedBond = shared.NewAmount(0)
	require.NoError(t, checked.Validate(), "a node with a bond can be held to it too")

	for name, tc := range map[string]struct {
		change func(*HubParamsV2)
		want   string
	}{
		"empty group":       {func(p *HubParamsV2) { p.NoBond = &NoBondParamsV1{WaivedBond: shared.NewAmount(0)} }, "must be left out"},
		"no amount":         {func(p *HubParamsV2) { p.NoBond = &NoBondParamsV1{} }, "no_bond"},
		"too large":         {func(p *HubParamsV2) { p.NoBond.WaivedBond = shared.NewAmount(maxWaivedBond + 1) }, "at most"},
		"below the minimum": {func(p *HubParamsV2) { p.NoBond.WaivedBond = shared.NewAmount(1) }, "service_bond_min_initial"},
		"below a floor": {func(p *HubParamsV2) {
			p.Service.WorkerBondFloorByTier = []WorkerBondFloorV1{{ResourceTier: 1, MinBond: shared.NewAmount(1_000_000_001)}}
		}, "floor 1000000001 of tier 1"},
		"unknown rule":     {func(p *HubParamsV2) { p.NoBond.AdmissionCheckRule = 2 }, "is unknown"},
		"times alone":      {func(p *HubParamsV2) { p.NoBond.AdmissionCheckDeadlineBlocks = 1 }, "need admission_check_rule 1"},
		"rule alone":       {func(p *HubParamsV2) { p.NoBond.AdmissionCheckRule = 1 }, "deadline_blocks must be within"},
		"no time to retry": {func(p *HubParamsV2) { p.NoBond.AdmissionCheckRule, p.NoBond.AdmissionCheckDeadlineBlocks = 1, 1 }, "retry_blocks must be within"},
		"too long": {func(p *HubParamsV2) {
			p.NoBond.AdmissionCheckRule, p.NoBond.AdmissionCheckRetryBlocks, p.NoBond.AdmissionCheckDeadlineBlocks = 1, 1, maxAdmissionCheckBlocks+1
		}, "deadline_blocks must be within"},
		"old schema": {func(p *HubParamsV2) {
			p.SchemaVersion, p.Economics = HubParamsSchemaVersionV3, nil
		}, "no_bond requires Hub schema_version 4"},
	} {
		t.Run(name, func(t *testing.T) {
			params := noBondTestParams()
			tc.change(&params)
			require.ErrorContains(t, params.Validate(), tc.want)
		})
	}
}

func TestNoBondIsSetByAGenesisOrAnUpgradeOnly(t *testing.T) {
	with, without := noBondTestParams(), noBondTestParams()
	without.NoBond = nil
	higher := noBondTestParams()
	higher.NoBond.WaivedBond = shared.NewAmount(2_000_000_000)
	for _, pair := range [][2]HubParamsV2{{without, with}, {with, without}, {with, higher}} {
		field, changed := GenesisOnlyHubParamsChanged(pair[0], pair[1])
		require.True(t, changed)
		require.Equal(t, "no_bond.waived_bond", field.Name)
		require.True(t, field.RequiresSupportReindex)
	}
	checked := noBondTestParams()
	checked.NoBond.AdmissionCheckRule = 1
	field, changed := GenesisOnlyHubParamsChanged(with, checked)
	require.True(t, changed)
	require.Equal(t, "no_bond.admission_check_rule", field.Name)
	_, changed = GenesisOnlyHubParamsChanged(with, noBondTestParams())
	require.False(t, changed)
}
