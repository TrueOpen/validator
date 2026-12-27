package module

import (
	"cosmossdk.io/core/address"
	"cosmossdk.io/core/appmodule"
	"cosmossdk.io/core/store"
	"cosmossdk.io/depinject"
	"cosmossdk.io/depinject/appconfig"
	"github.com/cosmos/cosmos-sdk/codec"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"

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

	AccountKeeper   types.AccountKeeper
	BankKeeper      types.BankKeeper
	HubKeeper       types.HubKeeper
	EmissionKeeper  types.EmissionKeeper
	StakebookKeeper types.StakebookKeeper

	// Bound as soon as x/emission and x/timelock have these methods. Until then
	// the two actions that need them are refused.
	BuilderPayeeKeeper types.BuilderPayeeKeeper `optional:"true"`
	TimelockKeeper     types.TimelockKeeper     `optional:"true"`
}

// ModuleOutputs exposes the custody keeper, the app module, and the restriction
// x/bank installs to book what enters and leaves the accounts.
type ModuleOutputs struct {
	depinject.Out

	CustodyKeeper   keeper.Keeper
	Module          appmodule.AppModule
	SendRestriction banktypes.SendRestrictionFn
}

func ProvideModule(in ModuleInputs) ModuleOutputs {
	k := keeper.NewKeeper(in.StoreService, in.Cdc, in.AddressCodec, keeper.Dependencies{
		Account: in.AccountKeeper, Bank: in.BankKeeper, Hub: in.HubKeeper, Emission: in.EmissionKeeper, Stakebook: in.StakebookKeeper,
		BuilderPayee: in.BuilderPayeeKeeper, Timelock: in.TimelockKeeper,
	})
	return ModuleOutputs{CustodyKeeper: k, Module: NewAppModule(in.Cdc, k), SendRestriction: k.BookTransfer}
}
