package keeper

import (
	"bytes"
	"context"
	"fmt"

	"cosmossdk.io/collections"
	"cosmossdk.io/core/address"
	"cosmossdk.io/core/store"
	"github.com/cosmos/cosmos-sdk/codec"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/stakebook/types"
)

// Keeper owns every stake of the native token except the GPU nodes' own
// deposits. Each embedded store is declared, imported and exported in its own
// file.
type Keeper struct {
	cdc          codec.Codec
	addressCodec address.Codec
	authority    []byte
	authKeeper   types.AuthKeeper
	bankKeeper   types.BankKeeper
	hubKeeper    types.HubKeeper

	Schema          collections.Schema
	Params          collections.Item[types.StakebookParamsV1]
	ParamsMeta      collections.Item[types.StakebookParamsMetaState]
	NextUnbondingID collections.Item[uint64]

	ChannelStore
	BootstrapStore
	OperatorStore
	VotingStore
}

func NewKeeper(
	storeService store.KVStoreService,
	cdc codec.Codec,
	addressCodec address.Codec,
	authority []byte,
	authKeeper types.AuthKeeper,
	bankKeeper types.BankKeeper,
	hubKeeper types.HubKeeper,
) Keeper {
	if _, err := addressCodec.BytesToString(authority); err != nil {
		panic(fmt.Sprintf("invalid stakebook authority address %x: %v", authority, err))
	}
	sb := collections.NewSchemaBuilder(storeService)
	k := Keeper{
		cdc:          cdc,
		addressCodec: addressCodec,
		authority:    bytes.Clone(authority),
		authKeeper:   authKeeper,
		bankKeeper:   bankKeeper,
		hubKeeper:    hubKeeper,

		Params:          collections.NewItem(sb, types.ParamsKey, "params", codec.CollValue[types.StakebookParamsV1](cdc)),
		ParamsMeta:      collections.NewItem(sb, types.ParamsMetaKey, "params_meta", codec.CollValue[types.StakebookParamsMetaState](cdc)),
		NextUnbondingID: collections.NewItem(sb, types.NextUnbondingIDKey, "next_unbonding_id", collections.Uint64Value),

		ChannelStore:   newChannelStore(sb, cdc, addressCodec),
		BootstrapStore: newBootstrapStore(sb, cdc, addressCodec),
		OperatorStore:  newOperatorStore(sb, cdc, addressCodec),
		VotingStore:    newVotingStore(sb, cdc, addressCodec),
	}
	schema, err := sb.Build()
	if err != nil {
		panic(err)
	}
	k.Schema = schema
	return k
}

// Enabled reports whether this chain has the native token.
func (k Keeper) Enabled(ctx context.Context) bool {
	return k.hubKeeper.GetHubParams(sdk.UnwrapSDKContext(ctx)).NativeTokenEnabled
}
