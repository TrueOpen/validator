package keeper

import (
	"context"
	"slices"
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// From fee rule 5 on a panel takes a reference Verifier only with a bond of its
// own, both at the draw and as a substitute. Tasks before it are drawn as they were.
func TestReferenceVerifierNeedsItsOwnBond(t *testing.T) {
	verifier := hubtypes.ServiceRoleLockV1_SERVICE_ROLE_LOCK_V1_VERIFIER
	bonded, bootstrapOnly, noRow, leaving := c3Addr(0xa1), c3Addr(0xa2), c3Addr(0xa3), c3Addr(0xa4)
	for _, tc := range []struct {
		rule uint64
		want []string
	}{
		{types.TaskFeeRuleVersionV3, []string{bonded, bootstrapOnly, noRow, leaving}},
		{types.TaskFeeRuleVersionV5, []string{bonded}},
	} {
		f := newV1C3Fixture(t)
		for _, operator := range []string{bonded, bootstrapOnly, noRow, leaving} {
			if operator != noRow {
				f.addRow(operator, verifier, 1_000)
			}
			f.addReference(t, operator)
		}
		f.c3.bootstrap = map[string]uint64{bootstrapOnly: 1_000}
		row := f.c3.rows[leaving]
		row.Status = hubtypes.ServiceBondStatus_SERVICE_BOND_STATUS_UNBONDING
		f.c3.rows[leaving] = row

		params := f.v1Params
		if tc.rule == types.TaskFeeRuleVersionV5 {
			params = params.WithFeeRuleV5()
		}
		require.NoError(t, f.keeper.Params.Set(f.ctx, params))
		require.NoError(t, f.keeper.TaskCore.Set(f.ctx, f.taskKey, types.TaskCoreState{TaskId: f.taskID, ModelId: f.modelID, ProfileVersion: 1}))
		hub, err := f.keeper.v1C3Hub()
		require.NoError(t, err)
		panel := types.V1PanelAssignmentState{TaskId: f.taskID, ModelId: f.modelID, Worker: f.worker, RequiredEnvClassId: c3Env}
		var pool v1Pool
		require.NoError(t, f.keeper.v1ReferenceCandidates(f.ctx, hub, panel, params, &pool))
		require.ElementsMatch(t, tc.want, pool.refsIdle, "fee rule %d", tc.rule)

		var substitutes []string
		for _, operator := range []string{bonded, bootstrapOnly, noRow, leaving} {
			eligible, err := f.keeper.v1SubstituteEligible(f.ctx, panel, operator, true)
			require.NoError(t, err)
			if eligible {
				substitutes = append(substitutes, operator)
			}
		}
		require.ElementsMatch(t, tc.want, substitutes, "fee rule %d", tc.rule)
	}
}

// tieredHubStub gives profile version v of every model the resource tier tiers[v-1].
type tieredHubStub struct {
	c3HubStub
	tiers []uint32
}

func (s tieredHubStub) GetProfileState(_ sdk.Context, modelID []byte, version uint32) (hubtypes.ProfileStateSnapshot, bool) {
	if version == 0 || int(version) > len(s.tiers) {
		return hubtypes.ProfileStateSnapshot{}, false
	}
	return hubtypes.ProfileStateSnapshot{ModelID: modelID, ProfileVersion: version, ResourceTier: s.tiers[version-1]}, true
}

func (s tieredHubStub) V1LatestProfileVersion(context.Context, []byte) (uint32, error) {
	return uint32(len(s.tiers)), nil
}

// The bond of a reference Verifier's own must reach the floor of the tier the task runs
// on, or the lower one it joined under.
func TestReferenceVerifierBondReachesTheFloorOfTheTier(t *testing.T) {
	below, exact, withBootstrap, joined := c3Addr(0xa1), c3Addr(0xa2), c3Addr(0xa3), c3Addr(0xa4)
	operators := []string{below, exact, withBootstrap, joined}
	f := newV1C3Fixture(t)
	for operator, bond := range map[string]uint64{below: 299, exact: 300, withBootstrap: 300, joined: 250} {
		f.addRow(operator, hubtypes.ServiceRoleLockV1_SERVICE_ROLE_LOCK_V1_VERIFIER, bond)
		f.addReference(t, operator)
	}
	f.c3.bootstrap = map[string]uint64{withBootstrap: 1}
	row := f.c3.rows[joined]
	row.BondFloorSnapshots = []hubtypes.BondFloorSnapshotV1{{ResourceTier: 4, MinBond: shared.NewAmount(250), SnapshotHeight: 1}}
	f.c3.rows[joined] = row
	f.c3.params.Service.WorkerBondFloorByTier = []hubtypes.WorkerBondFloorV1{
		{ResourceTier: 1, MinBond: shared.NewAmount(120)}, {ResourceTier: 4, MinBond: shared.NewAmount(300)},
	}
	f.keeper.hubKeeper = tieredHubStub{c3HubStub: f.keeper.hubKeeper.(c3HubStub), tiers: []uint32{4, 1}}
	hub, err := f.keeper.v1C3Hub()
	require.NoError(t, err)
	panel := types.V1PanelAssignmentState{TaskId: f.taskID, ModelId: f.modelID, Worker: f.worker, RequiredEnvClassId: c3Env}
	each := uint64(f.v1Params.Verification.DefaultVerifierMaxConcurrent)
	for _, tc := range []struct {
		rule    uint64
		profile uint32
		want    []string
	}{
		{types.TaskFeeRuleVersionV3, 1, operators},
		{types.TaskFeeRuleVersionV5, 1, []string{exact, joined}},
		{types.TaskFeeRuleVersionV5, 2, operators},
	} {
		params := f.v1Params
		if tc.rule == types.TaskFeeRuleVersionV5 {
			params = params.WithFeeRuleV5()
		}
		require.NoError(t, f.keeper.Params.Set(f.ctx, params))
		require.NoError(t, f.keeper.TaskCore.Set(f.ctx, f.taskKey, types.TaskCoreState{TaskId: f.taskID, ModelId: f.modelID, ProfileVersion: tc.profile}))
		var pool v1Pool
		require.NoError(t, f.keeper.v1ReferenceCandidates(f.ctx, hub, panel, params, &pool))
		require.ElementsMatch(t, tc.want, pool.refsIdle, "fee rule %d profile %d", tc.rule, tc.profile)
		require.Equal(t, each*uint64(len(tc.want)), pool.refCapacity)
		for _, operator := range operators {
			eligible, err := f.keeper.v1SubstituteEligible(f.ctx, panel, operator, true)
			require.NoError(t, err)
			require.Equal(t, slices.Contains(tc.want, operator), eligible, "fee rule %d profile %d", tc.rule, tc.profile)
		}
	}

	// The pause line goes by the latest profile.
	for _, tc := range []struct {
		tiers []uint32
		count uint64
	}{{[]uint32{4, 1}, 4}, {[]uint32{1, 4}, 2}} {
		f.keeper.hubKeeper = tieredHubStub{c3HubStub: hub.(tieredHubStub).c3HubStub, tiers: tc.tiers}
		_, capacity, err := f.keeper.v1PauseLine(f.ctx, f.modelID, c3Env, f.v1Params.WithFeeRuleV5())
		require.NoError(t, err)
		require.Equal(t, each*tc.count, capacity)
	}
}
