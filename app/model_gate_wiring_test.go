package app

import (
	"testing"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/stretchr/testify/require"

	emissiontypes "github.com/TrueOpen/node/x/emission/types"
)

// TestModelGateRunsInTheApplication starts a chain with a whitelisted model and a
// waiting change, and runs blocks across midnight. No step of the gate may fail
// with the real hub keeper.
func TestModelGateRunsInTheApplication(t *testing.T) {
	app := newTestApp(t)
	state, valHash := nativeTokenGenesis(t, app)
	require.NoError(t, initChain(app, state))
	block := func(at time.Time) {
		height := app.LastBlockHeight() + 1
		response, err := app.FinalizeBlock(&abci.RequestFinalizeBlock{Height: height, Time: at, Hash: testFinalizeBlockHash(height), NextValidatorsHash: valHash})
		require.NoError(t, err)
		for _, event := range response.Events {
			require.NotEqual(t, emissiontypes.EventTypeModelGateFailed, event.Type)
		}
		_, err = app.Commit()
		require.NoError(t, err)
	}
	waiting := func() int {
		gs, err := app.EmissionKeeper.ExportGenesis(app.NewContext(true))
		require.NoError(t, err)
		return len(gs.PendingWhitelist)
	}
	midnight := time.Unix(20_601*86_400, 0).UTC()
	block(midnight.Add(-time.Second))
	require.Equal(t, 1, waiting())
	block(midnight)
	require.Zero(t, waiting())
}
