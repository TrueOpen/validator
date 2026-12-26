package app

import (
	"fmt"

	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"

	shared "github.com/TrueOpen/node/x/shared/types"
	stakebooktypes "github.com/TrueOpen/node/x/stakebook/types"
	tasktypes "github.com/TrueOpen/node/x/task/types"
)

// ensureNativeTokenState checks what no single module can see. A chain without
// the native token has no uto1 and nothing recorded in the economic modules. A
// chain with it holds no more uto1 than the mint ledger accounts for, and the
// stakebook account covers every stake. Work without a bond must be off there: it
// can never be turned off again, and the economic model cannot start with it. Fee
// rule 5 needs the native token, and its parts must fit in the total rates of
// x/stakebook.
func (app *App) ensureNativeTokenState(ctx sdk.Context) error {
	supply := app.BankKeeper.GetSupply(ctx, shared.NativeDenom).Amount
	emission, err := app.EmissionKeeper.ExportGenesis(ctx)
	if err != nil {
		return err
	}
	stakebook, err := app.StakebookKeeper.ExportGenesis(ctx)
	if err != nil {
		return err
	}
	task, err := app.TaskKeeper.Params.Get(ctx)
	if err != nil {
		return err
	}
	feeRule5 := task.Fee.FeeRuleVersion == tasktypes.TaskFeeRuleVersionV5
	if app.HubKeeper.GetHubParams(ctx).NativeTokenEnabled {
		hub, err := app.HubKeeper.Params.Get(ctx)
		if err != nil {
			return err
		}
		if hub.DispatchWeight.StakelessAdmission {
			return fmt.Errorf("dispatch_weight.stakeless_admission must be false with the native token")
		}
		if feeRule5 {
			inQuota, overQuota, err := app.StakebookKeeper.ChannelFeeRates(ctx)
			if err != nil {
				return err
			}
			if err := tasktypes.ValidateFeeRule5NodeRates(task.Fee.GatewayFeeBps, task.Fee.ValidatorFeeBps, inQuota, overQuota); err != nil {
				return err
			}
		}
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
		held, err := stakebook.HeldStake()
		if err != nil {
			return fmt.Errorf("stakebook: %w", err)
		}
		account := authtypes.NewModuleAddress(stakebooktypes.ModuleName)
		if balance := app.BankKeeper.GetBalance(ctx, account, shared.NativeDenom).Amount; balance.LT(sdkmath.NewIntFromUint64(held)) {
			return fmt.Errorf("the stakebook account holds %s%s, less than the %d of all stakes", balance, shared.NativeDenom, held)
		}
		return nil
	}
	if feeRule5 {
		return fmt.Errorf("fee rule %d needs the native token", tasktypes.TaskFeeRuleVersionV5)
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

// ensureFreshNativeSupply requires the supply of a new chain to be exactly what
// the mint ledger says. On a running chain burns make the supply the smaller one,
// so an export is not held to this.
func (app *App) ensureFreshNativeSupply(ctx sdk.Context) error {
	ledger, err := app.EmissionKeeper.MintLedger.Get(ctx)
	if err != nil {
		return err
	}
	totals, err := ledger.Totals()
	if err != nil {
		return err
	}
	if supply := app.BankKeeper.GetSupply(ctx, shared.NativeDenom).Amount; !supply.Equal(sdkmath.NewIntFromUint64(totals.Total())) {
		return fmt.Errorf("%s supply %s is not the minted total %d", shared.NativeDenom, supply, totals.Total())
	}
	return nil
}
