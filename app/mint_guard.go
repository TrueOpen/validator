package app

import (
	"context"
	"fmt"

	"cosmossdk.io/depinject"
	sdk "github.com/cosmos/cosmos-sdk/types"
	bankkeeper "github.com/cosmos/cosmos-sdk/x/bank/keeper"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	minttypes "github.com/cosmos/cosmos-sdk/x/mint/types"

	hlwarptypes "github.com/bcp-innovations/hyperlane-cosmos/x/warp/types"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	issuancetypes "github.com/TrueOpen/node/x/issuance/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	tasktypes "github.com/TrueOpen/node/x/task/types"
)

// MintGuardedBankKeeper is the bank keeper of the application. A Cosmos Minter
// permission is not scoped to a denom, so this is where it is: the mint account
// creates only the consensus bond, x/issuance only the business denom, the bridge
// never the bond or the native token, and nobody else creates anything.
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
		case issuancetypes.ModuleName:
			allowed = coin.Denom == hubtypes.DefaultBusinessDenom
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

// MintGuardBinding hands the guard to everything that asks for the bank keeper of the SDK.
var MintGuardBinding = depinject.Configs(bindGuardedInterface[bankkeeper.Keeper, MintGuardedBankKeeper]())

// ensureNoNativeToken refuses state this program has no modules for: a native token,
// or orders under the fee rule that pays rewards in it.
func (app *App) ensureNoNativeToken(ctx sdk.Context) error {
	params := app.HubKeeper.GetHubParams(ctx)
	if params.NativeTokenEnabled || params.BusinessDenom != hubtypes.DefaultBusinessDenom {
		return fmt.Errorf("this program runs only chains whose business denom is %s and which have no native token", hubtypes.DefaultBusinessDenom)
	}
	if supply := app.BankKeeper.GetSupply(ctx, shared.NativeDenom); !supply.IsZero() {
		return fmt.Errorf("the chain has no native token, but there are %s", supply)
	}
	task, err := app.TaskKeeper.Params.Get(ctx)
	if err != nil {
		return err
	}
	if task.Fee.FeeRuleVersion == tasktypes.TaskFeeRuleVersionV5 {
		return fmt.Errorf("fee rule %d needs the native token", tasktypes.TaskFeeRuleVersionV5)
	}
	return nil
}
