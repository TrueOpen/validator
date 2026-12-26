package types

import (
	"context"

	sdk "github.com/cosmos/cosmos-sdk/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"

	emissiontypes "github.com/TrueOpen/node/x/emission/types"
)

// DelegationStart is one validator an address delegates or delegated to, and
// the first day of which its shares there are still known.
type DelegationStart = emissiontypes.DelegationStart

// ConsensusValidators is the read-only view of x/staking: who is a validator.
// Stake in this module never changes it.
type ConsensusValidators interface {
	GetValidator(ctx context.Context, addr sdk.ValAddress) (stakingtypes.Validator, error)
	GetValidatorByConsAddr(ctx context.Context, consAddr sdk.ConsAddress) (stakingtypes.Validator, error)
	GetBondedValidatorsByPower(ctx context.Context) ([]stakingtypes.Validator, error)
}

// RewardHistory tells which days delegators can still claim.
type RewardHistory interface {
	// OldestClaimableDay is the oldest UTC day whose rewards have not expired.
	OldestClaimableDay(ctx context.Context) (uint64, error)
}
