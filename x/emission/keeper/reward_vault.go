package keeper

import (
	"bytes"
	"context"
	"fmt"
	"unicode/utf8"

	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/emission/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

const (
	spendYearDays        = uint64(365)
	maxSpendPurposeBytes = 512
)

func ledgerCoins(amount uint64) sdk.Coins {
	return sdk.NewCoins(sdk.NewCoin(types.NativeDenom, sdkmath.NewIntFromUint64(amount)))
}

func (k Keeper) moduleAddress(name string) (string, error) {
	return k.addressCodec.BytesToString(k.authKeeper.GetModuleAddress(name))
}

// checkLedgerAuthority accepts the governance account only.
func (k Keeper) checkLedgerAuthority(authority string) error {
	raw, err := k.addressCodec.StringToBytes(authority)
	if err != nil || !bytes.Equal(raw, k.authority) {
		return types.ErrInvalidAuthority
	}
	return nil
}

// bookVault adds coins that are already in the vault account to its book.
func (k Keeper) bookVault(ctx context.Context, amount uint64) error {
	if amount == 0 {
		return nil
	}
	vault, err := k.OverflowVault.Get(ctx)
	if err != nil {
		return err
	}
	if err := addToAmount(&vault.Balance, amount); err != nil {
		return err
	}
	return k.OverflowVault.Set(ctx, vault)
}

func (k Keeper) moveToVault(ctx context.Context, fromModule string, amount uint64) error {
	if amount == 0 {
		return nil
	}
	if err := k.bankKeeper.SendCoinsFromModuleToModule(ctx, fromModule, types.OverflowVaultModuleName, ledgerCoins(amount)); err != nil {
		return err
	}
	return k.bookVault(ctx, amount)
}

// SpendOverflowVault pays from the sealed vault within the limit of the year.
func (m *msgServer) SpendOverflowVault(ctx context.Context, req *types.MsgSpendOverflowVault) (*types.MsgSpendOverflowVaultResponse, error) {
	k := m.k
	if !k.Enabled(ctx) {
		return nil, types.ErrDisabled
	}
	if err := k.checkLedgerAuthority(req.Authority); err != nil {
		return nil, err
	}
	amount, err := shared.ParseAmount(req.Amount)
	if err != nil || amount == 0 {
		return nil, types.ErrInvalidRequest.Wrap("amount must be positive")
	}
	recipient, err := k.addressCodec.StringToBytes(req.RecipientAddress)
	if err != nil {
		return nil, types.ErrInvalidRequest.Wrapf("recipient_address: %v", err)
	}
	if req.Purpose == "" || len(req.Purpose) > maxSpendPurposeBytes || !utf8.ValidString(req.Purpose) {
		return nil, types.ErrInvalidRequest.Wrapf("purpose must hold 1 to %d bytes", maxSpendPurposeBytes)
	}
	vault, spentInYear, err := k.chargeVault(ctx, amount)
	if err != nil {
		return nil, err
	}
	if err := k.bankKeeper.SendCoinsFromModuleToAccount(ctx, types.OverflowVaultModuleName, recipient, ledgerCoins(amount)); err != nil {
		return nil, err
	}
	if err := k.OverflowVault.Set(ctx, vault); err != nil {
		return nil, err
	}
	source, err := k.moduleAddress(types.OverflowVaultModuleName)
	if err != nil {
		return nil, err
	}
	if err := sdk.UnwrapSDKContext(ctx).EventManager().EmitTypedEvent(&types.EventOverflowVaultSpent{
		SourceAddress: source, RecipientAddress: req.RecipientAddress, Amount: req.Amount, Purpose: req.Purpose,
	}); err != nil {
		return nil, err
	}
	return &types.MsgSpendOverflowVaultResponse{
		SpentInYear: shared.NewAmount(spentInYear), Status: shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED,
	}, nil
}

// chargeVault returns the vault book after a payment, without storing it.
func (k Keeper) chargeVault(ctx context.Context, amount uint64) (vault types.OverflowVaultState, spentInYear uint64, err error) {
	fail := func(err error) (types.OverflowVaultState, uint64, error) { return types.OverflowVaultState{}, 0, err }
	bucket, err := k.Bucket.Get(ctx)
	if err != nil {
		return fail(err)
	}
	today, ok := ledgerDay(ctx)
	if !ok || bucket.GenesisDay == 0 || today < bucket.GenesisDay {
		return fail(types.ErrDayNotOpen.Wrap("the first day has not started"))
	}
	params, err := k.Params.Get(ctx)
	if err != nil {
		return fail(err)
	}
	limit, err := shared.ParseAmount(params.OverflowAnnualSpendCap)
	if err != nil {
		return fail(err)
	}
	if vault, err = k.OverflowVault.Get(ctx); err != nil {
		return fail(err)
	}
	if year := uint32((today - bucket.GenesisDay) / spendYearDays); year != vault.SpendYear {
		vault.SpendYear, vault.SpentInYear = year, zeroAmount
	}
	balance, err := shared.ParseAmount(vault.Balance)
	if err != nil {
		return fail(err)
	}
	if amount > balance {
		return fail(types.ErrVaultLimit.Wrapf("%d exceeds the balance %d", amount, balance))
	}
	if err := addToAmount(&vault.SpentInYear, amount); err != nil {
		return fail(err)
	}
	if spentInYear, err = shared.ParseAmount(vault.SpentInYear); err != nil {
		return fail(err)
	}
	if spentInYear > limit {
		return fail(types.ErrVaultLimit.Wrapf("%d in the year exceeds the cap %d", spentInYear, limit))
	}
	if err := addToAmount(&vault.SpentTotal, amount); err != nil {
		return fail(fmt.Errorf("spent_total: %w", err))
	}
	vault.Balance = shared.NewAmount(balance - amount)
	return vault, spentInYear, nil
}
