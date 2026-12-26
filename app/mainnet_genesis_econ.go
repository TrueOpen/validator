package app

import (
	"encoding/json"
	"fmt"

	"github.com/cosmos/cosmos-sdk/codec"

	emissiontypes "github.com/TrueOpen/node/x/emission/types"
	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	tasktypes "github.com/TrueOpen/node/x/task/types"
	timelocktypes "github.com/TrueOpen/node/x/timelock/types"
)

// mainnetGenesisMint is what a mainnet with the native token issues at genesis.
const mainnetGenesisMint = 3_780_000_000 * emissiontypes.UTO1PerTO1

// feeRule5Ready says whether orders on a chain with real value may earn emission.
// See docs/UPGRADING_economic_model.md for what has to be done first.
const feeRule5Ready = false

// checkMainnetEconomicGenesis is the part of CheckMainnetGenesis about the
// timelock and the native token. The balances are compared with the mint ledger
// later, by ensureFreshNativeSupply, on the imported state.
func checkMainnetEconomicGenesis(cdc codec.JSONCodec, chainID string, modules map[string]json.RawMessage, hub hubtypes.GenesisState) error {
	raw, ok := modules[timelocktypes.ModuleName]
	if !ok {
		return fmt.Errorf("genesis of chain %q has no %s section", chainID, timelocktypes.ModuleName)
	}
	var timelock timelocktypes.GenesisState
	if err := cdc.UnmarshalJSON(raw, &timelock); err != nil {
		return fmt.Errorf("decode timelock genesis: %w", err)
	}
	if err := timelock.ValidateMainnetGenesis(); err != nil {
		return fmt.Errorf("genesis of chain %q: %w", chainID, err)
	}
	if raw, ok := modules[tasktypes.ModuleName]; ok && !feeRule5Ready {
		var task tasktypes.GenesisState
		if err := cdc.UnmarshalJSON(raw, &task); err != nil {
			return fmt.Errorf("decode task genesis: %w", err)
		}
		if task.Params.Fee.FeeRuleVersion == tasktypes.TaskFeeRuleVersionV5 {
			return fmt.Errorf("genesis of chain %q starts fee rule %d, which is not ready", chainID, tasktypes.TaskFeeRuleVersionV5)
		}
	}
	if !hub.Params.Phase0.NativeTokenEnabled {
		return nil
	}
	var emission emissiontypes.GenesisState
	if err := cdc.UnmarshalJSON(modules[emissiontypes.ModuleName], &emission); err != nil {
		return fmt.Errorf("decode emission genesis: %w", err)
	}
	totals, err := emission.MintLedger.Totals()
	if err != nil {
		return err
	}
	if want := (emissiontypes.MintTotals{Genesis: mainnetGenesisMint}); totals != want {
		return fmt.Errorf("genesis of chain %q must mint %d%s at genesis and nothing else, the ledger says %+v", chainID, want.Genesis, shared.NativeDenom, totals)
	}
	return nil
}
