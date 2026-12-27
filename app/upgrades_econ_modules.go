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

// modelRegistrationFee is what registering a new model costs once the economic model
// is on, in uto1. It goes to the treasury for good. Governance can change it.
const modelRegistrationFee = 1_000 * emissiontypes.UTO1PerTO1

// proposedEconomics are the values an upgrade puts in force. The amounts are the
// proposals of the design and still need a decision.
func proposedEconomics() hubtypes.EconomicsParamsV1 {
	const day = uint64(24 * 60 * 60)
	return hubtypes.EconomicsParamsV1{
		ServiceUnbondingSeconds:   14 * day,
		ModelRegistrationDeposit:  shared.NewAmount(0),
		TreasuryAnnualSpendCap:    shared.NewAmount(210_000_000 * emissiontypes.UTO1PerTO1),
		TreasuryLargeSpendAmount:  shared.NewAmount(0),
		RoleFaultRetentionSeconds: 30 * day,
	}
}

// activateEconomics turns on Hub parameter schema version 4. It does nothing on a
// chain without the native token, and the native token is decided at genesis. The
// economic modules must be connected before it runs: it reports every bond to the
// voting power and the bootstrap book.
//
// It leaves fee rule 5 off. An upgrade that starts it calls
// TaskKeeper.MigrateFeeRuleV5 itself, and only once feeRule5Ready is true.
func (app *App) activateEconomics(ctx sdk.Context, economics hubtypes.EconomicsParamsV1) error {
	if !app.HubKeeper.GetHubParams(ctx).NativeTokenEnabled {
		return nil
	}
	return app.HubKeeper.MigrateHubEconomics(ctx, economics, shared.NewAmount(modelRegistrationFee))
}

// econModulesUpgrade adds the four module stores, whose default genesis leaves the
// modules idle on a chain without the native token. It also
//   - lists the tasks closed without their refund, which this binary retries;
//   - lists the open orders of every gateway, which x/stakebook asks for before it
//     pays a stake out;
//   - ends the open proposals that skip the timelock. That comes after the economics
//     are on, because they decide which proposal contents are retired.
func (app *App) econModulesUpgrade() upgrade {
	return upgrade{
		name: EconModulesUpgradeName,
		storeUpgrades: &storetypes.StoreUpgrades{Added: []string{
			custodytypes.StoreKey, emissiontypes.StoreKey, stakebooktypes.StoreKey, timelocktypes.StoreKey,
		}},
		afterMigrations: func(ctx sdk.Context) error {
			if err := app.shortenTestnetTimelock(ctx); err != nil {
				return err
			}
			if err := app.TaskKeeper.QueueUnrefundedTasks(ctx); err != nil {
				return err
			}
			if err := app.activateEconomics(ctx, proposedEconomics()); err != nil {
				return err
			}
			if err := app.TaskKeeper.RebuildGatewayOrders(ctx); err != nil {
				return err
			}
			if err := app.endUntimelockedProposals(ctx); err != nil {
				return err
			}
			if err := app.ensureNativeTokenState(ctx); err != nil {
				return err
			}
			return app.EnsureCrossModuleReferences(ctx)
		},
	}
}
