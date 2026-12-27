package keeper_test

import (
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	dispatch "github.com/TrueOpen/wire/dispatch"

	"github.com/TrueOpen/node/x/hub/keeper"
	"github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

const builderRole = shared.ParticipantType_PARTICIPANT_TYPE_BUILDER

// rotatedBuilder replaces a Builder's service key, after revoking it at
// revokeAt when that is not zero. The fixture's epochs have 120 blocks.
func rotatedBuilder(t *testing.T, revokeAt int64) (*fixture, string) {
	t.Helper()
	f, operator, next := rotationFixture(t)
	if revokeAt != 0 {
		f.ctx = sdk.WrapSDKContext(sdk.UnwrapSDKContext(f.ctx).WithBlockHeight(revokeAt))
		_, err := keeper.NewMsgServerImpl(f.keeper).RevokeServiceKey(f.ctx, &types.MsgRevokeServiceKey{
			ParticipantType: builderRole, OperatorAddress: operator.Address, ExpectedCurrentServiceAuthorizationNonce: 1,
			ReasonCode: types.ServiceKeyRevocationReason_SERVICE_KEY_REVOCATION_REASON_COMPROMISED,
		})
		require.NoError(t, err)
		f.ctx = sdk.WrapSDKContext(sdk.UnwrapSDKContext(f.ctx).WithBlockHeight(revokeAt + 5))
	}
	requestBuilderRotation(t, f, operator, next)
	activateServiceRotationForTest(t, f, builderRole, operator.Address)
	return f, operator.Address
}

func previousRevoked(t *testing.T, f *fixture, operator string) bool {
	t.Helper()
	snapshot, err := f.keeper.GetDispatchServiceProofKey(f.ctx, builderRole, operator)
	require.NoError(t, err)
	require.Equal(t, uint64(1), snapshot.PreviousAuthorizationNonce)
	view, err := keeper.NewQueryServerImpl(f.keeper).CurrentServiceKey(f.ctx, &types.QueryCurrentServiceKeyRequest{ParticipantType: builderRole, OperatorAddress: operator})
	require.NoError(t, err)
	require.Equal(t, snapshot.PreviousRevoked, view.Binding.PreviousKeyRevoked, "the query answers what the chain uses")
	return snapshot.PreviousRevoked
}

func TestPreviousKeyEndingIsStoredQueriedAndExported(t *testing.T) {
	for name, tc := range map[string]struct {
		revokeAt int64
		want     bool
	}{
		"ordinary rotation": {0, false},
		"revoked at 100":    {100, true},
		"revoked at 120":    {120, true},
	} {
		t.Run(name, func(t *testing.T) {
			f, operator := rotatedBuilder(t, tc.revokeAt)
			require.Equal(t, tc.want, previousRevoked(t, f, operator))
			exported, err := f.keeper.ExportGenesis(f.ctx)
			require.NoError(t, err)
			require.Len(t, exported.Builders, 1)
			require.Equal(t, tc.want, exported.Builders[0].PreviousKeyRevoked)
			require.NoError(t, exported.Builders[0].Validate())

			imported := initFixture(t)
			imported.ctx = sdk.WrapSDKContext(sdk.UnwrapSDKContext(imported.ctx).WithBlockHeight(sdk.UnwrapSDKContext(f.ctx).BlockHeight()))
			require.NoError(t, imported.keeper.InitGenesis(imported.ctx, *exported))
			require.Equal(t, tc.want, previousRevoked(t, imported, operator))
		})
	}
}

// The field describes the latest previous key only.
func TestPreviousKeyEndingFollowsTheLatestReplacement(t *testing.T) {
	f, operator := rotatedBuilder(t, 100)
	require.True(t, previousRevoked(t, f, operator))
	interval, err := dispatch.ServiceKeyRotationInterval(shared.DispatchRotationWindowHardLimits())
	require.NoError(t, err)
	f.ctx = sdk.WrapSDKContext(sdk.UnwrapSDKContext(f.ctx).WithBlockHeight(sdk.UnwrapSDKContext(f.ctx).BlockHeight() + int64(interval)))
	next := hubIdentity(t, 210)
	proof := serviceKeyRotationProofBytes(sdk.UnwrapSDKContext(f.ctx).ChainID(), builderRole, sdk.MustAccAddressFromBech32(operator).Bytes(), next.PubKey, 2, 3)
	_, err = keeper.NewMsgServerImpl(f.keeper).RotateServiceKey(f.ctx, &types.MsgRotateServiceKey{
		ParticipantType: builderRole, OperatorAddress: operator, NewServicePubkey: next.PubKey,
		ExpectedCurrentServiceAuthorizationNonce: 2, NewServiceKeyProof: hubSign(t, next, proof),
	})
	require.NoError(t, err)
	activateServiceRotationForTest(t, f, builderRole, operator)
	snapshot, err := f.keeper.GetDispatchServiceProofKey(f.ctx, builderRole, operator)
	require.NoError(t, err)
	require.Equal(t, uint64(2), snapshot.PreviousAuthorizationNonce)
	require.False(t, snapshot.PreviousRevoked)
}

func TestPreviousKeyEndingNeedsAPreviousKey(t *testing.T) {
	f, operator, _ := rotationFixture(t)
	state, err := f.keeper.GetBuilderState(f.ctx, operator.Address)
	require.NoError(t, err)
	require.NoError(t, state.Validate())
	state.PreviousKeyRevoked = true
	require.ErrorContains(t, state.Validate(), "previous_key_revoked")
}

// Rows written before the field existed are filled by the plan.
func TestMigratePreviousKeyEnding(t *testing.T) {
	clear := func(t *testing.T, f *fixture, operator string) {
		state, err := f.keeper.GetBuilderState(f.ctx, operator)
		require.NoError(t, err)
		state.PreviousKeyRevoked = false
		require.NoError(t, f.keeper.StoreBuilder(f.ctx, operator, state))
	}
	for _, revokeAt := range []int64{0, 100, 120} {
		f, operator := rotatedBuilder(t, revokeAt)
		clear(t, f, operator)
		require.NoError(t, f.keeper.MigratePreviousKeyEnding(f.ctx))
		require.True(t, previousRevoked(t, f, operator), "a row without the field is recorded as revoked")
	}

	f, operator, _ := rotationFixture(t)
	require.NoError(t, f.keeper.MigratePreviousKeyEnding(f.ctx))
	state, err := f.keeper.GetBuilderState(f.ctx, operator.Address)
	require.NoError(t, err)
	require.False(t, state.PreviousKeyRevoked, "no previous key")
}

func TestMigratePreviousKeyEndingOfCortexNodes(t *testing.T) {
	for retired, want := range map[uint64]bool{120: false, 100: true} {
		f, _, next := rotationFixture(t)
		node := hubIdentity(t, 209)
		registerCortexNodeIdentityForTest(t, f, node.Address, node, 1_000_000, 10, 1)
		state, err := f.keeper.ReadCortexNodeStore(f.ctx, node.Address)
		require.NoError(t, err)
		state.ServiceAuthorizationNonce = 2
		state.XPreviousServicePubkey = &types.CortexNodeState_PreviousServicePubkey{PreviousServicePubkey: next.PubKey}
		state.XPreviousServiceAuthorizationNonce = &types.CortexNodeState_PreviousServiceAuthorizationNonce{PreviousServiceAuthorizationNonce: 1}
		state.XPreviousRetiredHeight = &types.CortexNodeState_PreviousRetiredHeight{PreviousRetiredHeight: retired}
		require.NoError(t, f.keeper.StoreCortexNode(f.ctx, node.Address, state))
		require.NoError(t, f.keeper.MigratePreviousKeyEnding(f.ctx))
		state, err = f.keeper.ReadCortexNodeStore(f.ctx, node.Address)
		require.NoError(t, err)
		require.Equal(t, want, state.PreviousKeyRevoked)
	}
}
