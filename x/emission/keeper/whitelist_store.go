package keeper

import (
	"context"
	"fmt"

	"cosmossdk.io/collections"
	collcodec "cosmossdk.io/collections/codec"
	"cosmossdk.io/core/address"
	"github.com/cosmos/cosmos-sdk/codec"

	"github.com/TrueOpen/node/x/emission/types"
	"github.com/TrueOpen/node/x/shared/modulekit"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// WhitelistStore holds the models that earn issuance, the payers whose orders
// never do, and what the model gate saw of the days that are not closed.
type WhitelistStore struct {
	Whitelist        collections.Map[ModelKey, types.WhitelistEntry]
	PendingWhitelist collections.Map[ModelKey, types.WhitelistEntry]
	SubsidyPayers    collections.Map[string, types.SubsidyPayer]

	// ModelGateSamples holds, per open day and model, the limits in force on the
	// day and, once the day is finished, the pool stake and entity count it closes
	// with. Other fields of the row stay zero. Genesis carries it inside the open
	// rows of day_model_flows.
	ModelGateSamples collections.Map[modelGateKey, types.DayModelFlow]
	// ModelGateTotals is the sum of the stakes of a finished day.
	ModelGateTotals collections.Map[uint64, uint64]
	// ModelGateReadings holds what each read of the pool gave, by the second of
	// the day it was taken. It is removed when the day is finished.
	ModelGateReadings collections.Map[modelGateReadingKey, modelGateReading]
	// ModelGateSeen is the last second seen of each day that is not finished.
	ModelGateSeen collections.Map[uint64, uint64]
	// ModelGateLast is the newest finished day of a model that had a reading.
	ModelGateLast collections.Map[ModelKey, types.DayModelFlow]

	// The items below are not exported: without them the pool is read once more.
	//
	// ModelGateScan is the day, the second and the pool snapshot of the last read.
	ModelGateScan collections.Item[collections.Triple[uint64, uint64, shared.Hash32Key]]
	// ModelGateOpened is the last day whose rows were opened.
	ModelGateOpened collections.Item[uint64]
	// ModelGateRetry is the height from which a failed read is tried again.
	ModelGateRetry collections.Item[int64]
}

type (
	modelGateKey        = collections.Pair[uint64, ModelKey]
	modelGateReadingKey = collections.Triple[uint64, ModelKey, uint64]
	// modelGateReading is the pool stake and the entity count of a model.
	modelGateReading = collections.Pair[uint64, uint32]
)

func newWhitelistStore(sb *collections.SchemaBuilder, cdc codec.Codec, addressCodec address.Codec) WhitelistStore {
	return WhitelistStore{
		Whitelist:        collections.NewMap(sb, types.WhitelistPrefix, "whitelist", modelKeyCodec, codec.CollValue[types.WhitelistEntry](cdc)),
		PendingWhitelist: collections.NewMap(sb, types.PendingWhitelistPrefix, "pending_whitelist", modelKeyCodec, codec.CollValue[types.WhitelistEntry](cdc)),
		SubsidyPayers: collections.NewMap(sb, types.SubsidyPayersPrefix, "subsidy_payers",
			shared.AddressStringKeyCodec{AddressCodec: addressCodec}, codec.CollValue[types.SubsidyPayer](cdc)),

		ModelGateSamples: collections.NewMap(sb, types.ModelGateSamplesPrefix, "model_gate_samples",
			collections.PairKeyCodec(collections.Uint64Key, modelKeyCodec), codec.CollValue[types.DayModelFlow](cdc)),
		ModelGateTotals: collections.NewMap(sb, types.ModelGateTotalsPrefix, "model_gate_totals", collections.Uint64Key, collections.Uint64Value),
		ModelGateReadings: collections.NewMap(sb, types.ModelGateReadingsPrefix, "model_gate_readings",
			collections.TripleKeyCodec(collections.Uint64Key, modelKeyCodec, collections.Uint64Key),
			collcodec.KeyToValueCodec(collections.PairKeyCodec(collections.Uint64Key, collections.Uint32Key))),
		ModelGateSeen: collections.NewMap(sb, types.ModelGateSeenPrefix, "model_gate_seen", collections.Uint64Key, collections.Uint64Value),
		ModelGateLast: collections.NewMap(sb, types.ModelGateLastPrefix, "model_gate_last", modelKeyCodec, codec.CollValue[types.DayModelFlow](cdc)),
		ModelGateScan: collections.NewItem(sb, types.ModelGateScanKey, "model_gate_scan",
			collcodec.KeyToValueCodec(collections.TripleKeyCodec(collections.Uint64Key, collections.Uint64Key, shared.Hash32KeyCodec))),
		ModelGateOpened: collections.NewItem(sb, types.ModelGateOpenedKey, "model_gate_opened", collections.Uint64Value),
		ModelGateRetry:  collections.NewItem(sb, types.ModelGateRetryKey, "model_gate_retry", collections.Int64Value),
	}
}

func whitelistKey(entry types.WhitelistEntry) ModelKey {
	return modelKey(entry.ModelId, entry.ProfileVersion)
}

func (s WhitelistStore) importWhitelist(ctx context.Context, gs types.GenesisState) error {
	for _, list := range []struct {
		name    string
		entries []types.WhitelistEntry
		pending bool
	}{{"whitelist", gs.Whitelist, false}, {"pending_whitelist", gs.PendingWhitelist, true}} {
		for i, entry := range list.entries {
			if err := entry.Validate(); err != nil {
				return fmt.Errorf("%s[%d]: %w", list.name, i, err)
			}
			if list.pending && entry.EffectiveDay == 0 {
				return fmt.Errorf("%s[%d]: effective_day must be set", list.name, i)
			}
		}
	}
	if err := modulekit.ImportRows(ctx, "whitelist", s.Whitelist, gs.Whitelist, whitelistKey); err != nil {
		return err
	}
	if err := modulekit.ImportRows(ctx, "pending_whitelist", s.PendingWhitelist, gs.PendingWhitelist, whitelistKey); err != nil {
		return err
	}
	count, err := s.whitelistSize(ctx)
	if err != nil {
		return err
	}
	if count > types.MaxWhitelistEntries {
		return fmt.Errorf("whitelist and pending_whitelist hold %d models, at most %d", count, types.MaxWhitelistEntries)
	}
	if len(gs.SubsidyPayers) > types.MaxSubsidyPayers {
		return fmt.Errorf("subsidy_payers holds %d rows, at most %d", len(gs.SubsidyPayers), types.MaxSubsidyPayers)
	}
	if err := modulekit.ImportRows(ctx, "subsidy_payers", s.SubsidyPayers, gs.SubsidyPayers,
		func(v types.SubsidyPayer) string { return v.PayerAddress }); err != nil {
		return err
	}
	return s.importModelGate(ctx, gs)
}

func (s WhitelistStore) exportWhitelist(ctx context.Context, gs *types.GenesisState) (err error) {
	if gs.Whitelist, err = modulekit.ExportRows(ctx, "whitelist", s.Whitelist); err != nil {
		return err
	}
	if gs.PendingWhitelist, err = modulekit.ExportRows(ctx, "pending_whitelist", s.PendingWhitelist); err != nil {
		return err
	}
	if gs.SubsidyPayers, err = modulekit.ExportRows(ctx, "subsidy_payers", s.SubsidyPayers); err != nil {
		return err
	}
	return s.exportModelGate(ctx, gs)
}

// whitelistSize counts the models that have a current or a waiting entry.
func (s WhitelistStore) whitelistSize(ctx context.Context) (int, error) {
	count := 0
	if err := s.Whitelist.Walk(ctx, nil, func(ModelKey, types.WhitelistEntry) (bool, error) {
		count++
		return false, nil
	}); err != nil {
		return 0, err
	}
	err := s.PendingWhitelist.Walk(ctx, nil, func(key ModelKey, _ types.WhitelistEntry) (bool, error) {
		current, err := s.Whitelist.Has(ctx, key)
		if err == nil && !current {
			count++
		}
		return false, err
	})
	return count, err
}
