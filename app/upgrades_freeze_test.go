package app

import (
	"testing"

	"github.com/stretchr/testify/require"

	tasktypes "github.com/TrueOpen/node/x/task/types"
)

// The upgrade turns the rule on and leaves the windows of the chain as they are. A chain that
// is not ready for it keeps its parameters.
func TestPayFreezeUpgrade(t *testing.T) {
	app, ctx := custodyChain(t)
	run := func() error {
		cached, write := ctx.CacheContext()
		err := app.payFreezeUpgrade().afterMigrations(cached)
		if err == nil {
			write()
		}
		return err
	}
	set := func(params tasktypes.TaskParamsV1) { require.NoError(t, app.TaskKeeper.Params.Set(ctx, params)) }
	params, err := app.TaskKeeper.Params.Get(ctx)
	require.NoError(t, err)
	require.False(t, params.Verification.FreezeOn())

	hub, err := app.HubKeeper.Params.Get(ctx)
	require.NoError(t, err)
	require.NoError(t, app.HubKeeper.Params.Set(ctx, MainnetHubParams(hub)))
	ready := MainnetTaskParams(params).WithTimeoutFaultsRecorded()
	for want, change := range map[string]func(*tasktypes.VerificationParamsV1){
		"cheat_review_authority is not set": func(v *tasktypes.VerificationParamsV1) { v.CheatReviewAuthority = "" },
		"recheck_unpaid_orders":             func(v *tasktypes.VerificationParamsV1) { v.RecheckUnpaidOrders = 0 },
	} {
		changed := ready
		change(&changed.Verification)
		set(changed)
		require.ErrorContains(t, run(), want)
	}
	ready.Verification.CheatRollingWindowBlocks = 7_000_000
	ready.Verification.WithdrawHoldMaxBlocks, ready.Verification.PenaltyLockMaxBlocks = 4_000_000, 4_000_000
	set(ready)
	require.NoError(t, run())
	after, err := app.TaskKeeper.Params.Get(ctx)
	require.NoError(t, err)
	require.Equal(t, MainnetFreezeParams(ready), after)
	require.Equal(t, uint64(8_000_000), after.Verification.PenaltyLockMaxBlocks)
	require.Equal(t, after.Verification.CheatReviewAuthority, after.Verification.SettlementReviewAuthority)
	require.NoError(t, app.EnsureCrossModuleReferences(ctx))
	require.NoError(t, run(), "a second time changes nothing")
}
