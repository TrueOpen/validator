package module

import (
	"cosmossdk.io/core/address"
	"cosmossdk.io/core/appmodule"
	"cosmossdk.io/core/store"
	"cosmossdk.io/depinject"
	"cosmossdk.io/depinject/appconfig"
	"github.com/cosmos/cosmos-sdk/codec"

	"github.com/TrueOpen/node/x/issuance/keeper"
	"github.com/TrueOpen/node/x/issuance/types"
)

func init() {
	appconfig.Register(&types.Module{}, appconfig.Provide(ProvideModule))
}

// ModuleInputs are the depinject inputs for the issuance module.
type ModuleInputs struct {
	depinject.In

	Config       *types.Module
	StoreService store.KVStoreService
	Cdc          codec.Codec
	AddressCodec address.Codec

	BankKeeper types.BankKeeper
	HubKeeper  types.HubKeeper
}

// ModuleOutputs exposes the issuance keeper and app module.
type ModuleOutputs struct {
	depinject.Out

	IssuanceKeeper keeper.Keeper
	Module         appmodule.AppModule
}

func ProvideModule(in ModuleInputs) ModuleOutputs {
	k := keeper.NewKeeper(in.StoreService, in.Cdc, in.AddressCodec, keeper.Dependencies{Bank: in.BankKeeper, Hub: in.HubKeeper})
	return ModuleOutputs{IssuanceKeeper: k, Module: NewAppModule(in.Cdc, k)}
}
