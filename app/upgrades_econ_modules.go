package app

import (
	storetypes "cosmossdk.io/store/types"
	sdk "github.com/cosmos/cosmos-sdk/types"

	custodytypes "github.com/TrueOpen/node/x/custody/types"
	emissiontypes "github.com/TrueOpen/node/x/emission/types"
	stakebooktypes "github.com/TrueOpen/node/x/stakebook/types"
	timelocktypes "github.com/TrueOpen/node/x/timelock/types"
)

// EconModulesUpgradeName is the governance plan name of the upgrade to the
// binary that carries the economic model modules. It names no release: the
// release that ships it is not decided.
const EconModulesUpgradeName = "economic-model-modules"

// econModulesUpgrade adds the four module stores. Their default genesis leaves
// the modules idle on a chain without the native token.
func (app *App) econModulesUpgrade() upgrade {
	return upgrade{
		name: EconModulesUpgradeName,
		storeUpgrades: &storetypes.StoreUpgrades{Added: []string{
			custodytypes.StoreKey, emissiontypes.StoreKey, stakebooktypes.StoreKey, timelocktypes.StoreKey,
		}},
		afterMigrations: func(ctx sdk.Context) error {
			if err := app.ensureNativeTokenState(ctx); err != nil {
				return err
			}
			return app.EnsureCrossModuleReferences(ctx)
		},
	}
}
