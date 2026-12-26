package keeper

import (
	"bytes"
	"context"
	"errors"

	"cosmossdk.io/collections"
	errorsmod "cosmossdk.io/errors"
	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/emission/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// ClaimVestedFor pays beneficiary what the grant has released and not yet paid,
// and returns that amount. Nothing to pay is not an error: it returns zero and
// writes nothing.
func (k Keeper) ClaimVestedFor(ctx context.Context, beneficiary sdk.AccAddress, grantID uint64) (uint64, error) {
	grant, err := k.vestingGrantOf(ctx, beneficiary, grantID)
	if err != nil {
		return 0, err
	}
	terms, released, err := grant.Schedule()
	if err != nil {
		return 0, err
	}
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	amount, err := terms.Claimable(released, sdkCtx.BlockTime().Unix())
	if err != nil || amount == 0 {
		return 0, err
	}
	// Cached, so that a caller that survives the error keeps the grant and the
	// account balance in step.
	cacheCtx, write := sdkCtx.CacheContext()
	if _, err := k.payVested(cacheCtx, grant, beneficiary, released, amount); err != nil {
		return 0, err
	}
	write()
	return amount, nil
}

// payVested pays amount of the grant to its beneficiary and stores the result.
func (k Keeper) payVested(ctx sdk.Context, grant types.VestingGrant, beneficiary sdk.AccAddress, released, amount uint64) (types.VestingGrant, error) {
	source, err := k.addressCodec.BytesToString(k.authKeeper.GetModuleAddress(types.VestingModuleName))
	if err != nil {
		return grant, err
	}
	grant.Released = shared.NewAmount(released + amount)
	if err := k.VestingGrants.Set(ctx, grant.Id, grant); err != nil {
		return grant, err
	}
	coins := sdk.NewCoins(sdk.NewCoin(types.NativeDenom, sdkmath.NewIntFromUint64(amount)))
	if err := k.bankKeeper.SendCoinsFromModuleToAccount(ctx, types.VestingModuleName, beneficiary, coins); err != nil {
		return grant, err
	}
	return grant, ctx.EventManager().EmitTypedEvent(&types.EventVestingReleased{
		GrantId: grant.Id, BeneficiaryAddress: grant.BeneficiaryAddress,
		Amount: shared.NewAmount(amount), Released: grant.Released, SourceAddress: source,
	})
}

// ProposeBeneficiaryFor is the first step of moving a grant to next. next may
// accept once the waiting period has passed and until the proposal expires;
// before that, beneficiary keeps every right. A proposal replaces an earlier
// one and starts a new waiting period, except that repeating a live proposal
// changes nothing. Naming the current beneficiary withdraws the proposal.
func (k Keeper) ProposeBeneficiaryFor(ctx context.Context, beneficiary sdk.AccAddress, grantID uint64, next sdk.AccAddress) error {
	grant, err := k.vestingGrantOf(ctx, beneficiary, grantID)
	if err != nil {
		return err
	}
	nextAddress, err := k.beneficiaryString(next)
	if err != nil {
		return err
	}
	now := uint64(sdk.UnwrapSDKContext(ctx).BlockTime().Unix())
	if nextAddress == grant.BeneficiaryAddress {
		if grant.PendingBeneficiaryAddress == "" {
			return nil
		}
		grant.PendingBeneficiaryAddress = ""
		if err := k.BeneficiaryChanges.Remove(ctx, grantID); err != nil {
			return err
		}
	} else {
		if grant.PendingBeneficiaryAddress == nextAddress {
			times, err := k.BeneficiaryChanges.Get(ctx, grantID)
			if err != nil {
				return err
			}
			if now < times.K2() {
				return nil
			}
		}
		window, err := k.beneficiaryChangeWindow(ctx)
		if err != nil {
			return err
		}
		grant.PendingBeneficiaryAddress = nextAddress
		// The times are fixed here: a later parameter change does not shorten
		// the notice the beneficiary was given.
		if err := k.BeneficiaryChanges.Set(ctx, grantID, collections.Join(now+window.K1(), now+window.K2())); err != nil {
			return err
		}
	}
	if err := k.VestingGrants.Set(ctx, grantID, grant); err != nil {
		return err
	}
	return sdk.UnwrapSDKContext(ctx).EventManager().EmitTypedEvent(&types.EventBeneficiaryProposed{
		GrantId: grantID, BeneficiaryAddress: grant.BeneficiaryAddress, NewBeneficiaryAddress: nextAddress,
	})
}

// AcceptBeneficiaryFor is the second step, taken by next. What vested up to the
// end of the waiting period is paid to the old beneficiary first; next receives
// everything after that.
func (k Keeper) AcceptBeneficiaryFor(ctx context.Context, next sdk.AccAddress, grantID uint64) error {
	grant, err := k.vestingGrant(ctx, grantID)
	if err != nil {
		return err
	}
	nextAddress, err := k.beneficiaryString(next)
	if err != nil {
		return err
	}
	if grant.PendingBeneficiaryAddress != nextAddress {
		return errorsmod.Wrapf(types.ErrNotPendingBeneficiary, "grant %d", grantID)
	}
	times, err := k.BeneficiaryChanges.Get(ctx, grantID)
	if err != nil {
		return err
	}
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	now := uint64(sdkCtx.BlockTime().Unix())
	if now < times.K1() {
		return errorsmod.Wrapf(types.ErrBeneficiaryChangeWaiting, "grant %d can be accepted from %d", grantID, times.K1())
	}
	if now >= times.K2() {
		return errorsmod.Wrapf(types.ErrBeneficiaryChangeExpired, "grant %d expired at %d", grantID, times.K2())
	}
	previousAddress := grant.BeneficiaryAddress
	previous, err := k.addressCodec.StringToBytes(previousAddress)
	if err != nil {
		return err
	}
	terms, released, err := grant.Schedule()
	if err != nil {
		return err
	}
	vested, err := terms.VestedAmount(int64(times.K1()))
	if err != nil {
		return err
	}
	cacheCtx, write := sdkCtx.CacheContext()
	// The old beneficiary may already have claimed past that point.
	if vested > released {
		if grant, err = k.payVested(cacheCtx, grant, previous, released, vested-released); err != nil {
			return err
		}
	}
	grant.BeneficiaryAddress, grant.PendingBeneficiaryAddress = nextAddress, ""
	if err := k.VestingGrants.Set(cacheCtx, grantID, grant); err != nil {
		return err
	}
	if err := k.BeneficiaryChanges.Remove(cacheCtx, grantID); err != nil {
		return err
	}
	if err := k.VestingByBeneficiary.Remove(cacheCtx, collections.Join(previous, grantID)); err != nil {
		return err
	}
	if err := k.VestingByBeneficiary.Set(cacheCtx, collections.Join([]byte(next), grantID)); err != nil {
		return err
	}
	if err := cacheCtx.EventManager().EmitTypedEvent(&types.EventBeneficiaryChanged{
		GrantId: grantID, OldBeneficiaryAddress: previousAddress, NewBeneficiaryAddress: nextAddress,
	}); err != nil {
		return err
	}
	write()
	return nil
}

// SetBeneficiaryChangeWindow sets how long a proposed change waits and when it
// expires, both in seconds from the proposal. Pending proposals keep their
// times. No message reaches it yet: Wire has no field for the two values.
func (k Keeper) SetBeneficiaryChangeWindow(ctx context.Context, authority sdk.AccAddress, delay, expiry uint64) error {
	if !k.Enabled(ctx) {
		return types.ErrDisabled
	}
	if !bytes.Equal(authority, k.authority) {
		return types.ErrInvalidAuthority
	}
	if err := types.ValidateBeneficiaryChangeWindow(delay, expiry); err != nil {
		return errorsmod.Wrap(types.ErrInvalidParams, err.Error())
	}
	return k.BeneficiaryChangeWindow.Set(ctx, collections.Join(delay, expiry))
}

func (k Keeper) beneficiaryChangeWindow(ctx context.Context) (uint64Pair, error) {
	window, err := k.BeneficiaryChangeWindow.Get(ctx)
	if errors.Is(err, collections.ErrNotFound) {
		return collections.Join(types.PresetBeneficiaryChangeDelay, types.PresetBeneficiaryChangeExpiry), nil
	}
	return window, err
}

func (k Keeper) vestingGrant(ctx context.Context, grantID uint64) (types.VestingGrant, error) {
	if !k.Enabled(ctx) {
		return types.VestingGrant{}, types.ErrDisabled
	}
	grant, err := k.VestingGrants.Get(ctx, grantID)
	if errors.Is(err, collections.ErrNotFound) {
		return types.VestingGrant{}, errorsmod.Wrapf(types.ErrGrantNotFound, "grant %d", grantID)
	}
	return grant, err
}

// vestingGrantOf reads a grant on behalf of its current beneficiary.
func (k Keeper) vestingGrantOf(ctx context.Context, beneficiary sdk.AccAddress, grantID uint64) (types.VestingGrant, error) {
	grant, err := k.vestingGrant(ctx, grantID)
	if err != nil {
		return types.VestingGrant{}, err
	}
	current, err := k.addressCodec.StringToBytes(grant.BeneficiaryAddress)
	if err != nil {
		return types.VestingGrant{}, err
	}
	if !bytes.Equal(current, beneficiary) {
		return types.VestingGrant{}, errorsmod.Wrapf(types.ErrNotBeneficiary, "grant %d", grantID)
	}
	return grant, nil
}

func (k Keeper) beneficiaryString(address sdk.AccAddress) (string, error) {
	if err := sdk.VerifyAddressFormat(address); err != nil {
		return "", errorsmod.Wrap(types.ErrInvalidBeneficiary, err.Error())
	}
	return k.addressCodec.BytesToString(address)
}
