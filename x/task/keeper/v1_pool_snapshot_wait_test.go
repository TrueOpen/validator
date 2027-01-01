package keeper

import (
	"testing"

	"cosmossdk.io/collections"
	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/task/types"
)

// poolSnapshots lists the heights of the pair's pool snapshots.
func (f *v1C3Fixture) poolSnapshots(t *testing.T) []uint64 {
	t.Helper()
	var out []uint64
	require.NoError(t, f.keeper.V1C3.PoolSnapshot.Walk(f.ctx, nil,
		func(key collections.Triple[types.Hash32Key, types.Hash32Key, uint64], _ types.V1PoolSnapshotState) (bool, error) {
			out = append(out, key.K3())
			return false, nil
		}))
	return out
}

// A task that waits for free seats is drawn from the pool snapshot of its anchor,
// however long it waits and for whatever reason, while other orders of its pair keep
// taking new snapshots. Two reference Verifiers are one seat short, so that the third
// one needs the independent Verifier, whom only a snapshot can name.
func TestThePoolSnapshotOfATaskOutlivesItsWaitForSeats(t *testing.T) {
	// Each of the three is longer than the age at which a snapshot is dropped when
	// nothing waits.
	const window, late, outage = uint64(900), types.V1C3UploadWindowBlocks + 900, uint64(900)
	for name, c := range map[string]struct {
		lock   uint64 // when the material is locked
		outage uint64 // blocks of a declared outage that begins 100 blocks after
		wait   uint64 // from the lock to the end of the wait
	}{
		"the whole window":                      {lock: 15, wait: window},
		"material locked long after its window": {lock: 15 + late, wait: window},
		"a wait that an outage makes longer":    {lock: 15, outage: outage, wait: window + outage - 1},
		"late material and an outage":           {lock: 15 + late, outage: outage, wait: window + outage - 1},
	} {
		t.Run(name, func(t *testing.T) {
			f := newV1C3Fixture(t)
			params, err := f.keeper.Params.Get(f.ctx)
			require.NoError(t, err)
			params.Verification.ReferenceWindowBlocks, params.Verification.MaxAuditLifecycleBlocks = window, 200_000
			require.NoError(t, f.keeper.Params.Set(f.ctx, params))
			f.v1Params = params
			require.Less(t, params.Verification.V1PoolSnapshotRetainBlocks(), window)
			f.references(t, 2)
			independent := c3Addr(0xb1)
			f.addVerifier(t, independent)
			f.dispatch(t, 5)
			f.take(t, 1, c3Addr(0xe1))
			f.sample(t)
			f.compareLogprob()

			end := c.lock + c.wait
			for height := uint64(13); height < end; height++ {
				require.NoError(t, f.keeper.v1RefreshPoolSnapshot(f.at(int64(height)), f.modelID, c3Env, params, height))
				if height == c.lock {
					require.Equal(t, applied, f.attest(t, height, 0xa1, false))
				}
				if c.outage != 0 && height == c.lock+100 {
					_, err := f.setOutage(height, types.MsgSetInfraOutage{Active: true, MaxDurationBlocks: c.outage, SubmitterAddress: f.builders[0]})
					require.NoError(t, err)
				}
				if height == end-1 {
					require.Equal(t, stageAwaitingSeats, f.panel(t).Stage)
					f.take(t, -1, c3Addr(0xe1))
				}
				f.step(t, height)
			}
			panel := f.panel(t)
			require.NotEqual(t, stageAwaitingSeats, panel.Stage, "a seat that came free in the last block of the wait is given out")
			require.Contains(t, panel.PrimaryVerifiers, independent)

			// Once it has its seats, the snapshots kept for it go over the next refreshes.
			kept := len(f.poolSnapshots(t))
			require.Greater(t, uint64(kept), c.wait/types.V1PoolSnapshotIntervalBlocks)
			height := end
			for range kept {
				height += types.V1PoolSnapshotIntervalBlocks
				before := len(f.poolSnapshots(t))
				require.NoError(t, f.keeper.v1RefreshPoolSnapshot(f.at(int64(height)), f.modelID, c3Env, params, height))
				require.GreaterOrEqual(t, len(f.poolSnapshots(t)), before+1-types.V1PoolSnapshotPrunePerRefresh)
			}
			retained := params.Verification.V1PoolSnapshotRetainBlocks() / types.V1PoolSnapshotIntervalBlocks
			require.LessOrEqual(t, uint64(len(f.poolSnapshots(t))), retained+2)
		})
	}
}

// The latest snapshot of a pair is found by one read, however many the pair holds, so an
// order costs its sender no more after a long wait.
func TestALineOfPoolSnapshotsCostsADispatchNothing(t *testing.T) {
	f := newV1C3Fixture(t)
	f.addVerifier(t, c3Addr(0xb1))
	cost := func(height uint64) uint64 {
		ctx := f.at(int64(height))
		before := sdkContextFrom(ctx).GasMeter().GasConsumed()
		require.NoError(t, f.keeper.v1RefreshPoolSnapshot(ctx, f.modelID, c3Env, f.v1Params, height))
		return sdkContextFrom(ctx).GasMeter().GasConsumed() - before
	}
	row := func(height uint64) types.V1PoolSnapshotState {
		return types.V1PoolSnapshotState{ModelId: f.modelID, EnvClassId: c3Env, Height: height}
	}
	require.NoError(t, f.keeper.V1C3.PoolSnapshot.Set(f.ctx, v1PoolSnapshotKey(f.modelID, c3Env, 100_000), row(100_000)))
	one := cost(100_001)
	require.NotZero(t, one)
	for height := uint64(1); height <= 500; height++ {
		require.NoError(t, f.keeper.V1C3.PoolSnapshot.Set(f.ctx, v1PoolSnapshotKey(f.modelID, c3Env, height), row(height)))
	}
	require.Equal(t, one, cost(100_001))
}
