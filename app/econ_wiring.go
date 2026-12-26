package app

import (
	"context"
	"errors"

	"cosmossdk.io/collections"
	govkeeper "github.com/cosmos/cosmos-sdk/x/gov/keeper"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
)

// wireEconModules connects the economic modules to keepers depinject cannot
// give them, because those keepers depend on the modules themselves.
func (app *App) wireEconModules() error {
	app.StakebookKeeper.SetVotingReaders(app.CustodyKeeper, openProposals{app.GovKeeper})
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
