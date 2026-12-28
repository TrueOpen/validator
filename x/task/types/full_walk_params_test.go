package types

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFullWalkHeightIsHashedAndRefused(t *testing.T) {
	params := DefaultTaskParamsV2()
	before := canonicalDispatchParamsFields(params.Dispatch)
	require.NoError(t, validateDispatchParams(params.Dispatch, params.Session))
	params.Dispatch.FullWalkHeight = 7
	require.Len(t, canonicalDispatchParamsFields(params.Dispatch), len(before)+1)
	require.ErrorContains(t, validateDispatchParams(params.Dispatch, params.Session), "full_walk_height is not supported")
}
