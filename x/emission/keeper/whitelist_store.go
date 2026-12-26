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

	// ModelGateSamples holds, per open day and model, the lowest pool stake and
	// entity count and the limits in force. Other fields of the row stay zero.
	// Genesis carries it inside the open rows of day_model_flows.
	ModelGateSamples collections.Map[modelGateKey, types.DayModelFlow]
	// ModelGateTotals is the sum of lowest_pool_stake over the day's samples.
	ModelGateTotals collections.Map[uint64, uint64]
	// ModelGateScan names the day and the pool snapshot sampled last. It is not
	// exported: sampling a snapshot twice changes nothing.
	ModelGateScan collections.Item[collections.Pair[uint64, shared.Hash32Key]]
}

type modelGateKey = collections.Pair[uint64, ModelKey]

func newWhitelistStore(sb *collections.SchemaBuilder, cdc codec.Codec, addressCodec address.Codec) WhitelistStore {
	return WhitelistStore{
		Whitelist:        collections.NewMap(sb, types.WhitelistPrefix, "whitelist", modelKeyCodec, codec.CollValue[types.WhitelistEntry](cdc)),
		PendingWhitelist: collections.NewMap(sb, types.PendingWhitelistPrefix, "pending_whitelist", modelKeyCodec, codec.CollValue[types.WhitelistEntry](cdc)),
		SubsidyPayers: collections.NewMap(sb, types.SubsidyPayersPrefix, "subsidy_payers",
			shared.AddressStringKeyCodec{AddressCodec: addressCodec}, codec.CollValue[types.SubsidyPayer](cdc)),

		ModelGateSamples: collections.NewMap(sb, types.ModelGateSamplesPrefix, "model_gate_samples",
			collections.PairKeyCodec(collections.Uint64Key, modelKeyCodec), codec.CollValue[types.DayModelFlow](cdc)),
		ModelGateTotals: collections.NewMap(sb, types.ModelGateTotalsPrefix, "model_gate_totals", collections.Uint64Key, collections.Uint64Value),
		ModelGateScan: collections.NewItem(sb, types.ModelGateScanKey, "model_gate_scan",
			collcodec.KeyToValueCodec(collections.PairKeyCodec(collections.Uint64Key, shared.Hash32KeyCodec))),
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
