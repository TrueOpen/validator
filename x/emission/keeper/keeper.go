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

	"github.com/TrueOpen/node/x/emission/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// Keeper owns the issuance of the native token. Each embedded store is
// declared, imported and exported in its own file.
type Keeper struct {
	cdc             codec.Codec
	addressCodec    address.Codec
	authority       []byte
	authKeeper      types.AuthKeeper
	bankKeeper      types.BankKeeper
	hubKeeper       types.HubKeeper
	stakebookKeeper types.StakebookKeeper

	Schema             collections.Schema
	Params             collections.Item[types.EmissionParamsV1]
	ParamsMeta         collections.Item[types.EmissionParamsMetaState]
	NextParams         collections.Item[types.EmissionParamsV1]
	NextParamsMeta     collections.Item[types.EmissionParamsMetaState]
	NextValidatorFloor collections.Item[shared.Amount]
	MintLedger         collections.Item[types.MintLedger]

	DayStore
	RewardStore
	VestingStore
	WhitelistStore
	EligibilityStore
	RewardCapStore
	RecordDayStore
}

func NewKeeper(
	storeService store.KVStoreService,
	cdc codec.Codec,
	addressCodec address.Codec,
	authority []byte,
	authKeeper types.AuthKeeper,
	bankKeeper types.BankKeeper,
	hubKeeper types.HubKeeper,
	stakebookKeeper types.StakebookKeeper,
) Keeper {
	if _, err := addressCodec.BytesToString(authority); err != nil {
		panic(fmt.Sprintf("invalid emission authority address %x: %v", authority, err))
	}
	sb := collections.NewSchemaBuilder(storeService)
	k := Keeper{
		cdc:             cdc,
		addressCodec:    addressCodec,
		authority:       bytes.Clone(authority),
		authKeeper:      authKeeper,
		bankKeeper:      bankKeeper,
		hubKeeper:       hubKeeper,
		stakebookKeeper: stakebookKeeper,

		Params:             collections.NewItem(sb, types.ParamsKey, "params", codec.CollValue[types.EmissionParamsV1](cdc)),
		ParamsMeta:         collections.NewItem(sb, types.ParamsMetaKey, "params_meta", codec.CollValue[types.EmissionParamsMetaState](cdc)),
		NextParams:         collections.NewItem(sb, types.NextParamsKey, "next_params", codec.CollValue[types.EmissionParamsV1](cdc)),
		NextParamsMeta:     collections.NewItem(sb, types.NextParamsMetaKey, "next_params_meta", codec.CollValue[types.EmissionParamsMetaState](cdc)),
		NextValidatorFloor: collections.NewItem(sb, types.NextValidatorFloorKey, "next_validator_floor", codec.CollValue[shared.Amount](cdc)),
		MintLedger:         collections.NewItem(sb, types.MintLedgerKey, "mint_ledger", codec.CollValue[types.MintLedger](cdc)),

		DayStore:         newDayStore(sb, cdc, addressCodec),
		RewardStore:      newRewardStore(sb, cdc, addressCodec),
		VestingStore:     newVestingStore(sb, cdc),
		WhitelistStore:   newWhitelistStore(sb, cdc, addressCodec),
		EligibilityStore: newEligibilityStore(sb, addressCodec),
		RewardCapStore:   newRewardCapStore(sb, addressCodec),
		RecordDayStore:   newRecordDayStore(sb, cdc, addressCodec),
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
