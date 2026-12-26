package keeper

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/stakebook/types"
)

// hubWithFees is a hub keeper that also answers for the task module's fees.
type hubWithFees struct {
	*fakeHost
	gateway, validator uint32
}

func (h *hubWithFees) ProtocolFeeParts(context.Context) (uint32, uint32, error) {
	return h.gateway, h.validator, nil
}

func (f *fixture) updateParams(authority string, version uint64, change func(*types.StakebookParamsV1)) error {
	params, err := f.k.Params.Get(f.ctx)
	require.NoError(f.t, err)
	params.BootstrapRoleCaps = append([]types.RoleCap{}, params.BootstrapRoleCaps...)
	change(&params)
	_, err = f.msgs.UpdateStakebookParams(f.ctx, &types.MsgUpdateStakebookParams{Authority: authority, ExpectedVersion: version, Params: params})
	return err
}

func TestUpdateStakebookParams(t *testing.T) {
	f := newFixture(t)
	gov, err := f.k.addressCodec.BytesToString(moduleAddress("gov"))
	require.NoError(t, err)
	longer := func(p *types.StakebookParamsV1) { p.ChannelUnbondDays = 21 }
	before := f.store()
	require.ErrorIs(t, f.updateParams(f.account(1, 0), 1, longer), types.ErrInvalidAuthority)
	require.ErrorIs(t, f.updateParams("", 1, longer), types.ErrInvalidAuthority)
	require.ErrorIs(t, f.updateParams(gov, 2, longer), types.ErrParamsVersionMismatch)
	require.ErrorIs(t, f.updateParams(gov, 1, func(p *types.StakebookParamsV1) { p.ChannelStakeMultiple = 0 }), types.ErrInvalidParams)
	require.ErrorIs(t, f.updateParams(gov, 1, func(p *types.StakebookParamsV1) { p.BootstrapRoleCaps[0].Cap = shared.Amount{} }), types.ErrInvalidParams)
	require.ErrorIs(t, f.updateParams(gov, 1, func(p *types.StakebookParamsV1) { p.FeeInQuotaBps = 599 }), types.ErrNotImplemented,
		"a lower rate cannot be checked yet")
	require.Equal(t, before, f.store())

	require.NoError(t, f.updateParams(gov, 1, longer))
	meta, err := f.k.ParamsMeta.Get(f.ctx)
	require.NoError(t, err)
	require.Equal(t, types.StakebookParamsMetaState{ParamsVersion: 2, UpdatedHeight: 7}, meta)
	require.ErrorIs(t, f.updateParams(gov, 1, longer), types.ErrParamsVersionMismatch)
	require.NoError(t, f.updateParams(gov, 2, func(p *types.StakebookParamsV1) { p.FeeInQuotaBps = 700 }))
}

func TestFeeRatesCoverTheirParts(t *testing.T) {
	host := newFixture(t).host
	hub := &hubWithFees{fakeHost: host, gateway: 100, validator: 150}
	f := newFixtureWithHub(t, host, hub)
	require.NoError(t, f.k.InitGenesis(f.ctx, *types.DefaultGenesis()))
	gov, err := f.k.addressCodec.BytesToString(moduleAddress("gov"))
	require.NoError(t, err)
	require.ErrorIs(t, f.updateParams(gov, 1, func(p *types.StakebookParamsV1) { p.FeeInQuotaBps = 249 }), types.ErrInvalidParams)
	require.NoError(t, f.updateParams(gov, 1, func(p *types.StakebookParamsV1) { p.FeeInQuotaBps = 250 }))
}

// TestQuotaFollowsTheMultipleWithinTheDay lowers the quota below what the day
// already used.
func TestQuotaFollowsTheMultipleWithinTheDay(t *testing.T) {
	f, owner, first, _ := quotaFixture(t)
	gov, err := f.k.addressCodec.BytesToString(moduleAddress("gov"))
	require.NoError(t, err)
	_, reserved := f.reserve(first, testDay, 90)
	require.Equal(t, uint64(90), reserved)
	require.NoError(t, f.updateParams(gov, 1, func(p *types.StakebookParamsV1) { p.ChannelStakeMultiple = 30 }))
	_, reserved = f.reserve(first, testDay, 90)
	require.Zero(t, reserved)
	require.NoError(t, f.k.SettleQuota(f.ctx, owner, testDay, 90, 90))
	f.requireRoundTrip()
}
