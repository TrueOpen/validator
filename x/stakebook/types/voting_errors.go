package types

import errorsmod "cosmossdk.io/errors"

// Codes 50-59 belong to voting power.
var (
	// ErrInvalidVotingPower marks a stake change no voting power row can hold.
	ErrInvalidVotingPower = errorsmod.Register(ModuleName, 50, "invalid voting power")
	// ErrVotingPowerUnavailable is returned for a height that is not reached
	// yet or whose rows may be pruned.
	ErrVotingPowerUnavailable = errorsmod.Register(ModuleName, 51, "voting power is not available at this height")
	// ErrVotingBook means the rows contradict each other.
	ErrVotingBook = errorsmod.Register(ModuleName, 52, "voting power book is inconsistent")
	// ErrProposalSnapshot marks a proposal that has no snapshot, already has
	// one, or has ended.
	ErrProposalSnapshot = errorsmod.Register(ModuleName, 53, "invalid proposal snapshot")
	// ErrStakeVotingThreshold is returned while too little real stake exists
	// for stake voting.
	ErrStakeVotingThreshold = errorsmod.Register(ModuleName, 54, "real stake is below the stake voting threshold")
	// ErrVotePowerTooLow refuses a vote that counts for less than min_vote_power.
	ErrVotePowerTooLow = errorsmod.Register(ModuleName, 55, "not enough voting power")
)
