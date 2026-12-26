package modulekit

import (
	"context"
	"errors"
	"testing"

	storetypes "cosmossdk.io/store/types"
	"github.com/cosmos/cosmos-sdk/testutil"
	"github.com/stretchr/testify/require"
)

// The store reports a failed read by panicking with an error. The node must stop
// there: the others go on with the step done.
func TestRunStepsDoesNotSurviveAStoreFault(t *testing.T) {
	ctx := testutil.DefaultContextWithDB(t, storetypes.NewKVStoreKey("kit"), storetypes.NewTransientStoreKey("t")).Ctx
	fault := errors.New("read failed")
	require.PanicsWithValue(t, fault, func() {
		RunSteps(ctx, []Step{{Name: "read", Run: func(context.Context) error { panic(fault) }}}, func(context.Context, string, error) {
			t.Error("the fault was reported as a failed step")
		})
	})
}
