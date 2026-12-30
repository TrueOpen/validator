package app

import (
	storetypes "cosmossdk.io/store/types"
	sdk "github.com/cosmos/cosmos-sdk/types"

	custodytypes "github.com/TrueOpen/node/x/custody/types"
	issuancetypes "github.com/TrueOpen/node/x/issuance/types"
	timelocktypes "github.com/TrueOpen/node/x/timelock/types"
)

// UsdcModulesUpgradeName is the governance plan name of the upgrade to the binary that
// carries x/custody, x/issuance and x/timelock. It names no release: the release that
// ships it is not decided.
const UsdcModulesUpgradeName = "usdc-modules"

// usdcModulesUpgrade adds the three module stores and turns on Hub parameter schema
// version 4. It also
//   - lists the tasks closed without their refund, which this binary retries;
//   - ends the open proposals that skip the timelock. That comes after schema version 4,
//     because it decides which proposal contents are retired.
//
// On the public testnet it also opens the three custody accounts, with test keys.
//
// It does not check the references between modules. An error here stops the chain, and
// every node checks them when it starts.
func (app *App) usdcModulesUpgrade() upgrade {
	return upgrade{
		name:          UsdcModulesUpgradeName,
		storeUpgrades: &storetypes.StoreUpgrades{Added: []string{custodytypes.StoreKey, issuancetypes.StoreKey, timelocktypes.StoreKey}},
		afterMigrations: func(ctx sdk.Context) error {
			if err := app.shortenTestnetTimelock(ctx); err != nil {
				return err
			}
			if err := app.openTestnetCustody(ctx); err != nil {
				return err
			}
			if err := app.TaskKeeper.QueueUnrefundedTasks(ctx); err != nil {
				return err
			}
			// Registering a model costs what it did.
			params, err := app.HubKeeper.Params.Get(ctx)
			if err != nil {
				return err
			}
			if err := app.HubKeeper.MigrateHubEconomics(ctx, proposedEconomics(), params.Treasury.ModelProfileRegistrationFee); err != nil {
				return err
			}
			if err := app.endUntimelockedProposals(ctx); err != nil {
				return err
			}
			return app.ensureNoNativeToken(ctx)
		},
	}
}
