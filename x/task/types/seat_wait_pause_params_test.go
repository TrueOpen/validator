package types

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSeatWaitPauseParam(t *testing.T) {
	base := DefaultTaskParams().WithV1Recommended(2)
	require.Zero(t, base.Verification.PauseAfterSeatWaitBlocks)
	require.Nil(t, seatWaitPauseCanonicalFields(base.Verification))
	before, err := TaskParamsHashV1("wait", 1, base)
	require.NoError(t, err)
	window := base.Verification.ReferenceWindowBlocks
	seen := map[string]bool{string(before): true}
	for value, ok := range map[uint64]bool{0: true, 1: false, 2: true, window - 1: true, window: false} {
		p := base
		p.Verification.PauseAfterSeatWaitBlocks = value
		if !ok {
			require.ErrorContains(t, p.Validate(), "pause_after_seat_wait_blocks", value)
			continue
		}
		require.NoError(t, p.Validate(), value)
		hash, err := TaskParamsHashV1("wait", 1, p)
		require.NoError(t, err)
		require.Equal(t, value == 0, seen[string(hash)], value)
		seen[string(hash)] = true
	}
	old := DefaultTaskParamsV2()
	old.Verification.PauseAfterSeatWaitBlocks = 2
	require.Error(t, old.Validate())
}
