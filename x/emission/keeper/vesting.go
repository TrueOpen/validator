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
	source, err := k.addressCodec.BytesToString(k.authKeeper.GetModuleAddress(types.VestingModuleName))
	if err != nil {
		return 0, err
	}
	// Cached, so that a caller that survives the error keeps the grant and the
	// account balance in step.
	cacheCtx, write := sdkCtx.CacheContext()
	grant.Released = shared.NewAmount(released + amount)
	if err := k.VestingGrants.Set(cacheCtx, grantID, grant); err != nil {
		return 0, err
	}
	coins := sdk.NewCoins(sdk.NewCoin(types.NativeDenom, sdkmath.NewIntFromUint64(amount)))
	if err := k.bankKeeper.SendCoinsFromModuleToAccount(cacheCtx, types.VestingModuleName, beneficiary, coins); err != nil {
		return 0, err
	}
	if err := cacheCtx.EventManager().EmitTypedEvent(&types.EventVestingReleased{
		GrantId: grantID, BeneficiaryAddress: grant.BeneficiaryAddress,
		Amount: shared.NewAmount(amount), Released: grant.Released, SourceAddress: source,
	}); err != nil {
		return 0, err
	}
	write()
	return amount, nil
}

// ProposeBeneficiaryFor is the first step of moving a grant to next. It
// replaces an earlier proposal; naming the current beneficiary withdraws it.
// Until next accepts, beneficiary keeps every right.
func (k Keeper) ProposeBeneficiaryFor(ctx context.Context, beneficiary sdk.AccAddress, grantID uint64, next sdk.AccAddress) error {
	grant, err := k.vestingGrantOf(ctx, beneficiary, grantID)
	if err != nil {
		return err
	}
	nextAddress, err := k.beneficiaryString(next)
	if err != nil {
		return err
	}
	pending := nextAddress
	if nextAddress == grant.BeneficiaryAddress {
		pending = ""
	}
	if pending == grant.PendingBeneficiaryAddress {
		return nil
	}
	grant.PendingBeneficiaryAddress = pending
	if err := k.VestingGrants.Set(ctx, grantID, grant); err != nil {
		return err
	}
	return sdk.UnwrapSDKContext(ctx).EventManager().EmitTypedEvent(&types.EventBeneficiaryProposed{
		GrantId: grantID, BeneficiaryAddress: grant.BeneficiaryAddress, NewBeneficiaryAddress: nextAddress,
	})
}

// AcceptBeneficiaryFor is the second step, taken by next. The grant moves as it
// is: what was released but not claimed goes to next as well.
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
	previousAddress := grant.BeneficiaryAddress
	previous, err := k.addressCodec.StringToBytes(previousAddress)
	if err != nil {
		return err
	}
	grant.BeneficiaryAddress, grant.PendingBeneficiaryAddress = nextAddress, ""
	if err := k.VestingGrants.Set(ctx, grantID, grant); err != nil {
		return err
	}
	if err := k.VestingByBeneficiary.Remove(ctx, collections.Join(previous, grantID)); err != nil {
		return err
	}
	if err := k.VestingByBeneficiary.Set(ctx, collections.Join([]byte(next), grantID)); err != nil {
		return err
	}
	return sdk.UnwrapSDKContext(ctx).EventManager().EmitTypedEvent(&types.EventBeneficiaryChanged{
		GrantId: grantID, OldBeneficiaryAddress: previousAddress, NewBeneficiaryAddress: nextAddress,
	})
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
