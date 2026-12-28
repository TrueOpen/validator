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
	return pool.Available != zero || pool.Allocated != zero || pool.Frozen != zero || gs.StakeVotingActive || gs.StakeVotingSinceTime != 0 ||
		len(gs.ChannelStakes)+len(gs.ChannelDayUsages)+len(gs.PayerBindings)+len(gs.PayerProposals)+
			len(gs.BootstrapSlots)+len(gs.BootstrapHistory)+len(gs.Blacklist)+len(gs.GatewayStakes)+
			len(gs.ValidatorStakes)+len(gs.Delegations)+len(gs.DelegationUnbondings)+len(gs.AutoCompoundSettings)+
			len(gs.VotingCheckpoints)+len(gs.VotingTotalCheckpoints)+len(gs.ProposalVotes)+
			len(gs.DelegationCheckpoints)+len(gs.Redelegations)+len(gs.ProposalValidatorVotes) != 0
}

// Validate checks what does not need the store. Duplicate keys and addresses
// are checked when the rows are imported.
func (gs GenesisState) Validate() error {
	if err := gs.Params.Validate(); err != nil {
		return fmt.Errorf("params: %w", err)
	}
	if len(gs.GatewayPenalties)+len(gs.GatewayPendingFaults) != 0 {
		return fmt.Errorf("gateway_penalties and gateway_pending_faults are not supported by this version")
	}
	if gs.ParamsMeta.ParamsVersion == 0 {
		return fmt.Errorf("params_meta.params_version must be positive")
	}
	if gs.NextUnbondingId == 0 || gs.NextAllocationId == 0 || gs.NextHistorySequence == 0 {
		return fmt.Errorf("the next ids must be positive")
	}
	if gs.StakeVotingActive && gs.StakeVotingSinceTime != 0 {
		return fmt.Errorf("stake_voting_since_time must be 0 once stake voting is active")
	}
	for i, entry := range gs.Redelegations {
		if entry.Id == 0 || entry.Id >= gs.NextUnbondingId {
			return fmt.Errorf("redelegations[%d]: id must be in [1, next_unbonding_id)", i)
		}
	}
	return modulekit.ValidateAmounts(gs)
}
