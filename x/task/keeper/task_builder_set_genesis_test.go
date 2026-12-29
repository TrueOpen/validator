package keeper_test

import (
	"context"
	"testing"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/gogoproto/proto"
	"github.com/stretchr/testify/require"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
)

// removedSetHub is a hub without the Builder set.
type removedSetHub struct{ stubHubKeeper }

func (removedSetHub) GetBuilderSetByID(sdk.Context, string) (hubtypes.BuilderSetState, error) {
	return hubtypes.BuilderSetState{}, collections.ErrNotFound
}

func (removedSetHub) HasBuilderSetTaskRef(context.Context, []byte, string) (bool, error) {
	return false, collections.ErrNotFound
}

// A task that holds its Builder set needs the hub to have it at import. One that
// has released it does not.
func TestGenesisRoundTripOfAReleasedBuilderSet(t *testing.T) {
	f := initFixtureWithHub(t, removedSetHub{})
	input := anchorOnlyPendingGenesisV1(t, genesisChainID(f))
	require.Len(t, input.TaskBuilderSelections, 1)
	require.ErrorContains(t, f.keeper.InitGenesis(f.ctx, *input), "missing or conflicting Hub BuilderSet")

	f = initFixtureWithHub(t, removedSetHub{})
	input.TaskBuilderSelections[0].BuilderSetRefReleased = true
	require.NoError(t, f.keeper.InitGenesis(f.ctx, *input))
	exported, err := f.keeper.ExportGenesis(f.ctx)
	require.NoError(t, err)
	require.True(t, proto.Equal(input, exported))
	restarted := initFixtureWithHub(t, removedSetHub{})
	require.NoError(t, restarted.keeper.InitGenesis(restarted.ctx, *exported))
	again, err := restarted.keeper.ExportGenesis(restarted.ctx)
	require.NoError(t, err)
	require.True(t, proto.Equal(exported, again))
}
