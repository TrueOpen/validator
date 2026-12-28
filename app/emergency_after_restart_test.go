package app

import (
	"context"
	"maps"
	"strings"
	"testing"

	"cosmossdk.io/core/appmodule"
	"cosmossdk.io/core/header"
	storetypes "cosmossdk.io/store/types"
	upgradetypes "cosmossdk.io/x/upgrade/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	timelocktypes "github.com/TrueOpen/node/x/timelock/types"
)

// planEmergency puts the chain where the wait of an emergency upgrade has just ended.
func planEmergency(t *testing.T, app *App, name string, height int64) timelocktypes.EmergencyUpgrade {
	t.Helper()
	upgrade := timelocktypes.EmergencyUpgrade{
		Id:      1,
		Content: timelocktypes.EmergencyUpgradeContentV1{Name: name, Binaries: []string{"linux/amd64:" + strings.Repeat("ab", 32)}, Reference: "TO-1"},
		Status:  timelocktypes.EmergencyStatus_EMERGENCY_STATUS_PLANNED, ProposedTime: 1, ProposedHeight: 1,
		AgreedTime: 1, AgreedHeight: 1, PlannedHeight: uint64(height),
	}
	require.NoError(t, app.TimelockKeeper.Emergency.Set(upgradeCtx(app), timelocktypes.EmergencyLaneState{NextId: 2, Latest: &upgrade}))
	require.NoError(t, app.UpgradeKeeper.ScheduleUpgrade(upgradeCtx(app), upgrade.Plan()))
	return upgrade
}

// Validators that started the binary with the handler while the chain stood still reach
// the height of the plan, and the upgrade runs there once.
func TestABinaryWithTheEmergencyUpgradeWaitsForItsHeight(t *testing.T) {
	app, valHash := bootUpgradeApp(t)
	runs := 0
	app.UpgradeKeeper.SetUpgradeHandler("fix", app.upgradeHandler(upgrade{name: "fix", afterMigrations: func(sdk.Context) error { runs++; return nil }}))
	planned := app.LastBlockHeight() + 4
	planEmergency(t, app, "fix", planned)
	for app.LastBlockHeight() < planned-1 {
		advanceBlock(t, app, valHash)
		require.Zero(t, runs)
	}
	require.Equal(t, planned, advanceBlock(t, app, valHash))
	require.Equal(t, 1, runs)
	lane, err := app.TimelockKeeper.Emergency.Get(upgradeCtx(app))
	require.NoError(t, err)
	require.Equal(t, timelocktypes.EmergencyStatus_EMERGENCY_STATUS_EXECUTED, lane.Latest.Status)
	advanceBlock(t, app, valHash)
	require.Equal(t, 1, runs)
}

// Everything else stops a node as x/upgrade does.
func TestOnlyTheEmergencyPlanIsWaitedFor(t *testing.T) {
	const early = "BINARY UPDATED BEFORE TRIGGER"
	for name, test := range map[string]struct {
		handlers []string
		change   func(*testing.T, *App, timelocktypes.EmergencyUpgrade)
		want     string
	}{
		"an ordinary plan": {[]string{"fix"}, func(t *testing.T, app *App, _ timelocktypes.EmergencyUpgrade) {
			require.NoError(t, app.TimelockKeeper.Emergency.Remove(upgradeCtx(app)))
		}, early},
		"a plan at another height": {[]string{"fix"}, func(t *testing.T, app *App, u timelocktypes.EmergencyUpgrade) {
			plan := u.Plan()
			plan.Height++
			require.NoError(t, app.UpgradeKeeper.ScheduleUpgrade(upgradeCtx(app), plan))
		}, early},
		"a plan with another info": {[]string{"fix"}, func(t *testing.T, app *App, u timelocktypes.EmergencyUpgrade) {
			plan := u.Plan()
			plan.Info = "other"
			require.NoError(t, app.UpgradeKeeper.ScheduleUpgrade(upgradeCtx(app), plan))
		}, early},
		"a refused upgrade whose plan is still there": {[]string{"fix"}, func(t *testing.T, app *App, u timelocktypes.EmergencyUpgrade) {
			u.Status, u.FinishReason, u.FinishedHeight = timelocktypes.EmergencyStatus_EMERGENCY_STATUS_VETOED, "lab", 1
			require.NoError(t, app.TimelockKeeper.Emergency.Set(upgradeCtx(app), timelocktypes.EmergencyLaneState{NextId: 2, Latest: &u}))
		}, early},
		"a binary without the last upgrade that ran": {[]string{"fix"}, func(t *testing.T, app *App, _ timelocktypes.EmergencyUpgrade) {
			ctx := upgradeCtx(app)
			store := ctx.KVStore(app.GetKey(upgradetypes.StoreKey))
			key := append([]byte{upgradetypes.DoneByte, 0, 0, 0, 0, 0, 0, 0, 1}, "gone"...)
			store.Set(key, []byte{1})
		}, "upgrade handler is missing for gone"},
	} {
		t.Run(name, func(t *testing.T) {
			app, valHash := bootUpgradeApp(t)
			for _, handler := range test.handlers {
				app.UpgradeKeeper.SetUpgradeHandler(handler, app.upgradeHandler(upgrade{name: handler}))
			}
			// An app that has made a block does not look at the last upgrade again.
			app.UpgradeKeeper.SetDowngradeVerified(false)
			test.change(t, app, planEmergency(t, app, "fix", app.LastBlockHeight()+3))
			require.ErrorContains(t, finalizeNext(app, valHash), test.want)
		})
	}
}

// A node without the handler goes on until the height and stops there, as before.
func TestABinaryWithoutTheEmergencyUpgradeStopsAtItsHeight(t *testing.T) {
	app, valHash := bootUpgradeApp(t)
	planEmergency(t, app, "fix", app.LastBlockHeight()+2)
	advanceBlock(t, app, valHash)
	require.ErrorContains(t, finalizeNext(app, valHash), `UPGRADE "fix" NEEDED`)
}

// Without a written emergency plan this module and x/upgrade do the same: same answer,
// same error and the same writes, for every state of an ordinary plan.
func TestOrdinaryPlansAreHandledByXUpgrade(t *testing.T) {
	const ordinary = "ordinary"
	compared := 0
	for _, handler := range []bool{false, true} {
		for _, ahead := range []int64{-1, 0, 1, 50} { // blocks until the plan; -1 is no plan
			for _, lane := range []string{"never used", "agreeing on another name", "agreeing on this name", "finished with this name"} {
				app, _ := bootUpgradeApp(t)
				ctx := upgradeCtx(app).WithHeaderInfo(header.Info{Height: app.LastBlockHeight() + 1, ChainID: SimAppChainID}).WithBlockHeight(app.LastBlockHeight() + 1)
				if handler {
					app.UpgradeKeeper.SetUpgradeHandler(ordinary, app.upgradeHandler(upgrade{name: ordinary}))
				}
				if ahead >= 0 {
					require.NoError(t, app.UpgradeKeeper.ScheduleUpgrade(ctx, upgradetypes.Plan{Name: ordinary, Height: ctx.BlockHeight() + ahead, Info: "info"}))
				}
				if lane != "never used" {
					latest := timelocktypes.EmergencyUpgrade{Id: 1, Content: timelocktypes.EmergencyUpgradeContentV1{Name: ordinary}, Status: timelocktypes.EmergencyStatus_EMERGENCY_STATUS_SIGNING}
					if lane == "agreeing on another name" {
						latest.Content.Name = "other"
					}
					if lane == "finished with this name" {
						latest.Status = timelocktypes.EmergencyStatus_EMERGENCY_STATUS_WITHDRAWN
					}
					require.NoError(t, app.TimelockKeeper.Emergency.Set(ctx, timelocktypes.EmergencyLaneState{NextId: 2, Latest: &latest}))
				}
				module, ok := app.ModuleManager.Modules[upgradetypes.ModuleName].(upgradeModule)
				require.True(t, ok)
				type result struct {
					changed bool
					err     string
					writes  map[string]string
				}
				run := func(preBlock func(context.Context) (appmodule.ResponsePreBlock, error)) result {
					app.UpgradeKeeper.SetDowngradeVerified(false)
					cached, _ := ctx.CacheContext()
					response, err := preBlock(cached)
					got := result{writes: map[string]string{}}
					if err != nil {
						got.err = err.Error()
					} else {
						got.changed = response.IsConsensusParamsChanged()
					}
					for _, key := range app.GetStoreKeys() {
						if kv, ok := key.(*storetypes.KVStoreKey); ok {
							rows := cached.KVStore(kv).Iterator(nil, nil)
							for ; rows.Valid(); rows.Next() {
								got.writes[kv.Name()+string(rows.Key())] = string(rows.Value())
							}
							require.NoError(t, rows.Close())
						}
					}
					return got
				}
				want, got := run(module.AppModule.PreBlock), run(module.PreBlock)
				require.Equal(t, want.err, got.err, "handler %v, ahead %d, lane %s", handler, ahead, lane)
				require.Equal(t, want.changed, got.changed)
				require.True(t, maps.Equal(want.writes, got.writes), "handler %v, ahead %d, lane %s", handler, ahead, lane)
				require.NotEmpty(t, got.writes)
				switch {
				case ahead > 0 && handler:
					require.Contains(t, got.err, "BINARY UPDATED BEFORE TRIGGER")
				case ahead == 0 && !handler:
					require.Contains(t, got.err, "NEEDED")
				default:
					require.Empty(t, got.err)
				}
				compared++
			}
		}
	}
	require.Equal(t, 32, compared)
}
