package module

import (
	"cosmossdk.io/core/address"
	"cosmossdk.io/core/appmodule"
	"cosmossdk.io/core/store"
	"cosmossdk.io/depinject"
	"cosmossdk.io/depinject/appconfig"
	"github.com/cosmos/cosmos-sdk/codec"

	"github.com/TrueOpen/node/x/custody/keeper"
	"github.com/TrueOpen/node/x/custody/types"
)

func init() {
	appconfig.Register(&types.Module{}, appconfig.Provide(ProvideModule))
}

// ModuleInputs are the depinject inputs for the custody module.
type ModuleInputs struct {
	depinject.In

	Config       *types.Module
	StoreService store.KVStoreService
	Cdc          codec.Codec
	AddressCodec address.Codec

	BankKeeper      types.BankKeeper
	HubKeeper       types.HubKeeper
	EmissionKeeper  types.EmissionKeeper
	StakebookKeeper types.StakebookKeeper
}

// ModuleOutputs exposes the custody keeper and app module.
type ModuleOutputs struct {
	depinject.Out

	CustodyKeeper keeper.Keeper
	Module        appmodule.AppModule
}

func ProvideModule(in ModuleInputs) ModuleOutputs {
	k := keeper.NewKeeper(in.StoreService, in.Cdc, in.AddressCodec, in.BankKeeper, in.HubKeeper, in.EmissionKeeper, in.StakebookKeeper)
	return ModuleOutputs{CustodyKeeper: k, Module: NewAppModule(in.Cdc, k)}
}
