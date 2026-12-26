package keeper

import (
	"bytes"
	"context"
	"fmt"

	"cosmossdk.io/collections"
	"cosmossdk.io/core/address"
	"cosmossdk.io/core/store"
	"github.com/cosmos/cosmos-sdk/baseapp"
	"github.com/cosmos/cosmos-sdk/codec"

	"github.com/TrueOpen/node/x/shared/modulekit"
	"github.com/TrueOpen/node/x/timelock/types"
)

// Keeper holds passed governance messages until their delay is over.
type Keeper struct {
	cdc          codec.Codec
	addressCodec address.Codec
	authority    []byte
	router       baseapp.MessageRouter

	Schema          collections.Schema
	Params          collections.Item[types.TimelockParamsV1]
	ParamsMeta      collections.Item[types.TimelockParamsMetaState]
	Operations      collections.Map[uint64, types.QueuedOperation]
	NextOperationID collections.Item[uint64]
}

func NewKeeper(
	storeService store.KVStoreService,
	cdc codec.Codec,
	addressCodec address.Codec,
	authority []byte,
	router baseapp.MessageRouter,
) Keeper {
	if _, err := addressCodec.BytesToString(authority); err != nil {
		panic(fmt.Sprintf("invalid timelock authority address %x: %v", authority, err))
	}
	sb := collections.NewSchemaBuilder(storeService)
	k := Keeper{
		cdc:             cdc,
		addressCodec:    addressCodec,
		authority:       bytes.Clone(authority),
		router:          router,
		Params:          collections.NewItem(sb, types.ParamsKey, "params", codec.CollValue[types.TimelockParamsV1](cdc)),
		ParamsMeta:      collections.NewItem(sb, types.ParamsMetaKey, "params_meta", codec.CollValue[types.TimelockParamsMetaState](cdc)),
		Operations:      collections.NewMap(sb, types.OperationsPrefix, "operations", collections.Uint64Key, codec.CollValue[types.QueuedOperation](cdc)),
		NextOperationID: collections.NewItem(sb, types.NextOperationIDKey, "next_operation_id", collections.Uint64Value),
	}
	schema, err := sb.Build()
	if err != nil {
		panic(err)
	}
	k.Schema = schema
	return k
}

func (k Keeper) InitGenesis(ctx context.Context, gs types.GenesisState) error {
	if err := gs.Validate(); err != nil {
		return err
	}
	if err := k.Params.Set(ctx, gs.Params); err != nil {
		return err
	}
	if err := k.ParamsMeta.Set(ctx, gs.ParamsMeta); err != nil {
		return err
	}
	if err := k.NextOperationID.Set(ctx, gs.NextOperationId); err != nil {
		return err
	}
	return modulekit.ImportRows(ctx, "operations", k.Operations, gs.Operations,
		func(v types.QueuedOperation) uint64 { return v.Id })
}

func (k Keeper) ExportGenesis(ctx context.Context) (*types.GenesisState, error) {
	gs := &types.GenesisState{}
	var err error
	if gs.Params, err = k.Params.Get(ctx); err != nil {
		return nil, err
	}
	if gs.ParamsMeta, err = k.ParamsMeta.Get(ctx); err != nil {
		return nil, err
	}
	if gs.NextOperationId, err = k.NextOperationID.Get(ctx); err != nil {
		return nil, err
	}
	if gs.Operations, err = modulekit.ExportRows(ctx, "operations", k.Operations); err != nil {
		return nil, err
	}
	return gs, nil
}

// EndBlocker executes the operations that are due. Nothing can be queued yet.
func (k Keeper) EndBlocker(context.Context) error { return nil }
