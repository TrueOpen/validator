package types

import (
	"fmt"

	"github.com/TrueOpen/node/x/shared/modulekit"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// DefaultGenesis is an empty book.
func DefaultGenesis() *GenesisState {
	zero := shared.NewAmount(0)
	return &GenesisState{
		Params:              DefaultParams(),
		ParamsMeta:          StakebookParamsMetaState{ParamsVersion: 1},
		BootstrapPool:       BootstrapPool{Available: zero, Allocated: zero, Frozen: zero, AllocatedOnDay: zero},
		NextUnbondingId:     1,
		NextAllocationId:    1,
		NextHistorySequence: 1,
	}
}

// Issued reports whether the state holds anything but parameters, which a
// chain without the native token must not have.
func (gs GenesisState) Issued() bool {
	zero := shared.NewAmount(0)
	pool := gs.BootstrapPool
	return pool.Available != zero || pool.Allocated != zero || pool.Frozen != zero || gs.StakeVotingActive ||
		len(gs.ChannelStakes)+len(gs.ChannelDayUsages)+len(gs.PayerBindings)+len(gs.PayerProposals)+
			len(gs.BootstrapSlots)+len(gs.BootstrapHistory)+len(gs.Blacklist)+len(gs.GatewayStakes)+
			len(gs.ValidatorStakes)+len(gs.Delegations)+len(gs.DelegationUnbondings)+len(gs.AutoCompoundSettings) != 0
}

// Validate checks what does not need the store. Duplicate keys and addresses
// are checked when the rows are imported.
func (gs GenesisState) Validate() error {
	if err := gs.Params.Validate(); err != nil {
		return fmt.Errorf("params: %w", err)
	}
	if gs.ParamsMeta.ParamsVersion == 0 {
		return fmt.Errorf("params_meta.params_version must be positive")
	}
	if gs.NextUnbondingId == 0 || gs.NextAllocationId == 0 || gs.NextHistorySequence == 0 {
		return fmt.Errorf("the next ids must be positive")
	}
	// The snapshot rows do not say where the voting power came from, so their
	// form is still going to change. Nothing writes them yet.
	if len(gs.VotingCheckpoints)+len(gs.VotingTotalCheckpoints)+len(gs.ProposalVotes) != 0 {
		return fmt.Errorf("voting snapshots are not supported by this binary")
	}
	return modulekit.ValidateAmounts(gs)
}
