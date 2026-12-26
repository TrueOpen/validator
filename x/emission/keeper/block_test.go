package keeper

import (
	"context"
	"errors"
	"testing"

	storetypes "cosmossdk.io/store/types"
	"github.com/cosmos/cosmos-sdk/testutil"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/shared/modulekit"
)

func TestFailedStepLeavesNothingAndTheNextRuns(t *testing.T) {
	key := storetypes.NewKVStoreKey("kit")
	ctx := testutil.DefaultContextWithDB(t, key, storetypes.NewTransientStoreKey("t")).Ctx
	write := func(ctx context.Context, name string) {
		sdkCtx := sdk.UnwrapSDKContext(ctx)
		sdkCtx.KVStore(key).Set([]byte(name), []byte{1})
		sdkCtx.EventManager().EmitEvent(sdk.NewEvent(name))
	}
	var failed []string
	modulekit.RunSteps(ctx, []modulekit.Step{
		{Name: "error", Run: func(ctx context.Context) error { write(ctx, "error"); return errors.New("no") }},
		{Name: "panic", Run: func(ctx context.Context) error { write(ctx, "panic"); panic("no") }},
		{Name: "good", Run: func(ctx context.Context) error { write(ctx, "good"); return nil }},
	}, func(_ context.Context, step string, _ error) { failed = append(failed, step) })

	require.Equal(t, []string{"error", "panic"}, failed)
	require.False(t, ctx.KVStore(key).Has([]byte("error")))
	require.False(t, ctx.KVStore(key).Has([]byte("panic")))
	require.True(t, ctx.KVStore(key).Has([]byte("good")))
	require.Len(t, ctx.EventManager().Events(), 1)
}

// The store reports a failed read by panicking with an error. The node must stop
// there: the others go on with the step done.
func TestStepsDoNotSurviveAStoreFault(t *testing.T) {
	ctx := testutil.DefaultContextWithDB(t, storetypes.NewKVStoreKey("kit"), storetypes.NewTransientStoreKey("t")).Ctx
	fault := errors.New("read failed")
	require.PanicsWithValue(t, fault, func() {
		modulekit.RunSteps(ctx, []modulekit.Step{{Name: "read", Run: func(context.Context) error { panic(fault) }}}, func(context.Context, string, error) {
			t.Error("the fault was reported as a failed step")
		})
	})
}
