package app

import (
	"testing"

	"github.com/stretchr/testify/require"

	tasktypes "github.com/TrueOpen/node/x/task/types"
)

// A task waits at most verification.reference_window_blocks for free seats. The number of
// waiting tasks that stops new orders goes with that window: at the blocks one order of
// the slowest model takes, a queue as long as the floor is worked off within it.
func TestTheLastTaskOfAFullBacklogIsCheckedWithinTheWaitForSeats(t *testing.T) {
	params := MainnetTaskParams(tasktypes.DefaultTaskParams()).WithTimeoutFaultsRecorded()
	require.NoError(t, params.Validate())
	require.NoError(t, checkMainnetTaskParams(params))
	verification := params.Verification
	require.Equal(t, proposedBacklogPauseFloor, verification.MinRefBacklogPauseFloor)
	require.Equal(t, mainnetReferenceWindowBlocks, verification.ReferenceWindowBlocks)
	require.LessOrEqual(t, uint64(verification.MinRefBacklogPauseFloor)*proposedSlowestBlocksPerOrder, verification.ReferenceWindowBlocks,
		"the floor, the window and the time of the slowest model go together")
	// With the earlier window of 2,400 blocks the same floor would not hold.
	require.Greater(t, uint64(verification.MinRefBacklogPauseFloor)*proposedSlowestBlocksPerOrder, uint64(2_400))
}
