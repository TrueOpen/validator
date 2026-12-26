package app

import (
	"fmt"

	sdk "github.com/cosmos/cosmos-sdk/types"

	shared "github.com/TrueOpen/node/x/shared/types"
)

// ensureNativeTokenState checks what no single module can see. A chain without
// the native token has no uto1 and nothing recorded in the economic modules. A
// chain with it holds no more uto1 than the mint ledger accounts for.
func (app *App) ensureNativeTokenState(ctx sdk.Context) error {
	supply := app.BankKeeper.GetSupply(ctx, shared.NativeDenom).Amount
	emission, err := app.EmissionKeeper.ExportGenesis(ctx)
	if err != nil {
		return err
	}
	if app.HubKeeper.GetHubParams(ctx).NativeTokenEnabled {
		if err := emission.ValidateBuilderPayees(); err != nil {
			return err
		}
		totals, err := emission.MintLedger.Totals()
		if err != nil {
			return err
		}
		if !supply.IsUint64() || supply.Uint64() > totals.Total() {
			return fmt.Errorf("%s supply %s exceeds the minted total %d", shared.NativeDenom, supply, totals.Total())
		}
		return nil
	}
	stakebook, err := app.StakebookKeeper.ExportGenesis(ctx)
	if err != nil {
		return err
	}
	custody, err := app.CustodyKeeper.ExportGenesis(ctx)
	if err != nil {
		return err
	}
	if !supply.IsZero() || emission.Issued() || stakebook.Issued() || custody.Issued() {
		return fmt.Errorf("the native token is disabled, but %s or economic model state exists", shared.NativeDenom)
	}
	return nil
}
