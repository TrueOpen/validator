package types

import errorsmod "cosmossdk.io/errors"

// 30-49: gateways, validators and delegations.
var (
	ErrOperatorInput        = errorsmod.Register(ModuleName, 30, "invalid operator stake request")
	ErrOperatorStake        = errorsmod.Register(ModuleName, 31, "the stake does not hold that amount")
	ErrDelegationCap        = errorsmod.Register(ModuleName, 32, "delegation cap exceeded")
	ErrValidatorUnavailable = errorsmod.Register(ModuleName, 33, "the validator takes no stake")
	ErrTooManyEntries       = errorsmod.Register(ModuleName, 34, "too many entries on their way out")
	ErrRedelegationLocked   = errorsmod.Register(ModuleName, 35, "the shares arrived by a redelegation that has not matured")
	ErrSharesWorthless      = errorsmod.Register(ModuleName, 36, "earlier delegations to the validator were slashed to nothing")
	ErrCommission           = errorsmod.Register(ModuleName, 37, "commission out of range")
	ErrSlashPending         = errorsmod.Register(ModuleName, 38, "an earlier slash of the validator is still being applied")
	ErrOperatorBook         = errorsmod.Register(ModuleName, 39, "operator stake book does not add up")
	ErrNotRegistered        = errorsmod.Register(ModuleName, 40, "register in the role first")
)
