package keeper

import (
	"context"
	"fmt"

	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/emission/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// mint is the only way new uto1 comes into being after genesis. It adds the
// amounts to the ledger, which enforces the hard caps, creates the coins and
// moves them to recipientModule. A caller must run it in a cache context: an
// error can leave part of the writes behind.
func (k Keeper) mint(ctx context.Context, source types.MintSource, day, supplySide, builderSide uint64, recipientModule string) error {
	switch source {
	case types.MintSource_MINT_SOURCE_SUPPLY_SIDE:
		if builderSide != 0 {
			return fmt.Errorf("a supply-side mint cannot carry a builder amount")
		}
	case types.MintSource_MINT_SOURCE_BUILDER_SIDE:
		if supplySide != 0 {
			return fmt.Errorf("a builder-side mint cannot carry a supply amount")
		}
	case types.MintSource_MINT_SOURCE_OVERFLOW:
	default:
		return fmt.Errorf("mint source %s cannot mint after genesis", source)
	}
	if !k.Enabled(ctx) {
		return types.ErrDisabled
	}
	ledger, err := k.MintLedger.Get(ctx)
	if err != nil {
		return err
	}
	totals, err := ledger.Totals()
	if err != nil {
		return err
	}
	supply, err := k.bankKeeper.NativeSupply(ctx)
	if err != nil {
		return err
	}
	if supply > totals.Total() {
		return fmt.Errorf("uto1 supply %d exceeds the minted total %d", supply, totals.Total())
	}
	next, err := totals.Add(supplySide, builderSide)
	if err != nil {
		return err
	}
	amount := next.Total() - totals.Total()
	if amount == 0 {
		return nil
	}
	if err := k.bankKeeper.IssueNative(ctx, amount); err != nil {
		return err
	}
	if recipientModule != types.ModuleName {
		coins := sdk.NewCoins(sdk.NewCoin(types.NativeDenom, sdkmath.NewIntFromUint64(amount)))
		if err := k.bankKeeper.SendCoinsFromModuleToModule(ctx, types.ModuleName, recipientModule, coins); err != nil {
			return err
		}
	}
	if err := k.MintLedger.Set(ctx, next.Ledger()); err != nil {
		return err
	}
	recipient, err := k.addressCodec.BytesToString(k.authKeeper.GetModuleAddress(recipientModule))
	if err != nil {
		return err
	}
	return sdk.UnwrapSDKContext(ctx).EventManager().EmitTypedEvent(&types.EventMinted{
		Amount: shared.NewAmount(amount), Source: source, DestinationAddress: recipient, Day: day,
	})
}
