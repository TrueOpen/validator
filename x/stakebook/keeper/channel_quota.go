package keeper

import (
	"context"
	"errors"
	"fmt"

	"cosmossdk.io/collections"
	errorsmod "cosmossdk.io/errors"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/stakebook/types"
)

// dayUsage is a ChannelDayUsage with parsed amounts.
type dayUsage struct {
	channel                 string
	day                     uint64
	used, reserved, highest uint64
}

// free is what quota leaves after the used and reserved amounts. It is zero
// when an unbonding put the quota below them.
func (u dayUsage) free(quota uint64) uint64 {
	taken := u.used + u.reserved
	if taken >= quota {
		return 0
	}
	return quota - taken
}

func parseUsage(row types.ChannelDayUsage) (dayUsage, error) {
	usage := dayUsage{channel: row.ChannelAddress, day: row.Day}
	for _, field := range []struct {
		name   string
		amount shared.Amount
		value  *uint64
	}{
		{"used", row.Used, &usage.used},
		{"reserved", row.Reserved, &usage.reserved},
		{"highest_quota", row.HighestQuota, &usage.highest},
	} {
		value, err := shared.ParseAmount(field.amount)
		if err != nil {
			return dayUsage{}, fmt.Errorf("%s: %w", field.name, err)
		}
		*field.value = value
	}
	if taken, overflow := shared.CheckedAddUint64(usage.used, usage.reserved); overflow || taken > usage.highest {
		return dayUsage{}, errors.New("used plus reserved exceeds highest_quota")
	}
	return usage, nil
}

func (k Keeper) channelUsage(ctx context.Context, channel string, day uint64) (usage dayUsage, found bool, err error) {
	row, err := k.ChannelDayUsages.Get(ctx, collections.Join(channel, day))
	if errors.Is(err, collections.ErrNotFound) {
		return dayUsage{channel: channel, day: day}, false, nil
	}
	if err != nil {
		return dayUsage{}, false, err
	}
	usage, err = parseUsage(row)
	return usage, true, err
}

func (k Keeper) storeUsage(ctx context.Context, usage dayUsage) error {
	return k.setUsage(ctx, types.ChannelDayUsage{
		ChannelAddress: usage.channel, Day: usage.day,
		Used: shared.NewAmount(usage.used), Reserved: shared.NewAmount(usage.reserved), HighestQuota: shared.NewAmount(usage.highest),
	})
}

// channelQuota is the daily quota the stake gives now. Unbonding amounts give
// none.
func (k Keeper) channelQuota(ctx context.Context, stake types.ChannelStake) (uint64, error) {
	real, bootstrap, err := stakeSlots(stake)
	if err != nil {
		return 0, err
	}
	params, err := k.Params.Get(ctx)
	if err != nil {
		return 0, err
	}
	if params.ChannelStakeMultiple == 0 {
		return 0, errorsmod.Wrap(types.ErrInvalidParams, "channel_stake_multiple is zero")
	}
	return (real + bootstrap) / uint64(params.ChannelStakeMultiple), nil
}

func (k Keeper) raiseHighestQuota(ctx context.Context, channel string, quota uint64) error {
	day, err := utcDay(ctx)
	if err != nil {
		return err
	}
	usage, _, err := k.channelUsage(ctx, channel, day)
	if err != nil || quota <= usage.highest {
		return err
	}
	usage.highest = quota
	return k.storeUsage(ctx, usage)
}

// ChannelFeeRates returns the protocol fee rates in force, in basis points. An
// order freezes both when it is admitted.
func (k Keeper) ChannelFeeRates(ctx context.Context) (inQuotaBps, overQuotaBps uint32, err error) {
	params, err := k.Params.Get(ctx)
	return params.FeeInQuotaBps, params.FeeOverQuotaBps, err
}

// ReserveQuota holds up to amount of the quota of the payer's channel for one
// order. day must be the current UTC day. It returns the channel in force, empty
// for none, and the part it holds, which may be zero; the rest of the order is
// over the quota.
func (k Keeper) ReserveQuota(ctx context.Context, payer string, day, amount uint64) (channel string, reserved uint64, err error) {
	if !k.Enabled(ctx) {
		return "", 0, nil
	}
	today, err := utcDay(ctx)
	if err != nil {
		return "", 0, err
	}
	if day != today {
		return "", 0, errorsmod.Wrapf(types.ErrInvalidQuota, "day %d is not the current day %d", day, today)
	}
	binding, found, err := k.payerBinding(ctx, payer)
	if err != nil || !found {
		return "", 0, err
	}
	if channel = channelInForce(binding, day); channel == "" {
		return "", 0, nil
	}
	stake, err := k.channelStake(ctx, channel)
	if err != nil {
		return "", 0, err
	}
	quota, err := k.channelQuota(ctx, stake)
	if err != nil {
		return "", 0, err
	}
	usage, _, err := k.channelUsage(ctx, channel, day)
	if err != nil {
		return "", 0, err
	}
	if reserved = min(amount, usage.free(quota)); reserved == 0 {
		return channel, 0, nil
	}
	usage.reserved += reserved
	usage.highest = max(usage.highest, quota)
	return channel, reserved, k.storeUsage(ctx, usage)
}

// SettleQuota ends a reservation of ReserveQuota. used stays counted and the
// rest is free again on the day of the reservation only; it never adds to a
// later day. A day that is no longer kept needs no change.
func (k Keeper) SettleQuota(ctx context.Context, channel string, day, reserved, used uint64) error {
	_, _, err := k.settleQuota(ctx, channel, day, reserved, used)
	return err
}

// ReleaseQuota ends a reservation of an order that used nothing.
func (k Keeper) ReleaseQuota(ctx context.Context, channel string, day, reserved uint64) error {
	return k.SettleQuota(ctx, channel, day, reserved, 0)
}

// SettleOrderQuota is SettleQuota for a settled order. It also emits
// EventChannelQuotaUsed, which names the payer and the task.
func (k Keeper) SettleOrderQuota(ctx context.Context, payer string, taskID []byte, channel string, day, reserved, used uint64) error {
	usage, found, err := k.settleQuota(ctx, channel, day, reserved, used)
	if err != nil || !found || used == 0 {
		return err
	}
	return emit(ctx, &types.EventChannelQuotaUsed{
		ChannelAddress: channel, PayerAddress: payer, Day: day, TaskId: taskID,
		Amount: shared.NewAmount(used), Used: shared.NewAmount(usage.used), Quota: shared.NewAmount(usage.highest),
	})
}

func (k Keeper) settleQuota(ctx context.Context, channel string, day, reserved, used uint64) (usage dayUsage, found bool, err error) {
	if used > reserved {
		return dayUsage{}, false, errorsmod.Wrapf(types.ErrInvalidQuota, "used %d exceeds the reserved %d", used, reserved)
	}
	if reserved == 0 {
		return dayUsage{}, false, nil
	}
	today, err := utcDay(ctx)
	if err != nil {
		return dayUsage{}, false, err
	}
	usage, found, err = k.channelUsage(ctx, channel, day)
	if err != nil {
		return dayUsage{}, false, err
	}
	if !found && day < today && today-day > 1 {
		return dayUsage{}, false, nil
	}
	if usage.reserved < reserved {
		return dayUsage{}, false, errorsmod.Wrapf(types.ErrInvalidQuota, "channel %s has %d reserved on day %d, not %d", channel, usage.reserved, day, reserved)
	}
	usage.reserved -= reserved
	usage.used += used
	return usage, true, k.storeUsage(ctx, usage)
}
