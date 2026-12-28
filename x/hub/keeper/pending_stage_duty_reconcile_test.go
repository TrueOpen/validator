package keeper_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	internaltypes "github.com/TrueOpen/node/x/hub/internal/types"
	"github.com/TrueOpen/node/x/hub/types"
)

// initStageDutyFixture is a Hub at default genesis.
func initStageDutyFixture(t *testing.T) *fixture {
	t.Helper()
	f := initFixture(t)
	require.NoError(t, f.keeper.InitGenesis(f.ctx, *types.DefaultGenesis()))
	return f
}

func TestReconcilePendingStageDutyCounts(t *testing.T) {
	for _, testCase := range []struct {
		name string
		// count is the stored pending stage duty count of the registered
		// operator; holds is what Task holds for it.
		count, holds uint32
		// terminal ends the operator's bond before the recount.
		terminal bool
		// unregistered drops the operator's identity row before the recount.
		unregistered bool
		// noSlot drops the candidate slot that registration retains, so a
		// terminal identity without duties can be deleted.
		noSlot bool
		// stranger adds holds for an operator that never registered.
		stranger    bool
		wantCount   uint32
		wantChanged bool
		wantRetired bool
		wantRevoked bool
		wantSkipped string
	}{
		{name: "matching count is kept", count: 2, holds: 2, wantCount: 2},
		{name: "leaked count drops to the holds", count: 3, holds: 1, wantCount: 1, wantChanged: true},
		{name: "missing count rises to the holds", count: 0, holds: 2, wantCount: 2, wantChanged: true},
		{name: "count without holds is cleared", count: 2, wantCount: 0, wantChanged: true},
		{name: "terminal identity retires with its last duty", count: 1, terminal: true, noSlot: true, wantChanged: true, wantRetired: true},
		{name: "terminal identity with a retained slot is revoked", count: 1, terminal: true, wantChanged: true, wantRevoked: true},
		{name: "terminal identity with holds is revoked", count: 2, holds: 1, terminal: true, noSlot: true, wantCount: 1, wantChanged: true, wantRevoked: true},
		{name: "holds behind a terminal bond without identity are accepted", holds: 1, terminal: true, unregistered: true, wantRetired: true},
		{name: "holds behind a live bond without identity are reported", holds: 1, unregistered: true, wantSkipped: "pending stage duty owner"},
		{name: "holds of an unknown operator are reported", stranger: true, wantSkipped: "pending stage duty owner"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			f := initStageDutyFixture(t)
			identity := hubIdentity(t, 61)
			registerCortexNodeIdentityForTest(t, f, identity.Address, identity, 2*testServiceBondMinInitial, 1, 0)
			node, err := f.keeper.GetCortexNodeState(f.ctx, identity.Address)
			require.NoError(t, err)
			node.PendingStageDutyCount = testCase.count
			require.NoError(t, f.keeper.StoreCortexNode(f.ctx, identity.Address, node))
			if testCase.terminal {
				bond, err := f.keeper.GetServiceBondState(f.ctx, identity.Address)
				require.NoError(t, err)
				bond.Status = types.ServiceBondStatusExited
				require.NoError(t, f.keeper.WriteServiceBondValue(f.ctx, types.NewServiceBondKey(identity.Address), bond))
			}
			if testCase.noSlot {
				require.NoError(t, f.keeper.OperatorCandidateSlot.Remove(f.ctx, identity.Address))
			}
			if testCase.unregistered {
				require.NoError(t, f.keeper.CortexNode.Remove(f.ctx, identity.Address))
			}
			holds := map[string]uint32{identity.Address: testCase.holds}
			if testCase.stranger {
				holds[hubIdentity(t, 62).Address] = 1
			}

			changed, skipped, err := f.keeper.ReconcilePendingStageDutyCounts(f.ctx, types.StageDutyHolds{Counted: holds})
			require.NoError(t, err)
			if testCase.wantSkipped != "" {
				require.Len(t, skipped, 1)
				require.ErrorIs(t, skipped[0].Cause, types.ErrInvariantBroken)
				require.ErrorContains(t, skipped[0].Cause, testCase.wantSkipped)
				return
			}
			require.Empty(t, skipped)
			if testCase.wantChanged {
				require.Equal(t, []string{identity.Address}, changed)
			} else {
				require.Empty(t, changed)
			}
			has, err := f.keeper.CortexNode.Has(f.ctx, identity.Address)
			require.NoError(t, err)
			require.Equal(t, !testCase.wantRetired, has)
			if has {
				node, err := f.keeper.GetCortexNodeState(f.ctx, identity.Address)
				require.NoError(t, err)
				require.Equal(t, testCase.wantCount, node.PendingStageDutyCount)
				require.Equal(t, testCase.wantRevoked, node.ServiceKeyStatus == types.ServiceKeyStatusRevoked)
			}

			// A second recount over the same holds changes nothing.
			again, _, err := f.keeper.ReconcilePendingStageDutyCounts(f.ctx, types.StageDutyHolds{Counted: holds})
			require.NoError(t, err)
			require.Empty(t, again)
		})
	}
}

// An identity that cannot be settled stays as it is; the others are settled.
func TestReconcilePendingStageDutyCountsPassesOverUnusableRecords(t *testing.T) {
	f := initStageDutyFixture(t)
	good, noBond, unreadable := hubIdentity(t, 61), hubIdentity(t, 62), hubIdentity(t, 63)
	for _, identity := range []hubTestIdentity{good, noBond, unreadable} {
		registerCortexNodeIdentityForTest(t, f, identity.Address, identity, 2*testServiceBondMinInitial, 1, 0)
		node, err := f.keeper.GetCortexNodeState(f.ctx, identity.Address)
		require.NoError(t, err)
		node.PendingStageDutyCount = 2
		require.NoError(t, f.keeper.StoreCortexNode(f.ctx, identity.Address, node))
	}
	require.NoError(t, f.keeper.ServiceBond.Remove(f.ctx, types.NewServiceBondKey(noBond.Address)))
	require.NoError(t, f.keeper.CortexNode.Set(f.ctx, unreadable.Address, internaltypes.CortexNodeStoreState{}))

	changed, skipped, err := f.keeper.ReconcilePendingStageDutyCounts(f.ctx, types.StageDutyHolds{Counted: map[string]uint32{unreadable.Address: 1}})
	require.NoError(t, err)
	require.Equal(t, []string{good.Address}, changed)
	var names []string
	for _, record := range skipped {
		require.Equal(t, types.CortexNodeRecords, record.Collection)
		require.Error(t, record.Cause)
		names = append(names, string(record.Key))
	}
	require.ElementsMatch(t, []string{noBond.Address, unreadable.Address}, names)
	node, err := f.keeper.GetCortexNodeState(f.ctx, noBond.Address)
	require.NoError(t, err)
	require.Equal(t, uint32(2), node.PendingStageDutyCount)
}
