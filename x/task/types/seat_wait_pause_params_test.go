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
	for _, c := range []struct {
		pause, resume uint64
		ok            bool
	}{
		{0, 0, true}, {0, 1, false}, {1, 0, false}, {1, 1, false}, {2, 1, true}, {2, 2, false}, {10, 1, true}, {10, 9, true},
		{window - 1, window - 2, true}, {window, 1, false},
	} {
		p := base
		p.Verification.PauseAfterSeatWaitBlocks, p.Verification.ResumeAtSeatWaitBlocks = c.pause, c.resume
		if !c.ok {
			require.ErrorContains(t, p.Validate(), "seat_wait_blocks", c)
			continue
		}
		require.NoError(t, p.Validate(), c)
		hash, err := TaskParamsHashV1("wait", 1, p)
		require.NoError(t, err)
		require.Equal(t, c.pause == 0, seen[string(hash)], c)
		seen[string(hash)] = true
	}
	old := DefaultTaskParamsV2()
	old.Verification.PauseAfterSeatWaitBlocks, old.Verification.ResumeAtSeatWaitBlocks = 2, 1
	require.Error(t, old.Validate())
}
