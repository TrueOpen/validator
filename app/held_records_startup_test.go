package app

import (
	"bytes"
	"testing"

	"cosmossdk.io/collections"
	"cosmossdk.io/log"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	dbm "github.com/cosmos/cosmos-db"
	"github.com/cosmos/cosmos-sdk/client/flags"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	tasktypes "github.com/TrueOpen/node/x/task/types"
)

// A record that cannot be processed is held by the chain, the same on every
// node, and must not keep a node from starting. A record that is not held must.
func TestStartupPassesOverHeldRecordsOnly(t *testing.T) {
	db := dbm.NewMemDB()
	t.Cleanup(func() { _ = db.Close() })
	home := t.TempDir()
	source := newStageDutyApp(t, db, home)
	raw, valHash, _ := stageDutyGenesis(t, source, stageDutyOperator{})
	initChainAndCommit(t, source, raw, valHash)

	const height = uint64(5)
	session, other, ticket := bytes.Repeat([]byte{0xa1}, 32), bytes.Repeat([]byte{0xa2}, 32), bytes.Repeat([]byte{0xb1}, 32)
	unreadable := func(t *testing.T, ctx sdk.Context, app *App, id []byte) {
		t.Helper()
		key, err := collections.EncodeKeyWithPrefix(app.TaskKeeper.Stream.GetPrefix(), app.TaskKeeper.Stream.KeyCodec(), id)
		require.NoError(t, err)
		ctx.KVStore(app.GetKey(tasktypes.StoreKey)).Set(key, []byte{0xff, 0xff, 0xff})
		require.NoError(t, app.TaskKeeper.PinSessionParams(ctx, id))
		require.NoError(t, app.TaskKeeper.SessionWithdrawIndex.Set(ctx, collections.Join(height, id)))
	}
	hold := func(t *testing.T, ctx sdk.Context, app *App, index collections.KeySet[tasktypes.DeadlineIndexKey], id []byte) {
		t.Helper()
		key := collections.Join(height, id)
		codec := index.KeyCodec()
		row := make([]byte, codec.Size(key))
		_, err := codec.Encode(row, key)
		require.NoError(t, err)
		require.NoError(t, app.TaskKeeper.Sweep.RowHolds.Set(ctx, collections.Join(collections.Map[tasktypes.DeadlineIndexKey, collections.NoValue](index).GetName(), row), collections.Join(uint64(1), uint64(7205))))
	}

	for _, testCase := range []struct {
		name    string
		prepare func(t *testing.T, ctx sdk.Context, app *App)
		refused bool
	}{
		{"consistent state", func(*testing.T, sdk.Context, *App) {}, false},
		{"unreadable record", func(t *testing.T, ctx sdk.Context, app *App) { unreadable(t, ctx, app, session) }, true},
		{"held unreadable record", func(t *testing.T, ctx sdk.Context, app *App) {
			unreadable(t, ctx, app, session)
			hold(t, ctx, app, app.TaskKeeper.SessionWithdrawIndex, session)
		}, false},
		{"held and another unreadable record", func(t *testing.T, ctx sdk.Context, app *App) {
			unreadable(t, ctx, app, session)
			unreadable(t, ctx, app, other)
			hold(t, ctx, app, app.TaskKeeper.SessionWithdrawIndex, session)
		}, true},
		{"index row without a record", func(t *testing.T, ctx sdk.Context, app *App) {
			require.NoError(t, app.TaskKeeper.DispatchClaimRebuttal.Set(ctx, collections.Join(height, ticket)))
		}, true},
		{"held index row without a record", func(t *testing.T, ctx sdk.Context, app *App) {
			require.NoError(t, app.TaskKeeper.DispatchClaimRebuttal.Set(ctx, collections.Join(height, ticket)))
			hold(t, ctx, app, app.TaskKeeper.DispatchClaimRebuttal, ticket)
		}, false},
		{"both held", func(t *testing.T, ctx sdk.Context, app *App) {
			unreadable(t, ctx, app, session)
			hold(t, ctx, app, app.TaskKeeper.SessionWithdrawIndex, session)
			require.NoError(t, app.TaskKeeper.DispatchClaimRebuttal.Set(ctx, collections.Join(height, ticket)))
			hold(t, ctx, app, app.TaskKeeper.DispatchClaimRebuttal, ticket)
		}, false},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			// The check state is written, so the committed database stays as it is.
			app := newStageDutyApp(t, db, home)
			ctx := app.NewContextLegacy(true, cmtproto.Header{Height: app.LastBlockHeight(), ChainID: SimAppChainID})
			testCase.prepare(t, ctx, app)
			err := app.EnsureLoadedStoreSchemas()
			if testCase.refused {
				require.ErrorContains(t, err, "refusing to load inconsistent")
				require.ErrorContains(t, err, AcceptInconsistentStateEnv)
				t.Setenv(AcceptInconsistentStateEnv, "true")
				require.Error(t, app.EnsureLoadedStoreSchemas(), "only 1 accepts the state")
				t.Setenv(AcceptInconsistentStateEnv, "1")
			}
			before := countRows(ctx, app)
			require.NoError(t, app.EnsureLoadedStoreSchemas())
			require.Equal(t, before, countRows(ctx, app), "a start writes nothing")
		})
	}

	t.Run("other startup checks are not affected by the switch", func(t *testing.T) {
		t.Setenv(AcceptInconsistentStateEnv, "1")
		opts := smokeAppOptions()
		opts[flags.FlagHome] = home
		require.Panics(t, func() { New(log.NewNopLogger(), db, nil, true, opts) }, "a start without a chain-id")
	})
}

func countRows(ctx sdk.Context, app *App) (rows int) {
	iter := ctx.KVStore(app.GetKey(tasktypes.StoreKey)).Iterator(nil, nil)
	defer iter.Close()
	for ; iter.Valid(); iter.Next() {
		rows++
	}
	return rows
}
