package keeper

import (
	"context"

	"cosmossdk.io/collections"
	"cosmossdk.io/core/address"
	"cosmossdk.io/core/store"
	"github.com/cosmos/cosmos-sdk/codec"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/custody/types"
	"github.com/TrueOpen/node/x/shared/modulekit"
)

// Keeper owns the shared accounts that need several members to agree.
type Keeper struct {
	cdc             codec.Codec
	addressCodec    address.Codec
	bankKeeper      types.BankKeeper
	hubKeeper       types.HubKeeper
	emissionKeeper  types.EmissionKeeper
	stakebookKeeper types.StakebookKeeper

	Schema         collections.Schema
	Custodies      collections.Map[uint64, types.Custody]
	Proposals      collections.Map[uint64, types.CustodyProposal]
	DayUsages      collections.Map[collections.Pair[uint64, uint64], types.CustodyDayUsage]
	Totals         collections.Map[uint64, types.CustodyTotals]
	NextProposalID collections.Item[uint64]
}

func NewKeeper(
	storeService store.KVStoreService,
	cdc codec.Codec,
	addressCodec address.Codec,
	bankKeeper types.BankKeeper,
	hubKeeper types.HubKeeper,
	emissionKeeper types.EmissionKeeper,
	stakebookKeeper types.StakebookKeeper,
) Keeper {
	sb := collections.NewSchemaBuilder(storeService)
	k := Keeper{
		cdc:             cdc,
		addressCodec:    addressCodec,
		bankKeeper:      bankKeeper,
		hubKeeper:       hubKeeper,
		emissionKeeper:  emissionKeeper,
		stakebookKeeper: stakebookKeeper,

		Custodies: collections.NewMap(sb, types.CustodiesPrefix, "custodies", collections.Uint64Key, codec.CollValue[types.Custody](cdc)),
		Proposals: collections.NewMap(sb, types.ProposalsPrefix, "proposals", collections.Uint64Key, codec.CollValue[types.CustodyProposal](cdc)),
		DayUsages: collections.NewMap(sb, types.DayUsagesPrefix, "day_usages",
			collections.PairKeyCodec(collections.Uint64Key, collections.Uint64Key), codec.CollValue[types.CustodyDayUsage](cdc)),
		Totals:         collections.NewMap(sb, types.TotalsPrefix, "totals", collections.Uint64Key, codec.CollValue[types.CustodyTotals](cdc)),
		NextProposalID: collections.NewItem(sb, types.NextProposalIDKey, "next_proposal_id", collections.Uint64Value),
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

func (k Keeper) InitGenesis(ctx context.Context, gs types.GenesisState) error {
	if err := gs.Validate(); err != nil {
		return err
	}
	if err := modulekit.ImportRows(ctx, "custodies", k.Custodies, gs.Custodies,
		func(v types.Custody) uint64 { return v.Id }); err != nil {
		return err
	}
	if err := modulekit.ImportRows(ctx, "proposals", k.Proposals, gs.Proposals,
		func(v types.CustodyProposal) uint64 { return v.Id }); err != nil {
		return err
	}
	if err := modulekit.ImportRows(ctx, "day_usages", k.DayUsages, gs.DayUsages,
		func(v types.CustodyDayUsage) collections.Pair[uint64, uint64] {
			return collections.Join(v.CustodyId, v.Day)
		}); err != nil {
		return err
	}
	if err := modulekit.ImportRows(ctx, "totals", k.Totals, gs.Totals,
		func(v types.CustodyTotals) uint64 { return v.CustodyId }); err != nil {
		return err
	}
	return k.NextProposalID.Set(ctx, gs.NextProposalId)
}

func (k Keeper) ExportGenesis(ctx context.Context) (*types.GenesisState, error) {
	gs := &types.GenesisState{}
	var err error
	if gs.Custodies, err = modulekit.ExportRows(ctx, "custodies", k.Custodies); err != nil {
		return nil, err
	}
	if gs.Proposals, err = modulekit.ExportRows(ctx, "proposals", k.Proposals); err != nil {
		return nil, err
	}
	if gs.DayUsages, err = modulekit.ExportRows(ctx, "day_usages", k.DayUsages); err != nil {
		return nil, err
	}
	if gs.Totals, err = modulekit.ExportRows(ctx, "totals", k.Totals); err != nil {
		return nil, err
	}
	if gs.NextProposalId, err = k.NextProposalID.Get(ctx); err != nil {
		return nil, err
	}
	return gs, nil
}

// EndBlocker executes the proposals that are due. Nothing can be proposed yet.
func (k Keeper) EndBlocker(context.Context) error { return nil }
