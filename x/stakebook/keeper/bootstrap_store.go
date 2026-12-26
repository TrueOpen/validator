package keeper

import (
	"context"

	"cosmossdk.io/collections"
	"cosmossdk.io/core/address"
	"github.com/cosmos/cosmos-sdk/codec"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/shared/modulekit"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/stakebook/types"
)

// roleKey is an address and a StakeRole.
type roleKey = collections.Pair[string, uint32]

// BootstrapStore holds the bootstrap funds on loan, their history and the
// addresses that may not get any.
type BootstrapStore struct {
	BootstrapSlots      collections.Map[roleKey, types.BootstrapSlot]
	BootstrapPool       collections.Item[types.BootstrapPool]
	BootstrapHistory    collections.Map[uint64, types.BootstrapHistoryEntry]
	Blacklist           collections.Map[string, types.BlacklistEntry]
	NextAllocationID    collections.Item[uint64]
	NextHistorySequence collections.Item[uint64]
}

func newBootstrapStore(sb *collections.SchemaBuilder, cdc codec.Codec, addressCodec address.Codec) BootstrapStore {
	addressKey := shared.AddressStringKeyCodec{AddressCodec: addressCodec}
	return BootstrapStore{
		BootstrapSlots: collections.NewMap(sb, types.BootstrapSlotsPrefix, "bootstrap_slots",
			collections.PairKeyCodec(addressKey, collections.Uint32Key), codec.CollValue[types.BootstrapSlot](cdc)),
		BootstrapPool:       collections.NewItem(sb, types.BootstrapPoolKey, "bootstrap_pool", codec.CollValue[types.BootstrapPool](cdc)),
		BootstrapHistory:    collections.NewMap(sb, types.BootstrapHistoryPrefix, "bootstrap_history", collections.Uint64Key, codec.CollValue[types.BootstrapHistoryEntry](cdc)),
		Blacklist:           collections.NewMap(sb, types.BlacklistPrefix, "blacklist", addressKey, codec.CollValue[types.BlacklistEntry](cdc)),
		NextAllocationID:    collections.NewItem(sb, types.NextAllocationIDKey, "next_allocation_id", collections.Uint64Value),
		NextHistorySequence: collections.NewItem(sb, types.NextHistorySequenceKey, "next_history_sequence", collections.Uint64Value),
	}
}

func (s BootstrapStore) importBootstrap(ctx context.Context, gs types.GenesisState) error {
	if err := modulekit.ImportRows(ctx, "bootstrap_slots", s.BootstrapSlots, gs.BootstrapSlots,
		func(v types.BootstrapSlot) roleKey { return collections.Join(v.Address, uint32(v.Role)) }); err != nil {
		return err
	}
	if err := s.BootstrapPool.Set(ctx, gs.BootstrapPool); err != nil {
		return err
	}
	if err := modulekit.ImportRows(ctx, "bootstrap_history", s.BootstrapHistory, gs.BootstrapHistory,
		func(v types.BootstrapHistoryEntry) uint64 { return v.Sequence }); err != nil {
		return err
	}
	if err := modulekit.ImportRows(ctx, "blacklist", s.Blacklist, gs.Blacklist,
		func(v types.BlacklistEntry) string { return v.Address }); err != nil {
		return err
	}
	if err := s.NextAllocationID.Set(ctx, gs.NextAllocationId); err != nil {
		return err
	}
	return s.NextHistorySequence.Set(ctx, gs.NextHistorySequence)
}

func (s BootstrapStore) exportBootstrap(ctx context.Context, gs *types.GenesisState) (err error) {
	if gs.BootstrapSlots, err = modulekit.ExportRows(ctx, "bootstrap_slots", s.BootstrapSlots); err != nil {
		return err
	}
	if gs.BootstrapPool, err = s.BootstrapPool.Get(ctx); err != nil {
		return err
	}
	if gs.BootstrapHistory, err = modulekit.ExportRows(ctx, "bootstrap_history", s.BootstrapHistory); err != nil {
		return err
	}
	if gs.Blacklist, err = modulekit.ExportRows(ctx, "blacklist", s.Blacklist); err != nil {
		return err
	}
	if gs.NextAllocationId, err = s.NextAllocationID.Get(ctx); err != nil {
		return err
	}
	gs.NextHistorySequence, err = s.NextHistorySequence.Get(ctx)
	return err
}

// ReplaceBootstrap turns matured rewards into the holder's own stake.
func (k Keeper) ReplaceBootstrap(context.Context, uint64, string, sdk.AccAddress, uint32, uint64) (uint64, error) {
	return 0, types.ErrNotImplemented
}

// AllocateBootstrapFor lends bootstrap funds; operator must be the configured one.
func (k Keeper) AllocateBootstrapFor(_ context.Context, _, _ sdk.AccAddress, _ uint32, _, _ uint64) error {
	return types.ErrNotImplemented
}

// RecallBootstrapFor takes bootstrap funds back; operator must be the configured one.
func (k Keeper) RecallBootstrapFor(_ context.Context, _, _ sdk.AccAddress, _ uint32, _ uint64) error {
	return types.ErrNotImplemented
}

// expireBootstrap takes back a bounded number of loans that reached their last day.
func (k Keeper) expireBootstrap(context.Context) error { return nil }
