package keeper

import (
	"fmt"
	"testing"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/task/types"
)

func TestSetHeldRecordsAside(t *testing.T) {
	f := initInternalFixture(t)
	k := f.keeper
	unreadable, readable, missing, free := isolationID(1), isolationID(2), isolationID(3), isolationID(4)
	for _, id := range [][]byte{unreadable, readable, missing, free} {
		require.NoError(t, k.SessionWithdrawIndex.Set(f.ctx, collections.Join(uint64(5), id)))
	}
	putUnreadable(t, f, k.Stream, unreadable)
	putUnreadable(t, f, k.Stream, free)
	require.NoError(t, k.TaskCore.Set(f.ctx, readable, types.TaskCoreState{TaskId: readable}))

	none, err := k.SetHeldRecordsAside(f.ctx)
	require.NoError(t, err)
	require.Empty(t, none, "nothing is held")

	index := collections.Map[types.DeadlineIndexKey, collections.NoValue](k.SessionWithdrawIndex)
	for _, id := range [][]byte{unreadable, readable, missing} {
		ref, _, err := sweepRow(f.ctx, k, index, collections.Join(uint64(5), id), 10)
		require.NoError(t, err)
		require.NoError(t, k.holdSweepRow(f.ctx, ref, 10, types.ErrInvariantBroken))
	}
	// A held row without an identifier names no record.
	require.NoError(t, k.holdSweepRow(f.ctx, sweepRowRef{index: index.GetName(), key: []byte{1, 2}}, 10, types.ErrInvariantBroken))
	require.NoError(t, k.holdSweepRow(f.ctx, sweepRowRef{index: "gone", key: make([]byte, 40)}, 10, types.ErrInvariantBroken))

	view, _ := sdk.UnwrapSDKContext(f.ctx).CacheContext()
	names, err := k.SetHeldRecordsAside(view)
	require.NoError(t, err)
	row := func(id []byte) string { return fmt.Sprintf("%s/0000000000000005%x", index.GetName(), id) }
	require.ElementsMatch(t, []string{fmt.Sprintf("%s/%x", k.Stream.GetName(), unreadable), row(unreadable), row(missing)}, names)

	for _, id := range [][]byte{readable, free} {
		kept, err := k.SessionWithdrawIndex.Has(view, collections.Join(uint64(5), id))
		require.NoError(t, err)
		require.True(t, kept)
	}
	kept, err := k.Stream.Has(view, free)
	require.NoError(t, err)
	require.True(t, kept, "a record that is not held stays")
	kept, err = k.Stream.Has(f.ctx, unreadable)
	require.NoError(t, err)
	require.True(t, kept, "only the view changes")
}
