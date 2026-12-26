package app

import (
	storetypes "cosmossdk.io/store/types"
	sdk "github.com/cosmos/cosmos-sdk/types"

	custodytypes "github.com/TrueOpen/node/x/custody/types"
	emissiontypes "github.com/TrueOpen/node/x/emission/types"
	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	stakebooktypes "github.com/TrueOpen/node/x/stakebook/types"
	timelocktypes "github.com/TrueOpen/node/x/timelock/types"
)

// EconModulesUpgradeName is the governance plan name of the upgrade to the
// binary that carries the economic model modules. It names no release: the
// release that ships it is not decided.
const EconModulesUpgradeName = "economic-model-modules"

// proposedEconomics are the values an upgrade puts in force. The amounts are the
// proposals of the design and still need a decision.
func proposedEconomics() hubtypes.EconomicsParamsV1 {
	const day = uint64(24 * 60 * 60)
	return hubtypes.EconomicsParamsV1{
		ServiceUnbondingSeconds:   14 * day,
		ModelRegistrationDeposit:  shared.NewAmount(1_000 * emissiontypes.UTO1PerTO1),
		TreasuryAnnualSpendCap:    shared.NewAmount(1_050_000 * emissiontypes.UTO1PerTO1),
		TreasuryLargeSpendAmount:  shared.NewAmount(0),
		RoleFaultRetentionSeconds: 30 * day,
		ModelDepositHoldSeconds:   30 * day,
	}
}

// activateEconomics turns on Hub parameter schema version 4. It does nothing on a
// chain without the native token, and the native token is decided at genesis. The
// voting power and the bootstrap book must be connected before it runs, because
// it reports every bond to them.
func (app *App) activateEconomics(ctx sdk.Context, economics hubtypes.EconomicsParamsV1) error {
	if !app.HubKeeper.GetHubParams(ctx).NativeTokenEnabled {
		return nil
	}
	return app.HubKeeper.MigrateHubEconomics(ctx, economics)
}

// econModulesUpgrade adds the four module stores. Their default genesis leaves
// the modules idle on a chain without the native token.
func (app *App) econModulesUpgrade() upgrade {
	return upgrade{
		name: EconModulesUpgradeName,
		storeUpgrades: &storetypes.StoreUpgrades{Added: []string{
			custodytypes.StoreKey, emissiontypes.StoreKey, stakebooktypes.StoreKey, timelocktypes.StoreKey,
		}},
		afterMigrations: func(ctx sdk.Context) error {
			if err := app.activateEconomics(ctx, proposedEconomics()); err != nil {
				return err
			}
			if err := app.ensureNativeTokenState(ctx); err != nil {
				return err
			}
			return app.EnsureCrossModuleReferences(ctx)
		},
	}
}
