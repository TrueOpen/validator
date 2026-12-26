package keeper

import (
	"testing"

	"github.com/stretchr/testify/require"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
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
