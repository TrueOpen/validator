package app

import (
	"context"
	"fmt"

	"cosmossdk.io/depinject"
	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	bankkeeper "github.com/cosmos/cosmos-sdk/x/bank/keeper"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	minttypes "github.com/cosmos/cosmos-sdk/x/mint/types"

	hlwarptypes "github.com/bcp-innovations/hyperlane-cosmos/x/warp/types"

	custodytypes "github.com/TrueOpen/node/x/custody/types"
	emissiontypes "github.com/TrueOpen/node/x/emission/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	stakebooktypes "github.com/TrueOpen/node/x/stakebook/types"
)

// MintGuardedBankKeeper is the bank keeper of the application. A Cosmos Minter
// permission is not scoped to a denom, so this is where it is: the mint account
// creates only the consensus bond, the bridge never creates the bond or the
// native token, and nobody else creates anything. The native token has its own
// issuer, NativeTokenIssuer.
type MintGuardedBankKeeper struct {
	bankkeeper.Keeper
}

func ProvideMintGuardedBankKeeper(bank bankkeeper.BaseKeeper) MintGuardedBankKeeper {
	return MintGuardedBankKeeper{Keeper: bank}
}

func (k MintGuardedBankKeeper) MintCoins(ctx context.Context, moduleName string, amount sdk.Coins) error {
	for _, coin := range amount {
		allowed := false
		switch moduleName {
		case minttypes.ModuleName:
			allowed = coin.Denom == shared.ConsensusBondDenom
		case hlwarptypes.ModuleName:
			allowed = coin.Denom != shared.ConsensusBondDenom && coin.Denom != shared.NativeDenom
		}
		if !allowed {
			return fmt.Errorf("module %s may not mint %s", moduleName, coin.Denom)
		}
	}
	return k.Keeper.MintCoins(ctx, moduleName, amount)
}

// WithMintCoinsRestriction has to return a raw keeper, which would leave this
// guard behind, so the returned keeper cannot mint at all.
func (k MintGuardedBankKeeper) WithMintCoinsRestriction(_ banktypes.MintingRestrictionFn) bankkeeper.BaseKeeper {
	return k.Keeper.WithMintCoinsRestriction(func(context.Context, sdk.Coins) error {
		return fmt.Errorf("a derived bank keeper may not mint")
	})
}

// NativeTokenIssuer is the bank access of x/emission, and the only code that
// creates uto1.
type NativeTokenIssuer struct {
	bank bankkeeper.BaseKeeper
}

var _ emissiontypes.BankKeeper = NativeTokenIssuer{}

func ProvideNativeTokenIssuer(bank bankkeeper.BaseKeeper) NativeTokenIssuer {
	return NativeTokenIssuer{bank: bank}
}

func (i NativeTokenIssuer) IssueNative(ctx context.Context, amount uint64) error {
	return i.bank.MintCoins(ctx, emissiontypes.ModuleName,
		sdk.NewCoins(sdk.NewCoin(shared.NativeDenom, sdkmath.NewIntFromUint64(amount))))
}

func (i NativeTokenIssuer) NativeSupply(ctx context.Context) (uint64, error) {
	supply := i.bank.GetSupply(ctx, shared.NativeDenom).Amount
	if !supply.IsUint64() {
		return 0, fmt.Errorf("%s supply is outside uint64", shared.NativeDenom)
	}
	return supply.Uint64(), nil
}

func (i NativeTokenIssuer) SendCoinsFromModuleToModule(ctx context.Context, sender, recipient string, amount sdk.Coins) error {
	return i.bank.SendCoinsFromModuleToModule(ctx, sender, recipient, amount)
}

func (i NativeTokenIssuer) SendCoinsFromModuleToAccount(ctx context.Context, sender string, recipient sdk.AccAddress, amount sdk.Coins) error {
	return i.bank.SendCoinsFromModuleToAccount(ctx, sender, recipient, amount)
}

// GetBalance and BlockedAddr serve the vesting check of the emission genesis.
func (i NativeTokenIssuer) GetBalance(ctx context.Context, addr sdk.AccAddress, denom string) sdk.Coin {
	return i.bank.GetBalance(ctx, addr, denom)
}

func (i NativeTokenIssuer) BlockedAddr(addr sdk.AccAddress) bool { return i.bank.BlockedAddr(addr) }

// The custody accounts that hold the two parts of the liquidity allocation: the one
// for the pool, and the one the token exchange is supplied from. Their addresses
// follow from the ids, and the genesis has to use these.
const (
	liquidityCustodyID = custodytypes.LiquidityCustodyID
	exchangeCustodyID  = custodytypes.ExchangeCustodyID
)

// NativeModuleBalance and LiquidityCustodyBalance serve the supply query.
func (i NativeTokenIssuer) NativeModuleBalance(ctx context.Context, moduleName string) (uint64, error) {
	return i.nativeBalance(ctx, authtypes.NewModuleAddress(moduleName))
}

func (i NativeTokenIssuer) LiquidityCustodyBalance(ctx context.Context) (uint64, error) {
	liquidity, err := i.nativeBalance(ctx, custodytypes.CustodyAddress(liquidityCustodyID))
	if err != nil {
		return 0, err
	}
	exchange, err := i.nativeBalance(ctx, custodytypes.CustodyAddress(exchangeCustodyID))
	if err != nil {
		return 0, err
	}
	sum, overflow := shared.CheckedAddUint64(liquidity, exchange)
	if overflow {
		return 0, fmt.Errorf("the %s balances of the liquidity accounts are outside uint64", shared.NativeDenom)
	}
	return sum, nil
}

func (i NativeTokenIssuer) nativeBalance(ctx context.Context, addr sdk.AccAddress) (uint64, error) {
	balance := i.bank.GetBalance(ctx, addr, shared.NativeDenom).Amount
	if !balance.IsUint64() {
		return 0, fmt.Errorf("the %s balance of %s is outside uint64", shared.NativeDenom, addr)
	}
	return balance.Uint64(), nil
}

// EconBankKeeperBindings names the bank access of everything that asks for one
// by interface.
var EconBankKeeperBindings = []depinject.Config{
	bindGuardedInterface[bankkeeper.Keeper, MintGuardedBankKeeper](),
	bindGuardedInterface[emissiontypes.BankKeeper, NativeTokenIssuer](),
	bindGuardedInterface[stakebooktypes.BankKeeper, MintGuardedBankKeeper](),
	bindGuardedInterface[custodytypes.BankKeeper, MintGuardedBankKeeper](),
}
