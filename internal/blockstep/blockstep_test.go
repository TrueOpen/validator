package blockstep

import (
	"context"
	"errors"
	"testing"

	"cosmossdk.io/math"
	storetypes "cosmossdk.io/store/types"
	"github.com/cosmos/cosmos-sdk/testutil"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"
)

func TestRunKeepsOnlyASuccessfulStep(t *testing.T) {
	key := storetypes.NewKVStoreKey("blockstep")
	ctx := testutil.DefaultContextWithDB(t, key, storetypes.NewTransientStoreKey("transient")).Ctx
	store := ctx.KVStore(key)
	write := func(ctx context.Context) { sdk.UnwrapSDKContext(ctx).KVStore(key).Set([]byte("k"), []byte("v")) }

	var none map[string]int
	for name, step := range map[string]func(){
		"runtime error": func() { none["a"] = 1 },
		"message":       func() { panic("broken") },
		"overflow":      func() { panic(math.ErrIntOverflow) },
	} {
		err := Run(ctx, func(ctx context.Context) error { write(ctx); step(); return nil })
		require.ErrorContains(t, err, "panic: ", name)
		require.False(t, store.Has([]byte("k")), name)
	}
	failure := errors.New("no")
	require.ErrorIs(t, Run(ctx, func(ctx context.Context) error { write(ctx); return failure }), failure)
	require.False(t, store.Has([]byte("k")))

	require.NoError(t, Run(ctx, func(ctx context.Context) error { write(ctx); return nil }))
	require.True(t, store.Has([]byte("k")))
}

// A store fault and an exhausted gas meter are not the step's own failure.
func TestRunPanicsAgainWithFaultsOfTheNode(t *testing.T) {
	ctx := testutil.DefaultContextWithDB(t, storetypes.NewKVStoreKey("blockstep"), storetypes.NewTransientStoreKey("transient")).Ctx
	for _, fault := range []any{errors.New("read failed"), storetypes.ErrorOutOfGas{Descriptor: "x"}} {
		require.PanicsWithValue(t, fault, func() {
			_ = Run(ctx, func(context.Context) error { panic(fault) })
		})
	}
}
