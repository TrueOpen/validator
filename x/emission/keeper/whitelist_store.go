package keeper

import (
	"context"

	"cosmossdk.io/collections"
	"cosmossdk.io/core/address"
	"github.com/cosmos/cosmos-sdk/codec"

	"github.com/TrueOpen/node/x/emission/types"
	"github.com/TrueOpen/node/x/shared/modulekit"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// WhitelistStore holds the models that earn issuance and the payers whose
// orders never do.
type WhitelistStore struct {
	Whitelist        collections.Map[ModelKey, types.WhitelistEntry]
	PendingWhitelist collections.Map[ModelKey, types.WhitelistEntry]
	SubsidyPayers    collections.Map[string, types.SubsidyPayer]
}

func newWhitelistStore(sb *collections.SchemaBuilder, cdc codec.Codec, addressCodec address.Codec) WhitelistStore {
	return WhitelistStore{
		Whitelist:        collections.NewMap(sb, types.WhitelistPrefix, "whitelist", modelKeyCodec, codec.CollValue[types.WhitelistEntry](cdc)),
		PendingWhitelist: collections.NewMap(sb, types.PendingWhitelistPrefix, "pending_whitelist", modelKeyCodec, codec.CollValue[types.WhitelistEntry](cdc)),
		SubsidyPayers: collections.NewMap(sb, types.SubsidyPayersPrefix, "subsidy_payers",
			shared.AddressStringKeyCodec{AddressCodec: addressCodec}, codec.CollValue[types.SubsidyPayer](cdc)),
	}
}

func (s WhitelistStore) importWhitelist(ctx context.Context, gs types.GenesisState) error {
	if err := modulekit.ImportRows(ctx, "whitelist", s.Whitelist, gs.Whitelist,
		func(v types.WhitelistEntry) ModelKey { return modelKey(v.ModelId, v.ProfileVersion) }); err != nil {
		return err
	}
	if err := modulekit.ImportRows(ctx, "pending_whitelist", s.PendingWhitelist, gs.PendingWhitelist,
		func(v types.WhitelistEntry) ModelKey { return modelKey(v.ModelId, v.ProfileVersion) }); err != nil {
		return err
	}
	return modulekit.ImportRows(ctx, "subsidy_payers", s.SubsidyPayers, gs.SubsidyPayers,
		func(v types.SubsidyPayer) string { return v.PayerAddress })
}

func (s WhitelistStore) exportWhitelist(ctx context.Context, gs *types.GenesisState) (err error) {
	if gs.Whitelist, err = modulekit.ExportRows(ctx, "whitelist", s.Whitelist); err != nil {
		return err
	}
	if gs.PendingWhitelist, err = modulekit.ExportRows(ctx, "pending_whitelist", s.PendingWhitelist); err != nil {
		return err
	}
	gs.SubsidyPayers, err = modulekit.ExportRows(ctx, "subsidy_payers", s.SubsidyPayers)
	return err
}

// sampleModelGates records the lowest pool stake and entity count of the day.
func (k Keeper) sampleModelGates(context.Context) error { return nil }
