package app

import (
	"bytes"
	"encoding/json"
	"testing"

	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	emissiontypes "github.com/TrueOpen/node/x/emission/types"
	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	tasktypes "github.com/TrueOpen/node/x/task/types"
	timelocktypes "github.com/TrueOpen/node/x/timelock/types"
)

func TestCheckMainnetGenesisOfTheEconomicModules(t *testing.T) {
	cdc := newTestApp(t).appCodec
	var taskGenesis *tasktypes.GenesisState
	check := func(chainID string, change func(*hubtypes.GenesisState, *timelocktypes.GenesisState, *emissiontypes.GenesisState), drop ...string) error {
		hub, timelock, emission := hubtypes.DefaultGenesis(), timelocktypes.DefaultGenesis(), emissiontypes.DefaultGenesis()
		hub.Params.Beacon.VrfRequiredFromHeight = 1
		hub.Params.Phase0.BusinessDenom, hub.Params.Phase0.NativeTokenEnabled = shared.NativeDenom, true
		timelock.Params.CancellerAddress = sdk.AccAddress(bytes.Repeat([]byte{7}, 20)).String()
		emission.MintLedger.GenesisMinted = shared.NewAmount(nativeGenesisSupply)
		change(hub, timelock, emission)
		modules := map[string]json.RawMessage{
			hubtypes.ModuleName: cdc.MustMarshalJSON(hub), timelocktypes.ModuleName: cdc.MustMarshalJSON(timelock), emissiontypes.ModuleName: cdc.MustMarshalJSON(emission),
		}
		if taskGenesis != nil {
			modules[tasktypes.ModuleName] = cdc.MustMarshalJSON(taskGenesis)
		}
		for _, name := range drop {
			delete(modules, name)
		}
		raw, err := json.Marshal(modules)
		require.NoError(t, err)
		return CheckMainnetGenesis(cdc, chainID, 1, raw)
	}
	same := func(*hubtypes.GenesisState, *timelocktypes.GenesisState, *emissiontypes.GenesisState) {}
	noCanceller := func(_ *hubtypes.GenesisState, timelock *timelocktypes.GenesisState, _ *emissiontypes.GenesisState) {
		timelock.Params.CancellerAddress = ""
	}
	require.NoError(t, check("trueopen-1", same))
	require.ErrorContains(t, check("trueopen-1", same, timelocktypes.ModuleName), "no timelock section")
	require.ErrorContains(t, check("trueopen-1", noCanceller), "canceller_address")
	require.NoError(t, check("trueopen-testnet-1", noCanceller))
	require.ErrorContains(t, check("trueopen-1", func(_ *hubtypes.GenesisState, timelock *timelocktypes.GenesisState, _ *emissiontypes.GenesisState) {
		timelock.Params.DelaySeconds = timelocktypes.MainnetMinDelaySeconds - 1
	}), "delay_seconds")
	require.Error(t, check("trueopen-1", same, emissiontypes.ModuleName))

	task := tasktypes.DefaultGenesis()
	taskGenesis = task
	require.NoError(t, check("trueopen-1", same))
	task.Params = task.Params.WithFeeRuleV5()
	require.ErrorContains(t, check("trueopen-1", same), "fee rule 5, which is not ready")
	require.NoError(t, check("trueopen-testnet-1", same), "a chain without real value may try it")
	taskGenesis = nil
	for _, change := range []func(*emissiontypes.MintLedger){
		func(l *emissiontypes.MintLedger) { l.GenesisMinted = shared.NewAmount(nativeGenesisSupply - 1) },
		func(l *emissiontypes.MintLedger) { l.SupplySideMinted = shared.NewAmount(1) },
		func(l *emissiontypes.MintLedger) { l.BuilderSideMinted = shared.NewAmount(1) },
	} {
		require.ErrorContains(t, check("trueopen-1", func(_ *hubtypes.GenesisState, _ *timelocktypes.GenesisState, emission *emissiontypes.GenesisState) {
			change(&emission.MintLedger)
		}), "and nothing else")
	}
}

// One coin less than the ledger is a burn on a running chain and a mistake on a
// new one.
func TestNewChainNeedsTheWholeMintedSupply(t *testing.T) {
	app := newTestApp(t)
	state, _ := nativeTokenGenesis(t, app)
	var emission emissiontypes.GenesisState
	app.AppCodec().MustUnmarshalJSON(state[emissiontypes.ModuleName], &emission)
	emission.MintLedger.GenesisMinted = shared.NewAmount(nativeGenesisSupply + 1)
	state[emissiontypes.ModuleName] = app.AppCodec().MustMarshalJSON(&emission)
	require.ErrorContains(t, initChain(app, state), "is not the minted total")

	app = newTestApp(t)
	addBankSupply(t, app, state, sdk.NewCoin(shared.NativeDenom, sdkmath.OneInt()), sdk.AccAddress(bytes.Repeat([]byte{9}, 20)).String())
	require.NoError(t, initChain(app, state))
}
