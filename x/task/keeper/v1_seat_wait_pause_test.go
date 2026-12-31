package keeper

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/task/types"
)

// seatWaitFixture has two tasks waiting for seats, the first since height 101 and the
// second since 108, a pause after limit blocks of waiting and a start again at half of it.
func seatWaitFixture(t *testing.T, limit uint64) (f *rcFixture, block func(height uint64), free func()) {
	t.Helper()
	f = &rcFixture{v1C3Fixture: newV1C3Fixture(t)}
	params := f.v1Params
	params.Verification.PauseAfterSeatWaitBlocks, params.Verification.ResumeAtSeatWaitBlocks = limit, limit/2
	params.Verification.MinRefBacklogPauseFloor = 1_000
	require.NoError(t, f.keeper.Params.Set(f.ctx, params))
	f.v1Params = params
	f.references(t, 3)
	f.origin = f.taskID
	f.take(t, 1, c3Addr(0xe1))
	f.dispatch(t, 5)
	sampled := []uint64{101, 108}
	for i := range sampled {
		f.cloneOrder(t, rcOrderID(i))
	}
	for i, id := range f.orders {
		f.on(id, func() {
			meta := f.meta(t)
			meta.Sampled, meta.AnchorHeight, meta.DrawHeight, meta.DrawSeed = true, 10, sampled[i], c3Seed(i)
			require.NoError(t, f.keeper.V1.AuditMeta.Set(f.ctx, f.taskKey, meta))
			require.NoError(t, f.keeper.v1PanelOnSampled(f.at(int64(sampled[i])), meta))
		})
	}
	block = func(height uint64) {
		require.NoError(t, f.keeper.v1RunAssignQueue(f.at(int64(height)), height))
	}
	free = func() {
		raw, err := f.keeper.addressCodec.StringToBytes(c3Addr(0xe1))
		require.NoError(t, err)
		require.NoError(t, f.keeper.v1AddInflight(f.ctx, raw, -1))
	}
	for height := uint64(101); height <= 110; height++ {
		block(height)
	}
	require.Equal(t, uint64(2), f.backlog(t).RefArbInflight)
	require.False(t, f.backlog(t).PausedNewDispatch)
	return f, block, free
}

// The task that waited longest pauses its pair, far below the line of the count.
func TestALongWaitForSeatsPausesThePair(t *testing.T) {
	f, block, free := seatWaitFixture(t, 10)
	block(111)
	backlog := f.backlog(t)
	require.True(t, backlog.PausedNewDispatch)
	require.Equal(t, uint64(111), backlog.PausedAtHeight)
	require.Equal(t, types.V1BacklogPauseReasonReference, backlog.PauseReason)
	block(112)
	require.Equal(t, backlog, f.backlog(t), "a pause begins once")

	// The first one gets its seats; the next one has waited 4 blocks, below the 5 at which dispatch starts again.
	free()
	block(112)
	require.Equal(t, uint64(1), f.backlog(t).RefArbInflight)
	require.False(t, f.backlog(t).PausedNewDispatch)
	// Its own wait pauses again.
	block(117)
	require.False(t, f.backlog(t).PausedNewDispatch)
	block(118)
	require.True(t, f.backlog(t).PausedNewDispatch)
	require.Equal(t, uint64(118), f.backlog(t).PausedAtHeight)
	free()
	block(119)
	require.Zero(t, f.backlog(t).RefArbInflight)
	require.False(t, f.backlog(t).PausedNewDispatch)
}

// A pause holds while the next task in the queue has waited longer than resume_at_seat_wait_blocks.
func TestAPauseForSeatWaitHoldsUntilTheQueueIsYoung(t *testing.T) {
	f, block, free := seatWaitFixture(t, 10)
	block(111)
	free()
	block(115)
	require.Equal(t, uint64(1), f.backlog(t).RefArbInflight)
	require.True(t, f.backlog(t).PausedNewDispatch, "the next one has waited 7 blocks")
	// A change of the references does not lift it either.
	require.NoError(t, f.keeper.v1RefreshCoverage(f.at(115), f.modelID, c3Env, 115))
	require.True(t, f.backlog(t).PausedNewDispatch)
	free()
	block(116)
	require.False(t, f.backlog(t).PausedNewDispatch)
}

func TestWithoutTheParameterAWaitDoesNotPause(t *testing.T) {
	f, block, _ := seatWaitFixture(t, 0)
	for height := uint64(111); height < 400; height++ {
		block(height)
	}
	require.Equal(t, uint64(2), f.backlog(t).RefArbInflight)
	require.False(t, f.backlog(t).PausedNewDispatch)
}
