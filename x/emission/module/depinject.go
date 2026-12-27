package module

import (
	"cosmossdk.io/core/address"
	"cosmossdk.io/core/appmodule"
	"cosmossdk.io/core/store"
	"cosmossdk.io/depinject"
	"cosmossdk.io/depinject/appconfig"
	"github.com/cosmos/cosmos-sdk/codec"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"

	"github.com/TrueOpen/node/x/emission/keeper"
	"github.com/TrueOpen/node/x/emission/types"
)

func init() {
	appconfig.Register(&types.Module{}, appconfig.Provide(ProvideModule))
}

// ModuleInputs are the depinject inputs for the emission module.
type ModuleInputs struct {
	depinject.In

	Config       *types.Module
	StoreService store.KVStoreService
	Cdc          codec.Codec
	AddressCodec address.Codec

	AuthKeeper      types.AuthKeeper
	BankKeeper      types.BankKeeper
	HubKeeper       types.HubKeeper
	StakebookKeeper types.StakebookKeeper
}

// ModuleOutputs exposes the emission keeper and app module.
type ModuleOutputs struct {
	depinject.Out

	EmissionKeeper keeper.Keeper
	Module         appmodule.AppModule
}

func ProvideModule(in ModuleInputs) ModuleOutputs {
	authority := authtypes.NewModuleAddress(types.GovModuleName)
	if in.Config.Authority != "" {
		authority = authtypes.NewModuleAddressOrBech32Address(in.Config.Authority)
	}
	k := keeper.NewKeeper(in.StoreService, in.Cdc, in.AddressCodec, authority, in.AuthKeeper, in.BankKeeper, in.HubKeeper, in.StakebookKeeper)
	return ModuleOutputs{EmissionKeeper: k, Module: NewAppModule(in.Cdc, k)}
}
