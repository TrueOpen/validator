package keeper

import (
	"context"
	"fmt"

	sdk "github.com/cosmos/cosmos-sdk/types"

	emissiontypes "github.com/TrueOpen/node/x/emission/types"
	hubtypes "github.com/TrueOpen/node/x/hub/types"
	"github.com/TrueOpen/node/x/stakebook/types"
)

// x/emission asks this keeper for these at run time and pays nobody, without an
// error, when one does not fit. A change of either side must fail to compile.
var (
	_ emissiontypes.ValidatorStakeKeeper = Keeper{}
	_ emissiontypes.RewardCompounder     = Keeper{}
)

// operatorLinks are the views the application sets after every keeper exists.
// All copies of one keeper share them.
type operatorLinks struct {
	validators types.ConsensusValidators
	rewards    types.RewardHistory

	checkBootstrapOperator func(ctx context.Context, address string) error
}

// SetBootstrapOperatorCheck sets what refuses a new bootstrap_operator_address, an
// empty one included.
func (k Keeper) SetBootstrapOperatorCheck(check func(ctx context.Context, address string) error) {
	k.links.checkBootstrapOperator = check
}

// CheckBootstrapWiring fails when the app forgot SetBootstrapOperatorCheck.
func (k Keeper) CheckBootstrapWiring() error {
	if k.links == nil || k.links.checkBootstrapOperator == nil {
		return fmt.Errorf("stakebook: SetBootstrapOperatorCheck was not called")
	}
	return nil
}

// SetOperatorLinks connects the validator rules to x/staking, which is only
// read, and to the reward history. Without validators nobody can delegate and no
// validator earns; without rewards no share checkpoint is ever removed.
func (k Keeper) SetOperatorLinks(validators types.ConsensusValidators, rewards types.RewardHistory) {
	k.links.validators, k.links.rewards = validators, rewards
}

// CheckOperatorWiring fails when the app forgot SetOperatorLinks.
func (k Keeper) CheckOperatorWiring() error {
	if k.links == nil || k.links.validators == nil || k.links.rewards == nil {
		return fmt.Errorf("stakebook: SetOperatorLinks was not called")
	}
	return nil
}

func (k Keeper) consensusValidators() (types.ConsensusValidators, error) {
	if k.links.validators == nil {
		return nil, types.ErrNotImplemented.Wrap("the consensus validator set is not connected")
	}
	return k.links.validators, nil
}

// The interfaces below are parts of this keeper and of the hub that are written
// in their own files. Each is looked up when it is needed. All but the voting
// recorder fail closed while the other side is missing.

// operatorBootstrap is the bootstrap book. The calls that change it also write the
// bootstrap field of the holder's stake row, so a caller reads the row after them.
type operatorBootstrap interface {
	ReplaceBootstrapByDeposit(ctx context.Context, holder sdk.AccAddress, role uint32, deposited uint64) (uint64, error)
	freezeBootstrap(ctx context.Context, holder sdk.AccAddress, role uint32, amount uint64) (uint64, error)
	// UsableBootstrapOf leaves out expired funds that wait to be taken back.
	UsableBootstrapOf(ctx context.Context, holder sdk.AccAddress, role uint32) (uint64, error)
	// barFromBootstrap blacklists the address and its key for good and takes back
	// what is left in its slots of every role.
	barFromBootstrap(ctx context.Context, holder sdk.AccAddress, reason string) error
}

// realStakeRecorder keeps the voting power snapshots.
type realStakeRecorder interface {
	onRealStakeChanged(ctx context.Context, holder sdk.AccAddress, source types.VotingPowerSource, validator string, power uint64, shares string) error
}

type securityFund interface {
	CreditSecurityFund(ctx context.Context, amount uint64) error
}

type serviceBondCreditor interface {
	CreditServiceBond(ctx context.Context, holder sdk.AccAddress, amount uint64, sourceModule string) error
}

func (k Keeper) operatorBootstrap() (operatorBootstrap, error) {
	if book, ok := any(k).(operatorBootstrap); ok {
		return book, nil
	}
	return nil, types.ErrNotImplemented.Wrap("the bootstrap book")
}

// recordRealStake tells the voting snapshots the new absolute value of one
// source. It does nothing while the snapshots are not part of the binary.
func (k Keeper) recordRealStake(ctx context.Context, holder string, source types.VotingPowerSource, validator string, power uint64, shares string) error {
	recorder, ok := any(k).(realStakeRecorder)
	if !ok {
		return nil
	}
	address, err := k.addressCodec.StringToBytes(holder)
	if err != nil {
		return err
	}
	return recorder.onRealStakeChanged(ctx, address, source, validator, power, shares)
}

// paySecurityFund moves slashed coins to the fund that takes every slash.
func (k Keeper) paySecurityFund(ctx context.Context, amount uint64) error {
	if amount == 0 {
		return nil
	}
	fund, ok := k.hubKeeper.(securityFund)
	if !ok {
		return types.ErrNotImplemented.Wrap("the security fund")
	}
	if err := k.bankKeeper.SendCoinsFromModuleToModule(ctx, types.ModuleName, hubtypes.SecurityFundModuleName, operatorCoins(amount)); err != nil {
		return err
	}
	return fund.CreditSecurityFund(ctx, amount)
}

func (k Keeper) securityFundAddress() (string, error) {
	return k.addressCodec.BytesToString(k.authKeeper.GetModuleAddress(hubtypes.SecurityFundModuleName))
}
