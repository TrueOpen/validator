package app

import (
	"context"
	"errors"

	"cosmossdk.io/collections"
	govkeeper "github.com/cosmos/cosmos-sdk/x/gov/keeper"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"

	custodytypes "github.com/TrueOpen/node/x/custody/types"
	emissionkeeper "github.com/TrueOpen/node/x/emission/keeper"
	emissiontypes "github.com/TrueOpen/node/x/emission/types"
	hubkeeper "github.com/TrueOpen/node/x/hub/keeper"
	stakebookkeeper "github.com/TrueOpen/node/x/stakebook/keeper"
	timelockkeeper "github.com/TrueOpen/node/x/timelock/keeper"
)

// The economic modules reach these keepers through a type assertion or an
// optional input. A changed signature would drop the connection without an
// error, so it must not compile.
var (
	_ emissiontypes.HubPoolKeeper        = hubkeeper.Keeper{}
	_ emissiontypes.SupplyReader         = NativeTokenIssuer{}
	_ emissiontypes.ValidatorStakeKeeper = stakebookkeeper.Keeper{}
	_ emissiontypes.RewardCompounder     = stakebookkeeper.Keeper{}
	_ custodytypes.TimelockKeeper        = timelockkeeper.Keeper{}
	_ custodytypes.BuilderPayeeKeeper    = emissionkeeper.Keeper{}
	_ custodytypes.BootstrapReader       = stakebookkeeper.Keeper{}
)

// wireEconModules connects the economic modules to keepers depinject cannot
// give them, because those keepers depend on the modules themselves.
func (app *App) wireEconModules(stakebookHub StakebookHub) error {
	stakebookHub.connect(app.TaskKeeper)
	app.TaskKeeper.SetEconHooks(app.taskEconHooks())
	if err := app.TaskKeeper.CheckEconHooks(); err != nil {
		return err
	}
	app.HubKeeper.SetEconomicsHooks(app.StakebookKeeper, app.StakebookKeeper, app.EmissionKeeper)
	if err := app.HubKeeper.CheckEconomicsWiring(); err != nil {
		return err
	}
	app.StakebookKeeper.SetVotingReaders(app.CustodyKeeper, openProposals{app.GovKeeper})
	if err := app.StakebookKeeper.CheckVotingWiring(); err != nil {
		return err
	}
	app.StakebookKeeper.SetOperatorLinks(app.StakingKeeper, app.EmissionKeeper)
	return app.StakebookKeeper.CheckOperatorWiring()
}

// openProposals reads the state of a proposal in x/gov.
type openProposals struct{ gov *govkeeper.Keeper }

// IsProposalOpen is true during the deposit and the voting period, and false
// for a proposal that ended or that x/gov removed.
func (p openProposals) IsProposalOpen(ctx context.Context, proposalID uint64) (bool, error) {
	proposal, err := p.gov.Proposals.Get(ctx, proposalID)
	if errors.Is(err, collections.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return proposal.Status == govv1.StatusDepositPeriod || proposal.Status == govv1.StatusVotingPeriod, nil
}
