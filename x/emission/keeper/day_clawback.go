package keeper

import (
	"context"
	"errors"
	"fmt"

	"cosmossdk.io/collections"
	storetypes "cosmossdk.io/store/types"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/emission/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// What a payee can owe for one day in one role is what it earned that day and no
// more, whatever orders are revoked and however often the day is forfeited.
// DayClawback counts it. Its row is made by the first debt of the day, or by the
// first claim when part of the reward was revoked before the mint: from then on
// nothing else tells how much that was.

// clawsBack reports a day whose minted rewards can be taken back. Of an older day
// nothing tells how much was taken from it before the rule was there.
func (k Keeper) clawsBack(ctx context.Context, day uint64) (bool, error) {
	params, err := k.currentParams(ctx)
	return params.MintedDayClawbackFromDay != 0 && day >= params.MintedDayClawbackFromDay, err
}

// currentParams reads the parameters to tell whether a rule is in force. It is not
// metered: a transaction costs the same gas as before while the rule is not.
func (k Keeper) currentParams(ctx context.Context) (types.EmissionParamsV1, error) {
	return k.Params.Get(unmetered(ctx))
}

func unmetered(ctx context.Context) context.Context {
	return sdk.UnwrapSDKContext(ctx).WithGasMeter(storetypes.NewInfiniteGasMeter())
}

// countsClawback reports a day of a payee whose debts are counted: the rule applies to
// it, or did when something was taken back. A day that has its row keeps it when the
// rule is moved or taken away.
func (k Keeper) countsClawback(ctx context.Context, day uint64, payee string, role types.RewardRole) (bool, error) {
	if clawed, err := k.clawsBack(ctx, day); err != nil || clawed {
		return clawed, err
	}
	return k.DayClawbacks.Has(unmetered(ctx), collections.Join3(day, payee, uint32(role)))
}

func (k Keeper) dayClawback(ctx context.Context, day uint64, payee string, role types.RewardRole) (types.DayClawback, error) {
	row, err := k.DayClawbacks.Get(ctx, collections.Join3(day, payee, uint32(role)))
	if err == nil || !errors.Is(err, collections.ErrNotFound) {
		return row, err
	}
	sum, err := k.earnedReward(ctx, day, payee, role)
	if err != nil {
		return row, err
	}
	revoked, err := k.revokedPart(ctx, day, payee, role)
	return types.DayClawback{
		Day: day, PayeeAddress: payee, Role: role,
		Earned: shared.NewAmount(sum.amount), RevokedBeforeMint: shared.NewAmount(min(revoked, sum.amount)), Owed: zeroAmount,
	}, err
}

// noteRevokedBeforeMint keeps what was revoked of a reward when its balance row is
// about to forget it.
func (k Keeper) noteRevokedBeforeMint(ctx context.Context, day uint64, payee string, role types.RewardRole, earned, revoked uint64) error {
	if revoked == 0 {
		return nil
	}
	if clawed, err := k.clawsBack(ctx, day); err != nil || !clawed {
		return err
	}
	key := collections.Join3(day, payee, uint32(role))
	if has, err := k.DayClawbacks.Has(ctx, key); err != nil || has {
		return err
	}
	return k.DayClawbacks.Set(ctx, key, types.DayClawback{
		Day: day, PayeeAddress: payee, Role: role,
		Earned: shared.NewAmount(earned), RevokedBeforeMint: shared.NewAmount(revoked), Owed: zeroAmount,
	})
}

// oweDayReward books up to amount of a matured day's reward as a debt of its payee.
func (k Keeper) oweDayReward(ctx context.Context, day uint64, payee string, role types.RewardRole, amount uint64) error {
	row, err := k.dayClawback(ctx, day, payee, role)
	if err != nil {
		return err
	}
	left, err := row.Left()
	if err != nil {
		return err
	}
	amount = min(amount, left)
	if amount == 0 {
		return nil
	}
	if err := addToAmount(&row.Owed, amount); err != nil {
		return err
	}
	if err := k.DayClawbacks.Set(ctx, collections.Join3(day, payee, uint32(role)), row); err != nil {
		return err
	}
	return k.addDebt(ctx, day, payee, amount)
}

func (k Keeper) addDebt(ctx context.Context, day uint64, payee string, amount uint64) error {
	debt, err := k.rewardDebt(ctx, payee)
	if err != nil {
		return err
	}
	total, overflow := shared.CheckedAddUint64(debt, amount)
	if overflow {
		return fmt.Errorf("the debt of %s overflows", payee)
	}
	return k.setDebt(ctx, day, payee, amount, 0, total)
}
