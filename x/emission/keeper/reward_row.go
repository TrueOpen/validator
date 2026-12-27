package keeper

import (
	"context"
	"errors"
	"fmt"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/internal/blockstep"
	"github.com/TrueOpen/node/x/emission/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	stakebooktypes "github.com/TrueOpen/node/x/stakebook/types"
)

// ForfeitDayReward takes the reward of one day from a payee that is proven to
// have cheated. Before the day matures the part goes to the vault with it and is
// not shared among the others. After that the payee owes what it earned, and its
// next rewards, in any role, pay for it; a day from before
// minted_day_clawback_from_day is refused instead. A validator owes its own part only, never
// that of its delegators. role is INFERENCE, CHECKER, GATEWAY or VALIDATOR; it
// reports whether the payee had such a row. The caller is the code that decided the
// penalty; nothing in this module calls it.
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
	matured := record.Status == types.DayStatus_DAY_STATUS_MATURED
	if matured {
		clawed, err := k.clawsBack(ctx, day)
		if err != nil {
			return false, err
		}
		if !clawed {
			return false, types.ErrDayMatured.Wrapf("day %d", day)
		}
	}
	keys, err := k.payeeRowKeys(ctx, day, address, role)
	if err != nil {
		return false, err
	}
	if matured {
		if len(keys) == 0 { // nothing earned, or expired
			return false, nil
		}
		return true, blockstep.Run(ctx, func(ctx context.Context) error {
			return k.oweDayReward(ctx, day, address, role, ^uint64(0))
		})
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
	err = k.PayeeModels.Walk(ctx, collections.NewSuperPrefixedQuadRange3[uint64, string, uint32, ModelKey](day, payee, uint32(role)),
		func(key collections.Quad[uint64, string, uint32, ModelKey]) (bool, error) {
			keys = append(keys, collections.Join4(day, key.K4(), payee, uint32(role)))
			return false, nil
		})
	return keys, err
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

// touchReward returns the balance row of a matured reward and the part of it
// that has to wait. The first touch writes the row: a forfeited part moves to
// the vault, then the reward replaces bootstrap funds and is compounded.
//
// A part waits when it should replace bootstrap funds and the stake does not
// take it, as while a bond is being withdrawn. It is tried again on every claim,
// and is paid once the bootstrap funds were taken back. The caller drops the row
// unless something else of it is claimed: the first touch then happens again.
// So a row with a claimed and an unclaimed part is one that waits.
func (k Keeper) touchReward(ctx context.Context, record types.DayRecord, payee string, role types.RewardRole) (row types.RewardBalance, waiting uint64, err error) {
	key := collections.Join3(record.Day, payee, uint32(role))
	row, err = k.RewardBalances.Get(ctx, key)
	if err == nil && row.ExpiredAmount == zeroAmount {
		left, err := rewardLeft(row)
		if err != nil || left == 0 {
			return row, 0, err
		}
		taken, err := k.collectDebt(ctx, record.Day, payee, role, left)
		if err != nil {
			return row, 0, err
		}
		if taken != 0 {
			if err := subtractAmount(&row.Amount, taken); err != nil {
				return row, 0, err
			}
			if err := k.RewardBalances.Set(ctx, key, row); err != nil {
				return row, 0, err
			}
			left -= taken
		}
		if left == 0 || row.ClaimedAmount == zeroAmount {
			return row, 0, nil
		}
		used, waiting, err := k.replaceBootstrap(ctx, record.Day, payee, role, left)
		if err != nil || used == 0 {
			return row, waiting, err
		}
		if err := addToAmount(&row.ConvertedAmount, used); err != nil {
			return row, 0, err
		}
		return row, 0, k.RewardBalances.Set(ctx, key, row)
	}
	if err != nil && !errors.Is(err, collections.ErrNotFound) {
		return row, 0, err
	}
	revoked := uint64(0)
	if err == nil { // see revokeReward
		if revoked, err = shared.ParseAmount(row.ExpiredAmount); err != nil {
			return row, 0, err
		}
	}
	sum, err := k.earnedReward(ctx, record.Day, payee, role)
	if err != nil {
		return row, 0, err
	}
	if err := k.forfeitToVault(ctx, record.Day, payee, role, sum.forfeited); err != nil {
		return row, 0, err
	}
	if role == types.RewardRole_REWARD_ROLE_VALIDATOR {
		if err := k.forfeitDelegators(ctx, record, payee); err != nil {
			return row, 0, err
		}
	}
	revoked = min(revoked, sum.amount) // a forfeited reward has nothing left to revoke
	if err := k.noteRevokedBeforeMint(ctx, record.Day, payee, role, sum.amount, revoked); err != nil {
		return row, 0, err
	}
	if err := k.forfeitToVault(ctx, record.Day, payee, role, revoked); err != nil {
		return row, 0, err
	}
	sum.amount -= revoked
	taken, err := k.collectDebt(ctx, record.Day, payee, role, sum.amount)
	if err != nil {
		return row, 0, err
	}
	sum.amount -= taken
	converted, waiting, err := k.replaceBootstrap(ctx, record.Day, payee, role, sum.amount)
	if err != nil {
		return row, 0, err
	}
	compounded := uint64(0)
	if waiting == 0 {
		if compounded, err = k.compoundReward(ctx, payee, role, sum.amount-converted); err != nil {
			return row, 0, err
		}
	}
	row = types.RewardBalance{
		Day: record.Day, PayeeAddress: payee, Role: role, Amount: shared.NewAmount(sum.amount),
		ConvertedAmount: shared.NewAmount(converted), CompoundedAmount: shared.NewAmount(compounded),
		ClaimedAmount: zeroAmount, ExpiredAmount: zeroAmount,
	}
	return row, waiting, k.RewardBalances.Set(ctx, key, row)
}

// replaceBootstrap gives bootstrap funds back for a reward. When the stake
// refuses, used is 0 and waiting is what would have replaced them.
func (k Keeper) replaceBootstrap(ctx context.Context, day uint64, payee string, role types.RewardRole, amount uint64) (used, waiting uint64, err error) {
	if amount == 0 {
		return 0, 0, nil
	}
	holder, stakeRole, err := k.stakeOf(payee, role)
	if err != nil {
		return 0, 0, err
	}
	failure := blockstep.Run(ctx, func(ctx context.Context) error {
		if used, err = k.stakebookKeeper.ReplaceBootstrap(ctx, day, types.ModuleName, holder, stakeRole, amount); err != nil {
			return err
		}
		if used > amount {
			return fmt.Errorf("the stakebook used %d of %d", used, amount)
		}
		return nil
	})
	if failure == nil {
		return used, 0, nil
	}
	sdk.UnwrapSDKContext(ctx).Logger().Info("a reward could not replace bootstrap funds", "module", types.ModuleName, "day", day, "payee", payee, "role", role, "err", failure)
	reader, ok := k.stakebookKeeper.(types.BootstrapReader)
	if !ok {
		return 0, amount, nil
	}
	if failure = blockstep.Run(ctx, func(ctx context.Context) (err error) {
		waiting, err = reader.BootstrapOf(ctx, holder, stakeRole)
		return err
	}); failure != nil {
		return 0, amount, nil
	}
	return 0, min(waiting, amount), nil
}

// compoundReward adds the part the holder chose to its stake. A stake that takes
// nothing, as one being withdrawn, leaves the reward to be claimed.
func (k Keeper) compoundReward(ctx context.Context, payee string, role types.RewardRole, amount uint64) (compounded uint64, err error) {
	compounder, ok := k.stakebookKeeper.(types.RewardCompounder)
	if !ok || amount == 0 {
		return 0, nil
	}
	holder, stakeRole, err := k.stakeOf(payee, role)
	if err != nil {
		return 0, err
	}
	if failure := blockstep.Run(ctx, func(ctx context.Context) (err error) {
		if compounded, err = compounder.CompoundReward(ctx, types.ModuleName, holder, stakeRole, amount); err != nil {
			return err
		}
		if compounded > amount {
			return fmt.Errorf("the stakebook compounded %d of %d", compounded, amount)
		}
		return nil
	}); failure != nil {
		sdk.UnwrapSDKContext(ctx).Logger().Info("a reward could not be compounded", "module", types.ModuleName, "payee", payee, "role", role, "err", failure)
		return 0, nil
	}
	return compounded, nil
}

func (k Keeper) stakeOf(payee string, role types.RewardRole) (sdk.AccAddress, uint32, error) {
	holder, err := k.addressCodec.StringToBytes(payee)
	if err != nil {
		return nil, 0, err
	}
	stakeRole, err := stakeRoleOf(role)
	return holder, stakeRole, err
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
