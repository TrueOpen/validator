package types

import (
	"context"

	sdk "github.com/cosmos/cosmos-sdk/types"
)

// DelegationStart is one validator an address delegates or delegated to, and
// the first day it may have a reward there.
type DelegationStart struct {
	Validator sdk.AccAddress
	FirstDay  uint64
}

// ValidatorStakeKeeper is the validator side of x/stakebook the daily ledger
// reads. The stakebook keeper is asked for it at run time: while it has none of
// it, no validator is eligible and the validators' floor stays in the bucket.
type ValidatorStakeKeeper interface {
	// RewardValidators lists the validators that meet the stake threshold now.
	RewardValidators(ctx context.Context) ([]sdk.AccAddress, error)
	// RewardSigner maps a consensus address to its validator and tells whether
	// the validator meets the stake threshold now.
	RewardSigner(ctx context.Context, consAddress []byte) (validator sdk.AccAddress, eligible bool, err error)
	// ValidatorDaySnapshot returns the stake in force now. selfStake includes
	// bootstrap funds and totalShares is a canonical decimal integer.
	ValidatorDaySnapshot(ctx context.Context, validator sdk.AccAddress) (selfStake, delegated uint64, totalShares string, commissionBps uint32, err error)
	// ValidatorWeightedStake is the own stake plus the delegated total, the
	// latter counted up to the delegation cap.
	ValidatorWeightedStake(ctx context.Context, validator sdk.AccAddress) (uint64, error)
	// SharesOn returns the shares of delegator in force on day.
	SharesOn(ctx context.Context, delegator, validator sdk.AccAddress, day uint64) (string, error)
	// DelegationStarts lists every validator the address has or had shares of
	// on a day whose rewards have not expired.
	DelegationStarts(ctx context.Context, delegator sdk.AccAddress) ([]DelegationStart, error)
}

// RewardCompounder is the auto-compound side of x/stakebook. It works like
// ReplaceBootstrap: it takes the part the holder chose to keep as stake from
// sourceModule and returns it.
type RewardCompounder interface {
	CompoundReward(ctx context.Context, sourceModule string, holder sdk.AccAddress, role uint32, amount uint64) (uint64, error)
}

// SupplyReader reads the uto1 held outside this module's own books. The bank
// access of the application is asked for it at run time.
type SupplyReader interface {
	NativeModuleBalance(ctx context.Context, moduleName string) (uint64, error)
	// LiquidityCustodyBalance is the balance of the custody account that holds
	// the liquidity allocation.
	LiquidityCustodyBalance(ctx context.Context) (uint64, error)
}

// BootstrapReader tells how much of a holder's stake is bootstrap funds. It is
// asked when a reward cannot replace them, to hold back no more than that.
type BootstrapReader interface {
	BootstrapOf(ctx context.Context, holder sdk.AccAddress, role uint32) (uint64, error)
}
