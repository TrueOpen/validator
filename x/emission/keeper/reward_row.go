package keeper

import (
	"context"
	"errors"
	"fmt"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/emission/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	stakebooktypes "github.com/TrueOpen/node/x/stakebook/types"
)

func matureDay(record types.DayRecord) uint64 {
	return shared.SaturatingAddUint64(record.Day, uint64(record.Params.RewardDelayDays))
}

func expiryDay(record types.DayRecord) uint64 {
	return shared.SaturatingAddUint64(matureDay(record), uint64(record.Params.ClaimExpiryDays))
}

// ForfeitDayReward takes the reward of one closed or running day from a payee
// that is proven to have cheated. The part goes to the vault when the day
// matures and is not shared among the others. role is INFERENCE, CHECKER,
// GATEWAY or VALIDATOR; it reports whether the payee had such a row. The caller
// is the code that decided the penalty; nothing in this module calls it.
func (k Keeper) ForfeitDayReward(ctx context.Context, day uint64, payee sdk.AccAddress, role types.RewardRole) (bool, error) {
	if !k.Enabled(ctx) {
		return false, types.ErrDisabled
	}
	address, err := k.addressCodec.BytesToString(payee)
	if err != nil {
		return false, err
	}
	record, err := k.DayRecords.Get(ctx, day)
	if errors.Is(err, collections.ErrNotFound) {
		return false, types.ErrDayNotFound.Wrapf("day %d", day)
	}
	if err != nil {
		return false, err
	}
	if record.Status == types.DayStatus_DAY_STATUS_MATURED {
		return false, types.ErrDayMatured.Wrapf("day %d", day)
	}
	keys, err := k.payeeRowKeys(ctx, day, address, role)
	if err != nil {
		return false, err
	}
	for _, key := range keys {
		row, err := k.DayPayeeWeights.Get(ctx, key)
		if err != nil {
			return false, err
		}
		row.Forfeited = true
		if err := k.DayPayeeWeights.Set(ctx, key, row); err != nil {
			return false, err
		}
	}
	if role != types.RewardRole_REWARD_ROLE_VALIDATOR || len(keys) == 0 {
		return len(keys) != 0, nil
	}
	reward, err := k.ValidatorDayRewards.Get(ctx, collections.Join(day, address))
	if err != nil {
		return false, err
	}
	reward.Forfeited = true
	return true, k.ValidatorDayRewards.Set(ctx, collections.Join(day, address), reward)
}

// payeeRowKeys lists the weight rows one payee has in one role on a day.
func (k Keeper) payeeRowKeys(ctx context.Context, day uint64, payee string, role types.RewardRole) (keys []collections.Quad[uint64, ModelKey, string, uint32], err error) {
	candidates := []ModelKey{noModel}
	if role != types.RewardRole_REWARD_ROLE_VALIDATOR {
		models, err := k.dayModels(ctx, day)
		if err != nil {
			return nil, err
		}
		candidates = candidates[:0]
		for _, model := range models {
			candidates = append(candidates, modelKey(model.ModelId, model.ProfileVersion))
		}
	}
	for _, model := range candidates {
		key := collections.Join4(day, model, payee, uint32(role))
		has, err := k.DayPayeeWeights.Has(ctx, key)
		if err != nil {
			return nil, err
		}
		if has {
			keys = append(keys, key)
		}
	}
	return keys, nil
}

// earned is what one payee gets of a closed day in one role, and what it lost.
type earned struct {
	amount    uint64
	forfeited uint64
}

func (k Keeper) earnedReward(ctx context.Context, day uint64, payee string, role types.RewardRole) (earned, error) {
	if role == types.RewardRole_REWARD_ROLE_VALIDATOR {
		return k.earnedByValidator(ctx, day, payee)
	}
	keys, err := k.payeeRowKeys(ctx, day, payee, role)
	if err != nil {
		return earned{}, err
	}
	var sum earned
	for _, key := range keys {
		row, err := k.DayPayeeWeights.Get(ctx, key)
		if err != nil {
			return earned{}, err
		}
		model, err := k.DayModelFlows.Get(ctx, collections.Join(day, key.K2()))
		if err != nil {
			return earned{}, err
		}
		share, err := weightShare(model, row)
		if err != nil {
			return earned{}, err
		}
		if row.Forfeited {
			sum.forfeited += share
		} else {
			sum.amount += share
		}
	}
	return sum, nil
}

// earnedByValidator leaves out the delegators' part, which RewardClaimCursor
// pays.
func (k Keeper) earnedByValidator(ctx context.Context, day uint64, payee string) (earned, error) {
	reward, err := k.ValidatorDayRewards.Get(ctx, collections.Join(day, payee))
	if errors.Is(err, collections.ErrNotFound) {
		return earned{}, nil
	}
	if err != nil {
		return earned{}, err
	}
	minted, err := shared.ParseAmount(reward.MintedAmount)
	if err != nil {
		return earned{}, err
	}
	delegators, err := shared.ParseAmount(reward.DelegatorMinted)
	if err != nil {
		return earned{}, err
	}
	if delegators > minted {
		return earned{}, fmt.Errorf("delegators of %s get %d of %d", payee, delegators, minted)
	}
	if reward.Forfeited {
		return earned{forfeited: minted - delegators}, nil
	}
	return earned{amount: minted - delegators}, nil
}

// rewardLeft is what can still be claimed of a row.
func rewardLeft(row types.RewardBalance) (uint64, error) {
	total, err := shared.ParseAmount(row.Amount)
	if err != nil {
		return 0, err
	}
	used := uint64(0)
	for _, part := range []shared.Amount{row.ConvertedAmount, row.CompoundedAmount, row.ClaimedAmount, row.ExpiredAmount} {
		value, err := shared.ParseAmount(part)
		if err != nil {
			return 0, err
		}
		var overflow bool
		if used, overflow = shared.CheckedAddUint64(used, value); overflow {
			return 0, fmt.Errorf("reward parts overflow")
		}
	}
	if used > total {
		return 0, fmt.Errorf("%d of a reward of %d is used", used, total)
	}
	return total - used, nil
}

// stakeRoleOf is the stake a reward replaces bootstrap funds of.
func stakeRoleOf(role types.RewardRole) (uint32, error) {
	switch role {
	case types.RewardRole_REWARD_ROLE_INFERENCE, types.RewardRole_REWARD_ROLE_CHECKER:
		return uint32(stakebooktypes.StakeRole_STAKE_ROLE_GPU), nil
	case types.RewardRole_REWARD_ROLE_VALIDATOR:
		return uint32(stakebooktypes.StakeRole_STAKE_ROLE_VALIDATOR), nil
	case types.RewardRole_REWARD_ROLE_GATEWAY:
		return uint32(stakebooktypes.StakeRole_STAKE_ROLE_GATEWAY), nil
	}
	return 0, fmt.Errorf("reward role %s holds no stake", role)
}

// touchReward returns the balance row of a matured reward. The first touch
// writes it: a forfeited part moves to the vault, then the reward replaces
// bootstrap funds and is compounded. toStake is false once the reward expired.
func (k Keeper) touchReward(ctx context.Context, record types.DayRecord, payee string, role types.RewardRole, toStake bool) (types.RewardBalance, error) {
	key := collections.Join3(record.Day, payee, uint32(role))
	row, err := k.RewardBalances.Get(ctx, key)
	if err == nil || !errors.Is(err, collections.ErrNotFound) {
		return row, err
	}
	sum, err := k.earnedReward(ctx, record.Day, payee, role)
	if err != nil {
		return row, err
	}
	if err := k.forfeitToVault(ctx, record.Day, payee, role, sum.forfeited); err != nil {
		return row, err
	}
	if role == types.RewardRole_REWARD_ROLE_VALIDATOR {
		if err := k.forfeitDelegators(ctx, record, payee); err != nil {
			return row, err
		}
	}
	row = types.RewardBalance{
		Day: record.Day, PayeeAddress: payee, Role: role, Amount: shared.NewAmount(sum.amount),
		ConvertedAmount: zeroAmount, CompoundedAmount: zeroAmount, ClaimedAmount: zeroAmount, ExpiredAmount: zeroAmount,
	}
	if toStake && sum.amount != 0 {
		converted, compounded, err := k.rewardToStake(ctx, record.Day, payee, role, sum.amount)
		if err != nil {
			return row, err
		}
		row.ConvertedAmount, row.CompoundedAmount = shared.NewAmount(converted), shared.NewAmount(compounded)
	}
	return row, k.RewardBalances.Set(ctx, key, row)
}

func (k Keeper) rewardToStake(ctx context.Context, day uint64, payee string, role types.RewardRole, amount uint64) (converted, compounded uint64, err error) {
	holder, err := k.addressCodec.StringToBytes(payee)
	if err != nil {
		return 0, 0, err
	}
	stakeRole, err := stakeRoleOf(role)
	if err != nil {
		return 0, 0, err
	}
	if converted, err = k.stakebookKeeper.ReplaceBootstrap(ctx, day, types.ModuleName, holder, stakeRole, amount); err != nil {
		return 0, 0, err
	}
	if converted > amount {
		return 0, 0, fmt.Errorf("the stakebook used %d of %d", converted, amount)
	}
	compounder, ok := k.stakebookKeeper.(types.RewardCompounder)
	if !ok || converted == amount {
		return converted, 0, nil
	}
	if compounded, err = compounder.CompoundReward(ctx, types.ModuleName, holder, stakeRole, amount-converted); err != nil {
		return 0, 0, err
	}
	if compounded > amount-converted {
		return 0, 0, fmt.Errorf("the stakebook compounded %d of %d", compounded, amount-converted)
	}
	return converted, compounded, nil
}

func (k Keeper) forfeitToVault(ctx context.Context, day uint64, payee string, role types.RewardRole, amount uint64) error {
	if amount == 0 {
		return nil
	}
	if err := k.moveToVault(ctx, types.ModuleName, amount); err != nil {
		return err
	}
	vault, err := k.moduleAddress(types.OverflowVaultModuleName)
	if err != nil {
		return err
	}
	return sdk.UnwrapSDKContext(ctx).EventManager().EmitTypedEvent(&types.EventRewardForfeited{
		Day: day, PayeeAddress: payee, Role: role, Amount: shared.NewAmount(amount), DestinationAddress: vault,
	})
}

// delegatorsForfeit tells whether the delegators of a validator lost the minted
// part of the day with it.
func delegatorsForfeit(record types.DayRecord, reward types.ValidatorDayReward) bool {
	return reward.Forfeited && record.Params.ForfeitDelegatorRewards
}

func (k Keeper) forfeitDelegators(ctx context.Context, record types.DayRecord, validator string) error {
	key := collections.Join(record.Day, validator)
	reward, err := k.ValidatorDayRewards.Get(ctx, key)
	if errors.Is(err, collections.ErrNotFound) || (err == nil && !delegatorsForfeit(record, reward)) {
		return nil
	}
	if err != nil {
		return err
	}
	amount, err := shared.ParseAmount(reward.DelegatorMinted)
	if err != nil {
		return err
	}
	if err := k.forfeitToVault(ctx, record.Day, validator, types.RewardRole_REWARD_ROLE_DELEGATOR, amount); err != nil {
		return err
	}
	// Nothing is left for the expiry to move.
	reward.DelegatorMintedClaimed = reward.DelegatorMinted
	return k.ValidatorDayRewards.Set(ctx, key, reward)
}
