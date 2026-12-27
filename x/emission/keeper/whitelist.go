package keeper

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"cosmossdk.io/collections"
	errorsmod "cosmossdk.io/errors"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/emission/types"
	"github.com/TrueOpen/node/x/shared/modulekit"
	shared "github.com/TrueOpen/node/x/shared/types"
)

const whitelistSecondsPerDay = int64(86_400)

// whitelistDay is the UTC day of the block. It reports false for a block
// without a usable time.
func whitelistDay(ctx context.Context) (uint64, bool) {
	seconds := sdk.UnwrapSDKContext(ctx).BlockTime().Unix()
	if seconds < 0 {
		return 0, false
	}
	return uint64(seconds / whitelistSecondsPerDay), true
}

// WhitelistEntryInForce returns the entry that applies to the current UTC day.
// An order must also match its standard_spec_hash to earn emission.
func (k Keeper) WhitelistEntryInForce(ctx context.Context, modelID []byte, profileVersion uint32) (types.WhitelistEntry, bool, error) {
	if len(modelID) != shared.Hash32KeySize {
		return types.WhitelistEntry{}, false, nil
	}
	key := modelKey(modelID, profileVersion)
	// A waiting entry is moved at the first block of its day. Reading it here as
	// well keeps the answer right if that step failed.
	pending, err := k.PendingWhitelist.Get(ctx, key)
	if err == nil {
		if day, ok := whitelistDay(ctx); ok && pending.EffectiveDay <= day {
			return pending, true, nil
		}
	} else if !errors.Is(err, collections.ErrNotFound) {
		return types.WhitelistEntry{}, false, err
	}
	entry, err := k.Whitelist.Get(ctx, key)
	if errors.Is(err, collections.ErrNotFound) {
		return types.WhitelistEntry{}, false, nil
	}
	return entry, err == nil, err
}

// IsWhitelisted reports whether orders of the model profile may earn emission
// today.
func (k Keeper) IsWhitelisted(ctx context.Context, modelID []byte, profileVersion uint32) (bool, error) {
	_, listed, err := k.WhitelistedSpec(ctx, modelID, profileVersion)
	return listed, err
}

// WhitelistedSpec reports whether orders of the model profile may earn emission
// today, and the standard_spec_hash an order must have been admitted with.
func (k Keeper) WhitelistedSpec(ctx context.Context, modelID []byte, profileVersion uint32) (standardSpecHash []byte, listed bool, err error) {
	entry, found, err := k.WhitelistEntryInForce(ctx, modelID, profileVersion)
	if err != nil || !found || entry.Status != types.WhitelistStatus_WHITELIST_STATUS_ACTIVE {
		return nil, false, err
	}
	return entry.StandardSpecHash, true, nil
}

// IsSubsidyPayer reports whether the payer's orders earn no emission.
func (k Keeper) IsSubsidyPayer(ctx context.Context, payer string) (bool, error) {
	return k.SubsidyPayers.Has(ctx, payer)
}

// activeWhitelist returns the ACTIVE entries in force on a day, in a fixed order. It
// reads waiting entries that are due as well, as WhitelistEntryInForce does.
func (k Keeper) activeWhitelist(ctx context.Context, day uint64) ([]types.WhitelistEntry, error) {
	keys, inForce := []ModelKey{}, map[string]types.WhitelistEntry{}
	for _, table := range []struct {
		rows    collections.Map[ModelKey, types.WhitelistEntry]
		pending bool
	}{{k.Whitelist, false}, {k.PendingWhitelist, true}} {
		if err := table.rows.Walk(ctx, nil, func(key ModelKey, entry types.WhitelistEntry) (bool, error) {
			if table.pending && entry.EffectiveDay > day {
				return false, nil
			}
			index := modelGateIndexKey(entry.ModelId, entry.ProfileVersion)
			if _, known := inForce[index]; !known {
				keys = append(keys, key)
			}
			inForce[index] = entry
			return false, nil
		}); err != nil {
			return nil, err
		}
	}
	var active []types.WhitelistEntry
	for _, key := range keys {
		entry := inForce[modelGateIndexKey(key.K1(), key.K2())]
		if entry.Status == types.WhitelistStatus_WHITELIST_STATUS_ACTIVE {
			active = append(active, entry)
		}
	}
	return active, nil
}

// applyPendingWhitelist moves the entries whose day has come. The number of
// rows is bounded by MaxWhitelistEntries.
func (k Keeper) applyPendingWhitelist(ctx context.Context, day uint64) error {
	var due []types.WhitelistEntry
	if err := k.PendingWhitelist.Walk(ctx, nil, func(_ ModelKey, entry types.WhitelistEntry) (bool, error) {
		if entry.EffectiveDay <= day {
			due = append(due, entry)
		}
		return false, nil
	}); err != nil {
		return err
	}
	for _, entry := range due {
		if err := k.Whitelist.Set(ctx, whitelistKey(entry), entry); err != nil {
			return err
		}
		if err := k.PendingWhitelist.Remove(ctx, whitelistKey(entry)); err != nil {
			return err
		}
	}
	return nil
}

func (k Keeper) requireWhitelistAuthority(ctx context.Context, authority string) error {
	if !k.Enabled(ctx) {
		return types.ErrDisabled
	}
	raw, err := k.addressCodec.StringToBytes(authority)
	if err != nil {
		return errorsmod.Wrap(types.ErrInvalidAuthority, err.Error())
	}
	if !bytes.Equal(raw, k.authority) {
		return errorsmod.Wrapf(types.ErrInvalidAuthority, "%s is not the authority", authority)
	}
	return nil
}

func (m *msgServer) SetWhitelistEntry(ctx context.Context, req *types.MsgSetWhitelistEntry) (*types.MsgSetWhitelistEntryResponse, error) {
	if req == nil {
		return nil, errorsmod.Wrap(types.ErrInvalidWhitelistEntry, "empty request")
	}
	if err := m.k.requireWhitelistAuthority(ctx, req.Authority); err != nil {
		return nil, err
	}
	entry := req.Entry
	if err := entry.Validate(); err != nil {
		return nil, errorsmod.Wrap(types.ErrInvalidWhitelistEntry, err.Error())
	}
	if err := entry.ValidateReference(); err != nil {
		return nil, errorsmod.Wrap(types.ErrInvalidWhitelistEntry, err.Error())
	}
	if entry.EffectiveDay != 0 {
		return nil, errorsmod.Wrap(types.ErrInvalidWhitelistEntry, "effective_day is set by the chain and must be zero")
	}
	day, ok := whitelistDay(ctx)
	if !ok {
		return nil, errorsmod.Wrap(types.ErrInvalidWhitelistEntry, "the block has no valid time")
	}
	entry.EffectiveDay = day + 1

	// An entry that is due but not moved yet must not be lost to the new one.
	if err := m.k.applyPendingWhitelist(ctx, day); err != nil {
		return nil, err
	}
	key := whitelistKey(entry)
	response := &types.MsgSetWhitelistEntryResponse{Status: shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, EffectiveDay: entry.EffectiveDay}
	waiting, err := m.k.PendingWhitelist.Get(ctx, key)
	isWaiting := err == nil
	if err != nil && !errors.Is(err, collections.ErrNotFound) {
		return nil, err
	}
	if isWaiting && sameWhitelistEntry(waiting, entry) {
		response.Status = shared.MutationStatusV1_MUTATION_STATUS_V1_NOOP
		return response, nil
	}
	known, err := m.k.Whitelist.Has(ctx, key)
	if err != nil {
		return nil, err
	}
	if !known && !isWaiting {
		size, err := m.k.whitelistSize(ctx)
		if err != nil {
			return nil, err
		}
		if size >= types.MaxWhitelistEntries {
			return nil, errorsmod.Wrapf(types.ErrWhitelistFull, "at most %d models", types.MaxWhitelistEntries)
		}
	}
	if err := m.k.PendingWhitelist.Set(ctx, key, entry); err != nil {
		return nil, err
	}
	return response, sdk.UnwrapSDKContext(ctx).EventManager().EmitTypedEvent(&types.EventWhitelistEntrySet{Entry: entry})
}

func sameWhitelistEntry(a, b types.WhitelistEntry) bool {
	first, errFirst := a.Marshal()
	second, errSecond := b.Marshal()
	return errFirst == nil && errSecond == nil && bytes.Equal(first, second)
}

func (m *msgServer) SetSubsidyPayer(ctx context.Context, req *types.MsgSetSubsidyPayer) (*types.MsgSetSubsidyPayerResponse, error) {
	if req == nil {
		return nil, errorsmod.Wrap(types.ErrInvalidSubsidyPayer, "empty request")
	}
	if err := m.k.requireWhitelistAuthority(ctx, req.Authority); err != nil {
		return nil, err
	}
	if _, _, err := shared.CanonicalAddress(m.k.addressCodec, "payer_address", req.PayerAddress); err != nil {
		return nil, errorsmod.Wrap(types.ErrInvalidSubsidyPayer, err.Error())
	}
	registered, err := m.k.SubsidyPayers.Has(ctx, req.PayerAddress)
	if err != nil {
		return nil, err
	}
	if registered == req.Registered {
		return &types.MsgSetSubsidyPayerResponse{Status: shared.MutationStatusV1_MUTATION_STATUS_V1_NOOP}, nil
	}
	if req.Registered {
		err = m.k.addSubsidyPayer(ctx, req.PayerAddress)
	} else {
		err = m.k.SubsidyPayers.Remove(ctx, req.PayerAddress)
	}
	if err != nil {
		return nil, err
	}
	return &types.MsgSetSubsidyPayerResponse{Status: shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED},
		sdk.UnwrapSDKContext(ctx).EventManager().EmitTypedEvent(&types.EventSubsidyPayerSet{
			PayerAddress: req.PayerAddress, Registered: req.Registered,
		})
}

func (k Keeper) addSubsidyPayer(ctx context.Context, payer string) error {
	count := 0
	if err := k.SubsidyPayers.Walk(ctx, nil, func(string, types.SubsidyPayer) (bool, error) {
		count++
		return false, nil
	}); err != nil {
		return err
	}
	if count >= types.MaxSubsidyPayers {
		return errorsmod.Wrapf(types.ErrWhitelistFull, "at most %d subsidy payers", types.MaxSubsidyPayers)
	}
	height := sdk.UnwrapSDKContext(ctx).BlockHeight()
	if height < 0 {
		return fmt.Errorf("negative block height %d", height)
	}
	return k.SubsidyPayers.Set(ctx, payer, types.SubsidyPayer{PayerAddress: payer, RegisteredHeight: uint64(height)})
}

func (q *queryServer) Whitelist(ctx context.Context, _ *types.QueryWhitelistRequest) (*types.QueryWhitelistResponse, error) {
	entries, err := modulekit.ExportRows(ctx, "whitelist", q.k.Whitelist)
	if err != nil {
		return nil, err
	}
	pending, err := modulekit.ExportRows(ctx, "pending_whitelist", q.k.PendingWhitelist)
	if err != nil {
		return nil, err
	}
	return &types.QueryWhitelistResponse{Entries: entries, Pending: pending}, nil
}

func (q *queryServer) SubsidyPayers(ctx context.Context, _ *types.QuerySubsidyPayersRequest) (*types.QuerySubsidyPayersResponse, error) {
	payers, err := modulekit.ExportRows(ctx, "subsidy_payers", q.k.SubsidyPayers)
	if err != nil {
		return nil, err
	}
	return &types.QuerySubsidyPayersResponse{Payers: payers}, nil
}
