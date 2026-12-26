package keeper

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// An operator that met the threshold with bootstrap funds keeps its line while
// those funds are replaced, and loses it when they are taken back.
func TestBootstrapFundsAndTheOperatorLine(t *testing.T) {
	f := newOperatorFixture(t)
	f.validator(1, opThreshold-100)
	f.lend(1, 100)
	meets := func() bool {
		book := f.book(1)
		ok, err := f.k.meetsThreshold(f.ctx, f.user(1), opValidator, book.real, book.bootstrap)
		require.NoError(t, err)
		return ok
	}
	raise := func() {
		params, err := f.k.Params.Get(f.ctx)
		require.NoError(t, err)
		params.OperatorThresholdMultiple *= 2
		require.NoError(t, f.k.Params.Set(f.ctx, params))
	}
	require.True(t, meets())
	raise()
	require.True(t, meets(), "raising the threshold does not reach back")

	f.host.money["emission"] = 1_000
	used, err := f.k.ReplaceBootstrap(f.ctx, bootstrapRewardDay, "emission", opAddr(1), uint32(opValidator), 40)
	require.NoError(t, err)
	require.Equal(t, uint64(40), used)
	require.True(t, meets(), "a reward took the place of bootstrap funds")
	f.deposit(1, opValidator, 10)
	require.True(t, meets(), "so did a deposit")
	f.check()

	// Own stake is now threshold - 50, so the line falls with the last 50.
	require.NoError(t, f.k.RecallBootstrapFor(f.ctx, opAddr(250), opAddr(1), uint32(opValidator), 50))
	require.False(t, meets())
}
