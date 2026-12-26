package app

import (
	"context"
	"errors"

	"cosmossdk.io/collections"
	govkeeper "github.com/cosmos/cosmos-sdk/x/gov/keeper"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"

	custodytypes "github.com/TrueOpen/node/x/custody/types"
	emissiontypes "github.com/TrueOpen/node/x/emission/types"
	hubkeeper "github.com/TrueOpen/node/x/hub/keeper"
	timelockkeeper "github.com/TrueOpen/node/x/timelock/keeper"
)

// The economic modules reach these keepers through a type assertion or an
// optional input. A changed signature would drop the connection without an
// error, so it must not compile.
var (
	_ emissiontypes.HubPoolKeeper = hubkeeper.Keeper{}
	_ custodytypes.TimelockKeeper = timelockkeeper.Keeper{}
)

// wireEconModules connects the economic modules to keepers depinject cannot
// give them, because those keepers depend on the modules themselves.
func (app *App) wireEconModules() error {
	app.StakebookKeeper.SetVotingReaders(app.CustodyKeeper, openProposals{app.GovKeeper})
	// Without the reward history no delegation checkpoint is pruned. The change
	// that keeps the daily rewards brings it.
	app.StakebookKeeper.SetOperatorLinks(app.StakingKeeper, nil)
	return app.StakebookKeeper.CheckVotingWiring()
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
