package keeper

import (
	"context"
	"errors"
	"fmt"

	"cosmossdk.io/collections"
	errorsmod "cosmossdk.io/errors"
	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/stakebook/types"
)

const (
	secondsPerDay = uint64(86_400)

	// maxChannelUnbondings bounds one channel's row. Only the channel itself adds
	// entries, and matured ones leave with the next withdrawal.
	maxChannelUnbondings = 100
)

// blockedAddresses is the part of x/bank that knows which accounts nobody can
// sign for.
type blockedAddresses interface {
	BlockedAddr(addr sdk.AccAddress) bool
}

func blockTime(ctx context.Context) (uint64, error) {
	seconds := sdk.UnwrapSDKContext(ctx).BlockTime().Unix()
	if seconds < 0 {
		return 0, fmt.Errorf("block time %d is before 1970", seconds)
	}
	return uint64(seconds), nil
}

func utcDay(ctx context.Context) (uint64, error) {
	now, err := blockTime(ctx)
	return now / secondsPerDay, err
}

// address returns the bytes of a canonical address.
func (k Keeper) address(field, value string) (sdk.AccAddress, error) {
	raw, _, err := shared.CanonicalAddress(k.addressCodec, field, value)
	if err != nil {
		return nil, errorsmod.Wrap(types.ErrInvalidAddress, err.Error())
	}
	return raw, nil
}

func positiveAmount(amount shared.Amount) (uint64, error) {
	value, err := shared.ParseAmount(amount)
	if err != nil {
		return 0, errorsmod.Wrap(types.ErrInvalidStakeAmount, err.Error())
	}
	if value == 0 {
		return 0, errorsmod.Wrap(types.ErrInvalidStakeAmount, "amount must be positive")
	}
	return value, nil
}

func nativeCoins(amount uint64) sdk.Coins {
	return sdk.NewCoins(sdk.NewCoin(shared.NativeDenom, sdkmath.NewIntFromUint64(amount)))
}

// stakeSlots returns the real and the bootstrap stake; their sum fits uint64.
func stakeSlots(stake types.ChannelStake) (real, bootstrap uint64, err error) {
	if real, err = shared.ParseAmount(stake.Real); err != nil {
		return 0, 0, fmt.Errorf("real: %w", err)
	}
	if bootstrap, err = shared.ParseAmount(stake.Bootstrap); err != nil {
		return 0, 0, fmt.Errorf("bootstrap: %w", err)
	}
	if _, overflow := shared.CheckedAddUint64(real, bootstrap); overflow {
		return 0, 0, errorsmod.Wrap(types.ErrInvalidStakeAmount, "stake exceeds uint64")
	}
	return real, bootstrap, nil
}

// channelStake returns the channel's stake, which is empty for an address
// that never had one.
func (k Keeper) channelStake(ctx context.Context, channel string) (types.ChannelStake, error) {
	stake, err := k.ChannelStakes.Get(ctx, channel)
	if errors.Is(err, collections.ErrNotFound) {
		return types.ChannelStake{ChannelAddress: channel, Real: shared.NewAmount(0), Bootstrap: shared.NewAmount(0)}, nil
	}
	return stake, err
}

// storeChannelStake makes every change of a channel's real or bootstrap stake. It
// records the day's highest quota from the stake before and after the change and
// reports a changed real stake to the voting snapshots.
func (k Keeper) storeChannelStake(ctx context.Context, before, after types.ChannelStake) error {
	quotaBefore, err := k.channelQuota(ctx, before)
	if err != nil {
		return err
	}
	quotaAfter, err := k.channelQuota(ctx, after)
	if err != nil {
		return err
	}
	if quotaBefore != quotaAfter {
		if err := k.raiseHighestQuota(ctx, after.ChannelAddress, max(quotaBefore, quotaAfter)); err != nil {
			return err
		}
	}
	realBefore, _, err := stakeSlots(before)
	if err != nil {
		return err
	}
	real, _, err := stakeSlots(after)
	if err != nil {
		return err
	}
	if err := k.writeChannelStake(ctx, after); err != nil || real == realBefore {
		return err
	}
	return k.recordChannelPower(ctx, after.ChannelAddress, real)
}

// channelPowerRecorder is the voting snapshots' side of a stake change. It takes
// the new absolute value, without bootstrap funds and unbonding amounts.
type channelPowerRecorder interface {
	onRealStakeChanged(ctx context.Context, holder sdk.AccAddress, source types.VotingPowerSource, validator string, power uint64, shares string) error
}

// recordChannelPower looks the method up because the voting change adds it to
// Keeper. While the binary has no snapshots there is nothing to record.
func (k Keeper) recordChannelPower(ctx context.Context, channel string, real uint64) error {
	recorder, ok := any(k).(channelPowerRecorder)
	if !ok {
		return nil
	}
	holder, err := k.address("channel_address", channel)
	if err != nil {
		return err
	}
	return recorder.onRealStakeChanged(ctx, holder, types.VotingPowerSource_VOTING_POWER_SOURCE_CHANNEL, "", real, "")
}

// setChannelBootstrap writes the bootstrap part of a channel's stake. The
// bootstrap book must call it for every change of a CHANNEL slot, so that the
// quota follows the slot.
func (k Keeper) setChannelBootstrap(ctx context.Context, channel string, amount uint64) error {
	before, err := k.channelStake(ctx, channel)
	if err != nil {
		return err
	}
	after := before
	after.Bootstrap = shared.NewAmount(amount)
	return k.storeChannelStake(ctx, before, after)
}

// bootstrapReplacer is the bootstrap book's side of a deposit. It returns to the
// pool the bootstrap funds a deposit replaces, at most deposited, lowers the
// holder's stake row by the same amount and reports how much that was.
type bootstrapReplacer interface {
	ReplaceBootstrapByDeposit(ctx context.Context, holder sdk.AccAddress, role uint32, deposited uint64) (uint64, error)
}

// replaceChannelBootstrap looks the method up because the bootstrap change adds
// it to Keeper; until then a deposit onto bootstrap funds is refused.
func (k Keeper) replaceChannelBootstrap(ctx context.Context, channel string, deposited uint64) (uint64, error) {
	replacer, ok := any(k).(bootstrapReplacer)
	if !ok {
		return 0, errorsmod.Wrap(types.ErrNotImplemented, "replace bootstrap funds by a deposit")
	}
	holder, err := k.address("channel_address", channel)
	if err != nil {
		return 0, err
	}
	return replacer.ReplaceBootstrapByDeposit(ctx, holder, uint32(types.StakeRole_STAKE_ROLE_CHANNEL), deposited)
}

// refuseCustody rejects a custody account, which has no way to unbond, so its
// stake could never leave. Without the custody reader every deposit is refused.
func (k Keeper) refuseCustody(ctx context.Context, field string, addr sdk.AccAddress) error {
	if k.votingWiring.custody == nil {
		return errorsmod.Wrap(types.ErrNotImplemented, "the custody accounts are not connected")
	}
	custody, err := k.votingWiring.custody.IsCustodyAccount(ctx, addr)
	if err != nil {
		return err
	}
	if custody {
		return errorsmod.Wrapf(types.ErrInvalidAddress, "%s is a custody account and cannot unbond", field)
	}
	return nil
}

// depositChannelStake moves the depositor's coins into the channel's slot.
func (k Keeper) depositChannelStake(ctx context.Context, depositor sdk.AccAddress, depositorAddress, channel string, amount uint64) (*types.MsgDepositRealStakeResponse, error) {
	if channel == "" {
		channel = depositorAddress
	}
	if channel != depositorAddress {
		holder, err := k.address("beneficiary_address", channel)
		if err != nil {
			return nil, err
		}
		// Nobody can sign for a module account, so its stake could never leave.
		blocked, ok := k.bankKeeper.(blockedAddresses)
		if !ok {
			return nil, errorsmod.Wrap(types.ErrNotImplemented, "the bank keeper cannot check the beneficiary")
		}
		if blocked.BlockedAddr(holder) {
			return nil, errorsmod.Wrapf(types.ErrInvalidAddress, "beneficiary_address %s cannot hold stake", channel)
		}
		if err := k.refuseCustody(ctx, "beneficiary_address", holder); err != nil {
			return nil, err
		}
	}
	before, err := k.channelStake(ctx, channel)
	if err != nil {
		return nil, err
	}
	_, bootstrap, err := stakeSlots(before)
	if err != nil {
		return nil, err
	}
	replaced := uint64(0)
	if bootstrap > 0 {
		if replaced, err = k.replaceChannelBootstrap(ctx, channel, amount); err != nil {
			return nil, err
		}
		// The bootstrap book has lowered the row.
		if before, err = k.channelStake(ctx, channel); err != nil {
			return nil, err
		}
	}
	real, left, err := stakeSlots(before)
	if err != nil {
		return nil, err
	}
	if replaced > amount || replaced > bootstrap || left != bootstrap-replaced {
		return nil, errorsmod.Wrap(types.ErrInvalidStakeAmount, "the replaced bootstrap funds do not match the stake row")
	}
	real, overflow := shared.CheckedAddUint64(real, amount)
	if overflow {
		return nil, errorsmod.Wrap(types.ErrInvalidStakeAmount, "stake exceeds uint64")
	}
	if err := k.bankKeeper.SendCoinsFromAccountToModule(ctx, depositor, types.ModuleName, nativeCoins(amount)); err != nil {
		return nil, err
	}
	after := before
	after.Real = shared.NewAmount(real)
	if err := k.storeChannelStake(ctx, before, after); err != nil {
		return nil, err
	}
	custody, err := k.stakeAccount()
	if err != nil {
		return nil, err
	}
	if err := emit(ctx, &types.EventRealStakeDeposited{
		DepositorAddress: depositorAddress, HolderAddress: channel, Role: types.StakeRole_STAKE_ROLE_CHANNEL,
		Amount: shared.NewAmount(amount), DestinationAddress: custody,
	}); err != nil {
		return nil, err
	}
	return &types.MsgDepositRealStakeResponse{
		Real: after.Real, Bootstrap: after.Bootstrap, BootstrapReplaced: shared.NewAmount(replaced),
		Status: shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED,
	}, nil
}

// requestChannelUnbond moves real stake into a new unbonding entry. The quota
// falls at once; what the day already used or reserved stays.
func (k Keeper) requestChannelUnbond(ctx context.Context, channel string, amount uint64) (id, matureTime uint64, err error) {
	before, err := k.channelStake(ctx, channel)
	if err != nil {
		return 0, 0, err
	}
	real, _, err := stakeSlots(before)
	if err != nil {
		return 0, 0, err
	}
	if amount > real {
		return 0, 0, errorsmod.Wrapf(types.ErrInsufficientStake, "the channel has %d uto1 of real stake", real)
	}
	if len(before.Unbonding) >= maxChannelUnbondings {
		return 0, 0, errorsmod.Wrapf(types.ErrTooManyUnbondings, "at most %d; withdraw the matured ones first", maxChannelUnbondings)
	}
	now, err := blockTime(ctx)
	if err != nil {
		return 0, 0, err
	}
	params, err := k.Params.Get(ctx)
	if err != nil {
		return 0, 0, err
	}
	if id, err = k.takeUnbondingID(ctx); err != nil {
		return 0, 0, err
	}
	matureTime = now + uint64(params.ChannelUnbondDays)*secondsPerDay
	after := before
	after.Real = shared.NewAmount(real - amount)
	after.Unbonding = append(append([]types.UnbondingEntry{}, before.Unbonding...),
		types.UnbondingEntry{Id: id, Amount: shared.NewAmount(amount), StartTime: now, MatureTime: matureTime})
	if err := k.storeChannelStake(ctx, before, after); err != nil {
		return 0, 0, err
	}
	return id, matureTime, k.ChannelUnbondQueue.Set(ctx, collections.Join(matureTime, id), channel)
}

// takeUnbondingID returns the next id shared by every unbonding entry and
// redelegation.
func (k Keeper) takeUnbondingID(ctx context.Context) (uint64, error) {
	id, err := k.NextUnbondingID.Get(ctx)
	if err != nil {
		return 0, err
	}
	next, overflow := shared.CheckedAddUint64(id, 1)
	if overflow {
		return 0, errors.New("unbonding ids are used up")
	}
	return id, k.NextUnbondingID.Set(ctx, next)
}

// withdrawChannelUnbonded removes the matured entries and returns their sum. The
// caller pays it. An entry that cannot be read stays and does not hold back the
// others; it is an error only when nothing else is due.
func (k Keeper) withdrawChannelUnbonded(ctx context.Context, channel string) (amount uint64, entries uint32, err error) {
	stake, err := k.channelStake(ctx, channel)
	if err != nil {
		return 0, 0, err
	}
	now, err := blockTime(ctx)
	if err != nil {
		return 0, 0, err
	}
	var kept []types.UnbondingEntry
	var bad error
	for _, entry := range stake.Unbonding {
		if entry.MatureTime > now {
			kept = append(kept, entry)
			continue
		}
		value, err := shared.ParseAmount(entry.Amount)
		if err != nil {
			reportChannelRow(ctx, "withdraw unbonded", fmt.Sprintf("%s/%d", channel, entry.Id), err)
			bad = errors.Join(bad, fmt.Errorf("unbonding entry %d: %w", entry.Id, err))
			kept = append(kept, entry)
			continue
		}
		sum, overflow := shared.CheckedAddUint64(amount, value)
		if overflow {
			kept = append(kept, entry) // the next withdrawal pays it
			continue
		}
		amount, entries = sum, entries+1
		if err := k.ChannelUnbondQueue.Remove(ctx, collections.Join(entry.MatureTime, entry.Id)); err != nil {
			return 0, 0, err
		}
	}
	if entries == 0 {
		return 0, 0, bad
	}
	// The stake itself does not change, so neither does the quota, and the
	// matured money can leave even when the stake cannot be read.
	stake.Unbonding = kept
	return amount, entries, k.writeChannelStake(ctx, stake)
}

// writeChannelStake stores the row, or removes one that holds nothing.
func (k Keeper) writeChannelStake(ctx context.Context, stake types.ChannelStake) error {
	real, bootstrap, err := stakeSlots(stake)
	if err == nil && real == 0 && bootstrap == 0 && len(stake.Unbonding) == 0 {
		return k.ChannelStakes.Remove(ctx, stake.ChannelAddress)
	}
	return k.ChannelStakes.Set(ctx, stake.ChannelAddress, stake)
}

// stakeAccount is the address that holds every real stake of this module.
func (k Keeper) stakeAccount() (string, error) {
	return k.addressCodec.BytesToString(k.authKeeper.GetModuleAddress(types.ModuleName))
}
