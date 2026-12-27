package types

import (
	"math"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFullWalkHeightIsHashedAndBounded(t *testing.T) {
	params := DefaultTaskParamsV2()
	before := canonicalDispatchParamsFields(params.Dispatch)
	require.NoError(t, validateDispatchParams(params.Dispatch, params.Session))
	params.Dispatch.FullWalkHeight = 7
	require.Len(t, canonicalDispatchParamsFields(params.Dispatch), len(before)+1)
	require.NoError(t, validateDispatchParams(params.Dispatch, params.Session))
	params.Dispatch.FullWalkHeight = math.MaxUint64
	require.ErrorContains(t, validateDispatchParams(params.Dispatch, params.Session), "full_walk_height is not a block height")
}
