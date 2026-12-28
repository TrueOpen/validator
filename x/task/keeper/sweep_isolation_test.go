package keeper

import (
	"testing"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"
)

func putUnreadable[K, V any](t *testing.T, f *internalFixture, m collections.Map[K, V], key K) {
	t.Helper()
	raw, err := collections.EncodeKeyWithPrefix(m.GetPrefix(), m.KeyCodec(), key)
	require.NoError(t, err)
	require.NoError(t, f.keeper.storeService.OpenKVStore(f.ctx).Set(raw, []byte{0xff, 0xff, 0xff}))
}

func (f *internalFixture) endBlockAt(t *testing.T, height int64) sdk.Context {
	t.Helper()
	return sdk.UnwrapSDKContext(f.ctx).WithBlockHeight(height).WithEventManager(sdk.NewEventManager())
}

func eventsOf(ctx sdk.Context, kind string) []sdk.Event {
	var found []sdk.Event
	for _, event := range ctx.EventManager().Events() {
		if event.Type == kind {
			found = append(found, event)
		}
	}
	return found
}
