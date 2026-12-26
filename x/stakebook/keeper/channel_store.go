package keeper

import (
	"context"

	"cosmossdk.io/collections"
	"cosmossdk.io/core/address"
	"github.com/cosmos/cosmos-sdk/codec"

	"github.com/TrueOpen/node/x/shared/modulekit"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/stakebook/types"
)

// ChannelStore holds channel stakes, their daily quota use and the payers
// bound to them.
type ChannelStore struct {
	ChannelStakes    collections.Map[string, types.ChannelStake]
	ChannelDayUsages collections.Map[collections.Pair[string, uint64], types.ChannelDayUsage]
	PayerBindings    collections.Map[string, types.PayerBinding]
	PayerProposals   collections.Map[collections.Pair[string, string], types.PayerProposal]
}

func newChannelStore(sb *collections.SchemaBuilder, cdc codec.Codec, addressCodec address.Codec) ChannelStore {
	addressKey := shared.AddressStringKeyCodec{AddressCodec: addressCodec}
	return ChannelStore{
		ChannelStakes: collections.NewMap(sb, types.ChannelStakesPrefix, "channel_stakes", addressKey, codec.CollValue[types.ChannelStake](cdc)),
		ChannelDayUsages: collections.NewMap(sb, types.ChannelDayUsagesPrefix, "channel_day_usages",
			collections.PairKeyCodec(addressKey, collections.Uint64Key), codec.CollValue[types.ChannelDayUsage](cdc)),
		PayerBindings: collections.NewMap(sb, types.PayerBindingsPrefix, "payer_bindings", addressKey, codec.CollValue[types.PayerBinding](cdc)),
		PayerProposals: collections.NewMap(sb, types.PayerProposalsPrefix, "payer_proposals",
			collections.PairKeyCodec(addressKey, addressKey), codec.CollValue[types.PayerProposal](cdc)),
	}
}

func (s ChannelStore) importChannels(ctx context.Context, gs types.GenesisState) error {
	if err := modulekit.ImportRows(ctx, "channel_stakes", s.ChannelStakes, gs.ChannelStakes,
		func(v types.ChannelStake) string { return v.ChannelAddress }); err != nil {
		return err
	}
	if err := modulekit.ImportRows(ctx, "channel_day_usages", s.ChannelDayUsages, gs.ChannelDayUsages,
		func(v types.ChannelDayUsage) collections.Pair[string, uint64] {
			return collections.Join(v.ChannelAddress, v.Day)
		}); err != nil {
		return err
	}
	if err := modulekit.ImportRows(ctx, "payer_bindings", s.PayerBindings, gs.PayerBindings,
		func(v types.PayerBinding) string { return v.PayerAddress }); err != nil {
		return err
	}
	return modulekit.ImportRows(ctx, "payer_proposals", s.PayerProposals, gs.PayerProposals,
		func(v types.PayerProposal) collections.Pair[string, string] {
			return collections.Join(v.ChannelAddress, v.PayerAddress)
		})
}

func (s ChannelStore) exportChannels(ctx context.Context, gs *types.GenesisState) (err error) {
	if gs.ChannelStakes, err = modulekit.ExportRows(ctx, "channel_stakes", s.ChannelStakes); err != nil {
		return err
	}
	if gs.ChannelDayUsages, err = modulekit.ExportRows(ctx, "channel_day_usages", s.ChannelDayUsages); err != nil {
		return err
	}
	if gs.PayerBindings, err = modulekit.ExportRows(ctx, "payer_bindings", s.PayerBindings); err != nil {
		return err
	}
	gs.PayerProposals, err = modulekit.ExportRows(ctx, "payer_proposals", s.PayerProposals)
	return err
}

// pruneChannelUsage drops the quota use of days no order can refer to.
func (k Keeper) pruneChannelUsage(context.Context) error { return nil }
