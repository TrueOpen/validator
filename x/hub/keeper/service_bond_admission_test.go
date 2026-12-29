package keeper_test

import (
	"bytes"
	"errors"
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/hub/keeper"
	"github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// The ServiceBond query reports the bond, the rest of it and the floors that dispatch
// admission reads, for the operator's own bond and for the funds behind it.
func TestServiceBondQueryReportsWhatDispatchAdmissionCounts(t *testing.T) {
	const (
		million = uint64(1_000_000)
		floor   = 3 * million
		later   = uint64(1 << 40) // an epoch the test does not reach
	)
	for _, tc := range []struct {
		name                 string
		own, inForce, epoch  uint64 // the row; inForce counts before epoch
		held, usable         uint64
		reserved             uint64
		floor, joined        uint64
		effective, available uint64
		wantFloor            uint64
	}{
		{name: "own bond at the floor", own: floor, floor: floor, effective: floor, available: floor, wantFloor: floor},
		{name: "own bond under the floor", own: floor - 1, floor: floor, effective: floor - 1, available: floor - 1, wantFloor: floor},
		{name: "funds make up the floor", own: 2 * million, held: million, usable: million, floor: floor, effective: floor, available: floor, wantFloor: floor},
		{name: "funds one unit short", own: 2 * million, held: million - 1, usable: million - 1, floor: floor, effective: floor - 1, available: floor - 1, wantFloor: floor},
		{name: "funds that back no new work", own: 2 * million, held: million, floor: floor, effective: 2 * million, available: 2 * million, wantFloor: floor},
		{name: "funds only", held: floor, usable: floor, floor: floor, effective: floor, available: floor, wantFloor: floor},
		{name: "liability leaves the minimum stake", own: 2 * million, held: million, usable: million, reserved: 2 * million, floor: floor, effective: floor, available: million, wantFloor: floor},
		{name: "liability leaves less", own: 2 * million, held: million, usable: million, reserved: 2*million + 1, floor: floor, effective: floor, available: million - 1, wantFloor: floor},
		{name: "liability above the bond", own: floor, reserved: 4 * million, floor: floor, effective: floor, wantFloor: floor},
		{name: "joined under a lower floor", own: 2 * million, floor: floor, joined: 2 * million, effective: 2 * million, available: 2 * million, wantFloor: 2 * million},
		{name: "joined with funds under a lower floor", own: million, held: million, usable: million, floor: floor, joined: 2 * million, effective: 2 * million, available: 2 * million, wantFloor: 2 * million},
		{name: "joined under a higher floor", own: 4 * million, floor: floor, joined: 4 * million, effective: 4 * million, available: 4 * million, wantFloor: floor},
		{name: "a deposit not yet in force", own: 4 * million, inForce: 2 * million, epoch: later, floor: floor, effective: 2 * million, available: 2 * million, wantFloor: floor},
		{name: "funds beside a deposit not yet in force", own: 4 * million, inForce: 2 * million, epoch: later, held: million, usable: million, floor: floor, effective: floor, available: floor, wantFloor: floor},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, funds := econFixture(t)
			node := sdk.AccAddress(bytes.Repeat([]byte{0x41}, 20))
			operator := node.String()
			funds.funds[operator], funds.usable[operator] = tc.held, tc.usable
			setFloor := func(floor uint64) {
				params, err := f.keeper.Params.Get(f.ctx)
				require.NoError(t, err)
				params.Service.WorkerBondFloorByTier = []types.WorkerBondFloorV1{{ResourceTier: 1, MinBond: shared.NewAmount(floor)}}
				require.NoError(t, params.Validate())
				require.NoError(t, f.keeper.Params.Set(f.ctx, params))
			}
			if tc.joined != 0 {
				setFloor(tc.joined)
			} else {
				setFloor(tc.floor)
			}
			require.NoError(t, f.keeper.WriteServiceBondValue(f.ctx, types.NewServiceBondKey(operator), types.ServiceBondState{
				OperatorAddress: operator, Status: types.ServiceBondStatusActive, BondVersion: 1,
				ActiveBond: tc.own, EffectiveActiveBond: tc.inForce, EffectiveBondEpoch: tc.epoch, ReservedLiability: tc.reserved,
			}))
			setFloor(tc.floor)

			answer, err := keeper.NewQueryServerImpl(f.keeper).ServiceBond(f.ctx, &types.QueryServiceBondRequest{OperatorAddress: operator})
			require.NoError(t, err)
			require.Equal(t, tc.own, answer.Bond.ActiveBond, "the row is reported as stored")
			ends := uint64(0)
			if tc.usable != 0 {
				ends = econBootstrapEnd
			}
			require.Equal(t, &types.ServiceBondAdmissionV1{
				EffectiveBond: shared.NewAmount(tc.effective), AvailableBond: shared.NewAmount(tc.available),
				BondFloorByTier: []types.WorkerBondFloorV1{{ResourceTier: 1, MinBond: shared.NewAmount(tc.wantFloor)}},
				BootstrapBond:   shared.NewAmount(tc.usable), BootstrapExpiryTime: ends,
			}, answer.Admission)

			ctx := sdk.UnwrapSDKContext(f.ctx)
			for _, value := range []uint64{1, million, 1 << 50} {
				bond, found := f.keeper.GetServiceBond(ctx, node, value, false)
				require.True(t, found)
				require.Equal(t, bond.EffectiveActiveBond, tc.effective)
				require.Equal(t, bond.AvailableBond, tc.available)
				require.Equal(t, bond.BondFloorFor(f.keeper.GetHubParams(ctx).WorkerQuota, 1), tc.wantFloor)
			}
		})
	}
}

// The row is answered without the admission amounts when these cannot be read.
func TestServiceBondQueryAnswersTheRowWithoutAdmission(t *testing.T) {
	f, funds := econFixture(t)
	operator := sdk.AccAddress(bytes.Repeat([]byte{0x41}, 20)).String()
	require.NoError(t, f.keeper.WriteServiceBondValue(f.ctx, types.NewServiceBondKey(operator), types.ServiceBondState{
		OperatorAddress: operator, Status: types.ServiceBondStatusActive, BondVersion: 1, ActiveBond: 7,
	}))
	funds.endErr = errors.New("unavailable")
	answer, err := keeper.NewQueryServerImpl(f.keeper).ServiceBond(f.ctx, &types.QueryServiceBondRequest{OperatorAddress: operator})
	require.NoError(t, err)
	require.Equal(t, uint64(7), answer.Bond.ActiveBond)
	require.Nil(t, answer.Admission)
}

// The credit of a chain that waives the bond counts like a bond, and is not reported
// as bootstrap funds, which run out.
func TestServiceBondQueryCountsTheWaivedBond(t *testing.T) {
	f, funds := econFixture(t)
	operator := sdk.AccAddress(bytes.Repeat([]byte{0x41}, 20)).String()
	params, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	params.NoBond = &types.NoBondParamsV1{WaivedBond: shared.NewAmount(500)}
	require.NoError(t, f.keeper.Params.Set(f.ctx, params))
	for _, tc := range []struct{ own, lent, reserved, effective, available uint64 }{
		{effective: 500, available: 500},
		{reserved: 200, effective: 500, available: 300},
		{own: 40, effective: 540, available: 540},
		{own: 40, lent: 7, reserved: 47, effective: 547, available: 500},
	} {
		funds.funds[operator], funds.usable[operator] = tc.lent, tc.lent
		require.NoError(t, f.keeper.WriteServiceBondValue(f.ctx, types.NewServiceBondKey(operator), types.ServiceBondState{
			OperatorAddress: operator, Status: types.ServiceBondStatusActive, BondVersion: 1, ActiveBond: tc.own, ReservedLiability: tc.reserved,
		}))
		answer, err := keeper.NewQueryServerImpl(f.keeper).ServiceBond(f.ctx, &types.QueryServiceBondRequest{OperatorAddress: operator})
		require.NoError(t, err)
		require.Equal(t, tc.own, answer.Bond.ActiveBond)
		require.NotNil(t, answer.Admission)
		require.Equal(t, shared.NewAmount(tc.effective), answer.Admission.EffectiveBond)
		require.Equal(t, shared.NewAmount(tc.available), answer.Admission.AvailableBond)
		require.Equal(t, shared.NewAmount(tc.lent), answer.Admission.BootstrapBond)
	}
}
