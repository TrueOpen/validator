package app

import (
	"context"
	"errors"
	"fmt"

	"cosmossdk.io/collections"
	"cosmossdk.io/core/appmodule"
	upgrademodule "cosmossdk.io/x/upgrade"
	upgradetypes "cosmossdk.io/x/upgrade/types"
	sdk "github.com/cosmos/cosmos-sdk/types"

	timelocktypes "github.com/TrueOpen/node/x/timelock/types"
)

// emergencyReminderBlocks is how often a node says again that its binary already has
// the emergency upgrade that is open.
const emergencyReminderBlocks = 50

// upgradeModule is x/upgrade, except that a node whose binary has the handler of a
// written emergency plan waits for the height of the plan instead of stopping. Validators
// that had to change their binaries while the chain stood still reach that height and run
// the upgrade there like everybody else. Waiting reads the chain and writes nothing, so a
// node with the handler and one without it keep the same state. Ordinary plans are not
// touched.
type upgradeModule struct {
	upgrademodule.AppModule
	app      *App
	reminded *bool
}

var _ appmodule.HasPreBlocker = upgradeModule{}

// waitForEmergencyPlans puts upgradeModule in the place of x/upgrade.
func (app *App) waitForEmergencyPlans() error {
	inner, ok := app.ModuleManager.Modules[upgradetypes.ModuleName].(upgrademodule.AppModule)
	if !ok {
		return fmt.Errorf("module %s is %T", upgradetypes.ModuleName, app.ModuleManager.Modules[upgradetypes.ModuleName])
	}
	app.ModuleManager.Modules[upgradetypes.ModuleName] = upgradeModule{AppModule: inner, app: app, reminded: new(bool)}
	return nil
}

func (m upgradeModule) PreBlock(ctx context.Context) (appmodule.ResponsePreBlock, error) {
	wait, err := m.emergencyAhead(sdk.UnwrapSDKContext(ctx))
	if err != nil {
		return nil, err
	}
	if wait {
		return &sdk.ResponsePreBlock{}, nil
	}
	return m.AppModule.PreBlock(ctx)
}

// emergencyAhead reports whether the plan in force is the one of the emergency lane, is
// not due and has its handler in this binary. It logs while an open emergency upgrade has
// its handler here, planned or not.
func (m upgradeModule) emergencyAhead(ctx sdk.Context) (bool, error) {
	lane, err := m.app.TimelockKeeper.Emergency.Get(ctx)
	if errors.Is(err, collections.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !lane.Latest.Open() || !m.app.UpgradeKeeper.HasHandler(lane.Latest.Content.Name) {
		return false, nil
	}
	planned := lane.Latest.Status == timelocktypes.EmergencyStatus_EMERGENCY_STATUS_PLANNED
	if planned && lane.Latest.PlannedHeight <= uint64(ctx.BlockHeight()) {
		return false, nil
	}
	if !*m.reminded || ctx.BlockHeight()%emergencyReminderBlocks == 0 {
		*m.reminded = true
		ctx.Logger().Error("THIS BINARY ALREADY HAS THE OPEN EMERGENCY UPGRADE: if the validators changed binaries while the chain stood still, the foundation should withdraw it, or the canceller refuse it once it is planned; otherwise go back to the binary in force",
			"emergency_id", lane.Latest.Id, "name", lane.Latest.Content.Name, "status", lane.Latest.Status.String(), "planned_height", lane.Latest.PlannedHeight)
	}
	if !planned {
		return false, nil
	}
	plan, err := m.app.UpgradeKeeper.GetUpgradePlan(ctx)
	if errors.Is(err, upgradetypes.ErrNoUpgradePlanFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	want := lane.Latest.Plan()
	if plan.Name != want.Name || plan.Height != want.Height || plan.Info != want.Info {
		return false, nil
	}
	// x/upgrade also refuses a binary without the handler of the last upgrade that ran.
	last, _, err := m.app.UpgradeKeeper.GetLastCompletedUpgrade(ctx)
	return err == nil && (last == "" || m.app.UpgradeKeeper.HasHandler(last)), err
}
