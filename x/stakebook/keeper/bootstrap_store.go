package keeper

import (
	"context"

	"cosmossdk.io/collections"
	collcodec "cosmossdk.io/collections/codec"
	"cosmossdk.io/core/address"
	"github.com/cosmos/cosmos-sdk/codec"

	"github.com/TrueOpen/node/x/shared/modulekit"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/stakebook/types"
)

// Prefixes 38-41 of the bootstrap range; 42-47 are free.
var (
	bootstrapExpiryPrefix      = collections.NewPrefix(38)
	blacklistFingerprintPrefix = collections.NewPrefix(39)
	bootstrapExpiryCursorKey   = collections.NewPrefix(40)
	bootstrapWaitingPrefix     = collections.NewPrefix(41)
)

// roleKey is an address and a StakeRole.
type roleKey = collections.Pair[string, uint32]

// expiryKey is an expiry day, an address and a StakeRole.
type expiryKey = collections.Triple[uint64, string, uint32]

// BootstrapStore holds the bootstrap funds on loan, their history and the
// addresses that may not get any.
type BootstrapStore struct {
	BootstrapSlots      collections.Map[roleKey, types.BootstrapSlot]
	BootstrapPool       collections.Item[types.BootstrapPool]
	BootstrapHistory    collections.Map[uint64, types.BootstrapHistoryEntry]
	Blacklist           collections.Map[string, types.BlacklistEntry]
	NextAllocationID    collections.Item[uint64]
	NextHistorySequence collections.Item[uint64]

	// Derived from the rows above and rebuilt on import.
	BootstrapByExpiry      collections.KeySet[expiryKey]
	BlacklistByFingerprint collections.KeySet[collections.Pair[[]byte, string]]
	// BootstrapExpiryCursor is the last expired slot looked at. It exists only
	// while more slots are due than one block may handle, and is not exported: a
	// chain that starts from an export begins with the oldest slot.
	BootstrapExpiryCursor collections.Item[expiryKey]
	// BootstrapWaiting marks the expired slots of GPU nodes with open work which
	// the hub was told about. It is not exported either; the hub is told again.
	BootstrapWaiting collections.KeySet[roleKey]
}

func newBootstrapStore(sb *collections.SchemaBuilder, cdc codec.Codec, addressCodec address.Codec) BootstrapStore {
	addressKey := shared.AddressStringKeyCodec{AddressCodec: addressCodec}
	expiryCodec := collections.TripleKeyCodec(collections.Uint64Key, addressKey, collections.Uint32Key)
	return BootstrapStore{
		BootstrapSlots: collections.NewMap(sb, types.BootstrapSlotsPrefix, "bootstrap_slots",
			collections.PairKeyCodec(addressKey, collections.Uint32Key), codec.CollValue[types.BootstrapSlot](cdc)),
		BootstrapPool:       collections.NewItem(sb, types.BootstrapPoolKey, "bootstrap_pool", codec.CollValue[types.BootstrapPool](cdc)),
		BootstrapHistory:    collections.NewMap(sb, types.BootstrapHistoryPrefix, "bootstrap_history", collections.Uint64Key, codec.CollValue[types.BootstrapHistoryEntry](cdc)),
		Blacklist:           collections.NewMap(sb, types.BlacklistPrefix, "blacklist", addressKey, codec.CollValue[types.BlacklistEntry](cdc)),
		NextAllocationID:    collections.NewItem(sb, types.NextAllocationIDKey, "next_allocation_id", collections.Uint64Value),
		NextHistorySequence: collections.NewItem(sb, types.NextHistorySequenceKey, "next_history_sequence", collections.Uint64Value),

		BootstrapByExpiry: collections.NewKeySet(sb, bootstrapExpiryPrefix, "bootstrap_by_expiry", expiryCodec),
		BlacklistByFingerprint: collections.NewKeySet(sb, blacklistFingerprintPrefix, "blacklist_by_fingerprint",
			collections.PairKeyCodec(collections.BytesKey, addressKey)),
		BootstrapExpiryCursor: collections.NewItem(sb, bootstrapExpiryCursorKey, "bootstrap_expiry_cursor", collcodec.KeyToValueCodec(expiryCodec)),
		BootstrapWaiting:      collections.NewKeySet(sb, bootstrapWaitingPrefix, "bootstrap_waiting", collections.PairKeyCodec(addressKey, collections.Uint32Key)),
	}
}

func (s BootstrapStore) importRows(ctx context.Context, gs types.GenesisState) error {
	if err := modulekit.ImportRows(ctx, "bootstrap_slots", s.BootstrapSlots, gs.BootstrapSlots,
		func(v types.BootstrapSlot) roleKey { return collections.Join(v.Address, uint32(v.Role)) }); err != nil {
		return err
	}
	for _, slot := range gs.BootstrapSlots {
		if err := s.BootstrapByExpiry.Set(ctx, slotExpiryKey(slot)); err != nil {
			return err
		}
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
	for _, entry := range gs.Blacklist {
		if knownFingerprint(entry.KeyFingerprint) {
			if err := s.BlacklistByFingerprint.Set(ctx, collections.Join(entry.KeyFingerprint, entry.Address)); err != nil {
				return err
			}
		}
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

func slotExpiryKey(slot types.BootstrapSlot) expiryKey {
	return collections.Join3(slot.ExpiryDay, slot.Address, uint32(slot.Role))
}
