package keeper_test

import (
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	hubkeeper "github.com/TrueOpen/node/x/hub/keeper"
	"github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

const failingStep = "parameter_bucket_activations"

// breakBucketStep makes the parameter bucket step fail in every block.
func breakBucketStep(t *testing.T, f *fixture) {
	t.Helper()
	kind := shared.BucketKind_BUCKET_KIND_TIMEOUT
	require.NoError(t, f.keeper.ParameterBucketPendingPointer.Set(f.ctx, types.NewParameterBucketPointerKey(kind, "bad"), types.ParameterBucketPendingPointerState{
		BucketKind: kind, BucketKey: "bad", PendingVersion: 99, PendingContentHash: make([]byte, 32), EffectiveHeight: 2,
	}))
	require.NoError(t, f.keeper.ParameterBucketEffectiveIndex.Set(f.ctx, types.NewParameterBucketEffectiveIndexKey(2, kind, "bad", 2)))
}

func haltFixture(t *testing.T, limit uint64) *fixture {
	t.Helper()
	f, _ := econFixture(t)
	params, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	params.MaxEndBlockStepFailureSeconds = limit
	require.NoError(t, params.Validate())
	require.NoError(t, f.keeper.Params.Set(f.ctx, params))
	return f
}

// endBlock runs the block at height and returns the warnings of the step.
func (f *fixture) endBlock(height int64, seconds uint64) (warnings int, err error) {
	f.at(height, seconds)
	ctx := sdk.UnwrapSDKContext(f.ctx).WithEventManager(sdk.NewEventManager())
	err = f.keeper.EndBlocker(ctx)
	for _, event := range ctx.EventManager().Events() {
		if event.Type == hubkeeper.EventTypeHubEndBlockStepHaltWarning {
			warnings++
		}
	}
	return warnings, err
}

func TestStepFailureHaltsAfterTheConfiguredTime(t *testing.T) {
	const limit = types.MinEndBlockStepFailureSeconds
	f := haltFixture(t, limit)
	breakBucketStep(t, f)
	// One block in six seconds: far more than 100 failing blocks, no halt.
	height, now, warnings := int64(2), econStart+6, 0
	for ; now < econStart+6+limit; height, now = height+1, now+6 {
		seen, err := f.endBlock(height, now)
		require.NoError(t, err, "height %d", height)
		if seen != 0 {
			require.Equal(t, econStart+6+limit/2, now, "the warning comes at half of the time")
		}
		warnings += seen
	}
	require.Equal(t, 1, warnings)
	failures, err := f.keeper.GetEndBlockStepConsecutiveFailures(f.ctx, failingStep)
	require.NoError(t, err)
	require.Greater(t, failures, hubkeeper.MaxConsecutiveHubEndBlockStepFailures)
	_, err = f.endBlock(height, now)
	require.ErrorContains(t, err, "has been failing for 3600 seconds")
}

func TestStopOfTheNetworkDoesNotUseUpTheLimit(t *testing.T) {
	f := haltFixture(t, types.MinEndBlockStepFailureSeconds)
	breakBucketStep(t, f)
	_, err := f.endBlock(2, econStart+1)
	require.NoError(t, err)
	_, err = f.endBlock(3, econStart+1+7*types.SecondsPerDay)
	require.NoError(t, err)
	row, err := f.keeper.EndBlockStepFailingTime.Get(f.ctx, failingStep)
	require.NoError(t, err)
	require.Equal(t, uint64(60), row.K1())

	// One good block starts the count again.
	require.NoError(t, f.keeper.ParameterBucketEffectiveIndex.Clear(f.ctx, nil))
	_, err = f.endBlock(4, econStart+2+7*types.SecondsPerDay)
	require.NoError(t, err)
	has, err := f.keeper.EndBlockStepFailingTime.Has(f.ctx, failingStep)
	require.NoError(t, err)
	require.False(t, has)
}

func TestUnsetLimitKeepsTheBlockCount(t *testing.T) {
	f := haltFixture(t, 0)
	breakBucketStep(t, f)
	for i := uint64(1); i < hubkeeper.MaxConsecutiveHubEndBlockStepFailures; i++ {
		_, err := f.endBlock(int64(1+i), econStart+i)
		require.NoError(t, err)
	}
	has, err := f.keeper.EndBlockStepFailingTime.Has(f.ctx, failingStep)
	require.NoError(t, err)
	require.False(t, has, "nothing new is written")
	_, err = f.endBlock(int64(1+hubkeeper.MaxConsecutiveHubEndBlockStepFailures), econStart+1000)
	require.ErrorContains(t, err, "failed for 100 consecutive blocks")
}
