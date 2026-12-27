package module

import (
	"cosmossdk.io/core/address"
	"cosmossdk.io/core/appmodule"
	"cosmossdk.io/core/store"
	"cosmossdk.io/depinject"
	"cosmossdk.io/depinject/appconfig"
	"github.com/cosmos/cosmos-sdk/codec"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"

	"github.com/TrueOpen/node/x/stakebook/keeper"
	"github.com/TrueOpen/node/x/stakebook/types"
)

func init() {
	appconfig.Register(&types.Module{}, appconfig.Provide(ProvideModule))
}

// ModuleInputs are the depinject inputs for the stakebook module.
type ModuleInputs struct {
	depinject.In

	Config       *types.Module
	StoreService store.KVStoreService
	Cdc          codec.Codec
	AddressCodec address.Codec

	AuthKeeper types.AuthKeeper
	BankKeeper types.BankKeeper
	HubKeeper  types.HubKeeper
}

// ModuleOutputs exposes the stakebook keeper and app module.
type ModuleOutputs struct {
	depinject.Out

	StakebookKeeper keeper.Keeper
	Module          appmodule.AppModule
	GovHooks        govtypes.GovHooksWrapper
}

func ProvideModule(in ModuleInputs) ModuleOutputs {
	authority := authtypes.NewModuleAddress(types.GovModuleName)
	if in.Config.Authority != "" {
		authority = authtypes.NewModuleAddressOrBech32Address(in.Config.Authority)
	}
	k := keeper.NewKeeper(in.StoreService, in.Cdc, in.AddressCodec, authority, in.AuthKeeper, in.BankKeeper, in.HubKeeper)
	return ModuleOutputs{StakebookKeeper: k, Module: NewAppModule(in.Cdc, k), GovHooks: govtypes.GovHooksWrapper{GovHooks: k.GovHooks()}}
}
