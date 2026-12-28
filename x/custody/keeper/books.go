package keeper

import (
	"context"
	"errors"
	"fmt"

	"cosmossdk.io/collections"
	sdkmath "cosmossdk.io/math"
	storetypes "cosmossdk.io/store/types"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/custody/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

const secondsPerDay = 24 * 60 * 60

// BookTransfer is installed in x/bank as a send restriction, the one place every
// transfer passes, a plain MsgSend included. It refuses nothing: it adds the
// business denom that enters or leaves a custody account to CustodyTotals. Nothing
// reads the totals to decide on a payment, so a wrong total can never lock funds.
//
// The bank calls it before it moves the coins. If the move then fails, the
// caller's transaction or cache context drops the booking with everything else.
// A transfer between other accounts costs no more gas than it did without this module.
func (k Keeper) BookTransfer(ctx context.Context, from, to sdk.AccAddress, coins sdk.Coins) (sdk.AccAddress, error) {
	if coins.Empty() || from.Equals(to) {
		return to, nil
	}
	free := sdk.WrapSDKContext(sdk.UnwrapSDKContext(ctx).WithGasMeter(storetypes.NewInfiniteGasMeter()))
	for _, side := range []struct {
		account sdk.AccAddress
		sends   bool
	}{{from, true}, {to, false}} {
		id, err := k.CustodyByAddress.Get(free, side.account)
		if errors.Is(err, collections.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		amount := coins.AmountOf(k.denom(ctx))
		if !amount.IsPositive() || !amount.IsUint64() {
			continue
		}
		received, paid := amount.Uint64(), uint64(0)
		if side.sends {
			received, paid = paid, received
		}
		if err := k.book(ctx, id, received, paid); err != nil {
			return nil, err
		}
	}
	return to, nil
}

func (k Keeper) book(ctx context.Context, id, received, paid uint64) error {
	totals, err := k.totals(ctx, id)
	if err != nil {
		return err
	}
	if totals.Received, err = addSaturating(totals.Received, received); err != nil {
		return err
	}
	if totals.Paid, err = addSaturating(totals.Paid, paid); err != nil {
		return err
	}
	return k.Totals.Set(ctx, id, totals)
}

// CheckTotals compares every balance with received minus paid. It is a
// diagnostic: a difference is a reason to look, never one to stop a block or a
// payment.
func (k Keeper) CheckTotals(ctx context.Context) error {
	return k.Custodies.Walk(ctx, nil, func(id uint64, _ types.Custody) (bool, error) {
		totals, err := k.totals(ctx, id)
		if err != nil {
			return true, err
		}
		received, err := shared.ParseAmount(totals.Received)
		if err != nil {
			return true, err
		}
		paid, err := shared.ParseAmount(totals.Paid)
		if err != nil {
			return true, err
		}
		balance := k.balance(ctx, id)
		if booked := sdkmath.NewIntFromUint64(received).Sub(sdkmath.NewIntFromUint64(paid)); !balance.Equal(booked) {
			return true, fmt.Errorf("custody %d holds %s but its totals say %s", id, balance, booked)
		}
		return false, nil
	})
}

func (k Keeper) balance(ctx context.Context, id uint64) sdkmath.Int {
	return k.deps.Bank.GetBalance(ctx, types.CustodyAddress(id), k.denom(ctx)).Amount
}

func (k Keeper) totals(ctx context.Context, id uint64) (types.CustodyTotals, error) {
	totals, err := k.Totals.Get(ctx, id)
	if errors.Is(err, collections.ErrNotFound) {
		return types.CustodyTotals{CustodyId: id, Received: shared.NewAmount(0), Paid: shared.NewAmount(0)}, nil
	}
	return totals, err
}

// today is the usage row of the current UTC day, empty when nothing left the
// account yet.
func (k Keeper) today(ctx context.Context, id uint64) (types.CustodyDayUsage, error) {
	now, err := unixTime(ctx)
	if err != nil {
		return types.CustodyDayUsage{}, err
	}
	day := now / secondsPerDay
	usage, err := k.DayUsages.Get(ctx, collections.Join(id, day))
	if errors.Is(err, collections.ErrNotFound) {
		return types.CustodyDayUsage{CustodyId: id, Day: day, NormalUsed: shared.NewAmount(0), HotUsed: shared.NewAmount(0)}, nil
	}
	return usage, err
}

// pay sends coins out of the account and counts them on the current day.
func (k Keeper) pay(ctx context.Context, id uint64, recipient string, amount uint64, hot bool) error {
	to, err := types.ParseAddress("recipient_address", recipient)
	if err != nil {
		return types.ErrInvalidAction.Wrap(err.Error())
	}
	if k.deps.Bank.BlockedAddr(to) {
		return types.ErrRecipientForbidden.Wrap(recipient)
	}
	coins := sdk.NewCoins(sdk.NewCoin(k.denom(ctx), sdkmath.NewIntFromUint64(amount)))
	if err := k.deps.Bank.SendCoins(ctx, types.CustodyAddress(id), to, coins); err != nil {
		return err
	}
	usage, err := k.today(ctx, id)
	if err != nil {
		return err
	}
	used := &usage.NormalUsed
	if hot {
		used = &usage.HotUsed
	}
	if *used, err = addSaturating(*used, amount); err != nil {
		return err
	}
	return k.DayUsages.Set(ctx, collections.Join(id, usage.Day), usage)
}

// addSaturating cannot fail on size: the sums only limit and describe, and a
// counter must not be able to block an account.
func addSaturating(total shared.Amount, amount uint64) (shared.Amount, error) {
	value, err := shared.ParseAmount(total)
	if err != nil {
		return total, err
	}
	return shared.NewAmount(shared.SaturatingAddUint64(value, amount)), nil
}

// fits reports whether amount is within what used leaves of limit.
func fits(limit, used shared.Amount, amount uint64) (remaining uint64, ok bool, err error) {
	limitValue, err := shared.ParseAmount(limit)
	if err != nil {
		return 0, false, err
	}
	usedValue, err := shared.ParseAmount(used)
	if err != nil {
		return 0, false, err
	}
	if usedValue > limitValue || amount > limitValue-usedValue {
		return 0, false, nil
	}
	return limitValue - usedValue - amount, true, nil
}
