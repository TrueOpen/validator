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
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/shared/modulekit"
	"github.com/TrueOpen/node/x/timelock/types"
)

// Keeper holds passed governance messages until their delay is over.
type Keeper struct {
	cdc          codec.Codec
	addressCodec address.Codec
	authority    []byte
	router       baseapp.MessageRouter
	// late is shared by all copies of the keeper.
	late *lateDependencies

	Schema          collections.Schema
	Params          collections.Item[types.TimelockParamsV1]
	ParamsMeta      collections.Item[types.TimelockParamsMetaState]
	Operations      collections.Map[uint64, types.QueuedOperation]
	NextOperationID collections.Item[uint64]
	// Queue holds (executable_time, id) of every queued operation.
	Queue collections.KeySet[queueKey]
	// PendingCanceller is the address that may take the seat of the canceller.
	PendingCanceller collections.Item[string]
	// Emergency is what the emergency lane remembers.
	Emergency collections.Item[types.EmergencyLaneState]
}

// lateDependencies holds what depinject cannot give, because x/custody needs this
// module.
type lateDependencies struct {
	checkCanceller func(ctx context.Context, address string) error
	emergency      EmergencyDeps
}

// SetCancellerCheck sets what refuses a new canceller, an empty one included. The
// application calls it once while it is built.
func (k Keeper) SetCancellerCheck(check func(ctx context.Context, address string) error) {
	k.late.checkCanceller = check
}

// CheckWiring fails when the application forgot SetCancellerCheck.
func (k Keeper) CheckWiring() error {
	if k.late == nil || k.late.checkCanceller == nil {
		return fmt.Errorf("timelock: SetCancellerCheck was not called")
	}
	if deps := k.late.emergency; deps.Upgrades == nil || deps.Seats == nil || deps.Validators == nil {
		return fmt.Errorf("timelock: SetEmergencyDeps was not called")
	}
	return nil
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
		late:            &lateDependencies{},
		Params:          collections.NewItem(sb, types.ParamsKey, "params", codec.CollValue[types.TimelockParamsV1](cdc)),
		ParamsMeta:      collections.NewItem(sb, types.ParamsMetaKey, "params_meta", codec.CollValue[types.TimelockParamsMetaState](cdc)),
		Operations:      collections.NewMap(sb, types.OperationsPrefix, "operations", collections.Uint64Key, newOperationCodec(cdc)),
		NextOperationID: collections.NewItem(sb, types.NextOperationIDKey, "next_operation_id", collections.Uint64Value),
		Queue: collections.NewKeySet(sb, types.QueuePrefix, "queue",
			collections.PairKeyCodec(collections.Uint64Key, collections.Uint64Key)),
		PendingCanceller: collections.NewItem(sb, types.PendingCancellerKey, "pending_canceller", collections.StringValue),
		Emergency:        collections.NewItem(sb, types.EmergencyKey, "emergency", codec.CollValue[types.EmergencyLaneState](cdc)),
	}
	schema, err := sb.Build()
	if err != nil {
		panic(err)
	}
	k.Schema = schema
	return k
}

// checkParams adds to the stateless rules the minimum delay of this chain, and
// that the canceller is one of its accounts. With another address prefix nobody
// could ever cancel.
func (k Keeper) checkParams(ctx context.Context, params types.TimelockParamsV1) error {
	if err := params.ValidateForChain(sdk.UnwrapSDKContext(ctx).ChainID()); err != nil {
		return err
	}
	if params.CancellerAddress == "" {
		return nil
	}
	if _, err := k.addressCodec.StringToBytes(params.CancellerAddress); err != nil {
		return fmt.Errorf("canceller_address: %w", err)
	}
	return nil
}

func (k Keeper) InitGenesis(ctx context.Context, gs types.GenesisState) error {
	if err := gs.Validate(); err != nil {
		return err
	}
	if err := k.checkParams(ctx, gs.Params); err != nil {
		return err
	}
	if gs.PendingCancellerAddress != "" {
		if _, err := k.addressCodec.StringToBytes(gs.PendingCancellerAddress); err != nil {
			return fmt.Errorf("pending_canceller_address: %w", err)
		}
		if err := k.PendingCanceller.Set(ctx, gs.PendingCancellerAddress); err != nil {
			return err
		}
	}
	if gs.Emergency != nil {
		// The validators choose the binary they start the exported state with, and
		// x/upgrade does not export its plan. An upgrade that was open has to be
		// proposed again.
		lane := *gs.Emergency
		if lane.Latest.Open() {
			latest := *lane.Latest
			latest.Status, latest.FinishReason = types.EmergencyStatus_EMERGENCY_STATUS_OBSOLETE, "the chain was started from an export"
			latest.FinishedHeight = uint64(max(sdk.UnwrapSDKContext(ctx).BlockHeight(), 1))
			lane.Latest = &latest
		}
		if err := k.Emergency.Set(ctx, lane); err != nil {
			return err
		}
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
	if err := modulekit.ImportRows(ctx, "operations", k.Operations, gs.Operations,
		func(v types.QueuedOperation) uint64 { return v.Id }); err != nil {
		return err
	}
	for _, operation := range gs.Operations {
		if operation.Status != types.OperationStatus_OPERATION_STATUS_QUEUED {
			continue
		}
		if err := k.Queue.Set(ctx, queueKeyOf(operation)); err != nil {
			return err
		}
	}
	return nil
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
	if gs.PendingCancellerAddress, err = k.pendingCanceller(ctx); err != nil {
		return nil, err
	}
	if lane, found, err := k.lane(ctx); err != nil {
		return nil, err
	} else if found {
		gs.Emergency = &lane
	}
	if gs.Operations, err = modulekit.ExportRows(ctx, "operations", k.Operations); err != nil {
		return nil, err
	}
	return gs, gs.UnpackInterfaces(k.cdc)
}
