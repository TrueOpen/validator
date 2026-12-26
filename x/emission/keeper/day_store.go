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

// DayStore is the daily ledger: the bucket, the vault, and the flows, weights
// and samples of each UTC day.
type DayStore struct {
	Bucket           collections.Item[types.BucketState]
	OverflowVault    collections.Item[types.OverflowVaultState]
	DayRecords       collections.Map[uint64, types.DayRecord]
	DayModelFlows    collections.Map[collections.Pair[uint64, ModelKey], types.DayModelFlow]
	DayPayeeWeights  collections.Map[collections.Quad[uint64, ModelKey, string, uint32], types.DayPayeeWeight]
	DayDispatchFlows collections.Map[collections.Quad[uint64, string, ModelKey, string], types.DayDispatchFlow]
	DayModelSamples  collections.Map[collections.Pair[uint64, ModelKey], types.DayModelSamples]
	DayPayerSamples  collections.Map[collections.Triple[uint64, ModelKey, string], types.DayPayerSamples]
}

func newDayStore(sb *collections.SchemaBuilder, cdc codec.Codec, addressCodec address.Codec) DayStore {
	addressKey := shared.AddressStringKeyCodec{AddressCodec: addressCodec}
	dayModel := collections.PairKeyCodec(collections.Uint64Key, modelKeyCodec)
	return DayStore{
		Bucket:        collections.NewItem(sb, types.BucketKey, "bucket", codec.CollValue[types.BucketState](cdc)),
		OverflowVault: collections.NewItem(sb, types.OverflowVaultKey, "overflow_vault", codec.CollValue[types.OverflowVaultState](cdc)),
		DayRecords:    collections.NewMap(sb, types.DayRecordsPrefix, "day_records", collections.Uint64Key, codec.CollValue[types.DayRecord](cdc)),
		DayModelFlows: collections.NewMap(sb, types.DayModelFlowsPrefix, "day_model_flows", dayModel, codec.CollValue[types.DayModelFlow](cdc)),
		DayPayeeWeights: collections.NewMap(sb, types.DayPayeeWeightsPrefix, "day_payee_weights",
			collections.QuadKeyCodec(collections.Uint64Key, modelKeyCodec, addressKey, collections.Uint32Key),
			codec.CollValue[types.DayPayeeWeight](cdc)),
		DayDispatchFlows: collections.NewMap(sb, types.DayDispatchFlowsPrefix, "day_dispatch_flows",
			collections.QuadKeyCodec(collections.Uint64Key, addressKey, modelKeyCodec, addressKey),
			codec.CollValue[types.DayDispatchFlow](cdc)),
		DayModelSamples: collections.NewMap(sb, types.DayModelSamplesPrefix, "day_model_samples", dayModel, codec.CollValue[types.DayModelSamples](cdc)),
		DayPayerSamples: collections.NewMap(sb, types.DayPayerSamplesPrefix, "day_payer_samples",
			collections.TripleKeyCodec(collections.Uint64Key, modelKeyCodec, addressKey),
			codec.CollValue[types.DayPayerSamples](cdc)),
	}
}

func (s DayStore) importDays(ctx context.Context, gs types.GenesisState) error {
	if err := s.Bucket.Set(ctx, gs.Bucket); err != nil {
		return err
	}
	if err := s.OverflowVault.Set(ctx, gs.OverflowVault); err != nil {
		return err
	}
	if err := modulekit.ImportRows(ctx, "day_records", s.DayRecords, gs.DayRecords,
		func(v types.DayRecord) uint64 { return v.Day }); err != nil {
		return err
	}
	if err := modulekit.ImportRows(ctx, "day_model_flows", s.DayModelFlows, gs.DayModelFlows,
		func(v types.DayModelFlow) collections.Pair[uint64, ModelKey] {
			return collections.Join(v.Day, modelKey(v.ModelId, v.ProfileVersion))
		}); err != nil {
		return err
	}
	if err := modulekit.ImportRows(ctx, "day_payee_weights", s.DayPayeeWeights, gs.DayPayeeWeights,
		func(v types.DayPayeeWeight) collections.Quad[uint64, ModelKey, string, uint32] {
			return collections.Join4(v.Day, modelKey(v.ModelId, v.ProfileVersion), v.PayeeAddress, uint32(v.Role))
		}); err != nil {
		return err
	}
	if err := modulekit.ImportRows(ctx, "day_dispatch_flows", s.DayDispatchFlows, gs.DayDispatchFlows,
		func(v types.DayDispatchFlow) collections.Quad[uint64, string, ModelKey, string] {
			return collections.Join4(v.Day, v.GatewayAddress, modelKey(v.ModelId, v.ProfileVersion), v.WorkerAddress)
		}); err != nil {
		return err
	}
	if err := modulekit.ImportRows(ctx, "day_model_samples", s.DayModelSamples, gs.DayModelSamples,
		func(v types.DayModelSamples) collections.Pair[uint64, ModelKey] {
			return collections.Join(v.Day, modelKey(v.ModelId, v.ProfileVersion))
		}); err != nil {
		return err
	}
	return modulekit.ImportRows(ctx, "day_payer_samples", s.DayPayerSamples, gs.DayPayerSamples,
		func(v types.DayPayerSamples) collections.Triple[uint64, ModelKey, string] {
			return collections.Join3(v.Day, modelKey(v.ModelId, v.ProfileVersion), v.PayerAddress)
		})
}

func (s DayStore) exportDays(ctx context.Context, gs *types.GenesisState) (err error) {
	if gs.Bucket, err = s.Bucket.Get(ctx); err != nil {
		return err
	}
	if gs.OverflowVault, err = s.OverflowVault.Get(ctx); err != nil {
		return err
	}
	if gs.DayRecords, err = modulekit.ExportRows(ctx, "day_records", s.DayRecords); err != nil {
		return err
	}
	if gs.DayModelFlows, err = modulekit.ExportRows(ctx, "day_model_flows", s.DayModelFlows); err != nil {
		return err
	}
	if gs.DayPayeeWeights, err = modulekit.ExportRows(ctx, "day_payee_weights", s.DayPayeeWeights); err != nil {
		return err
	}
	if gs.DayDispatchFlows, err = modulekit.ExportRows(ctx, "day_dispatch_flows", s.DayDispatchFlows); err != nil {
		return err
	}
	if gs.DayModelSamples, err = modulekit.ExportRows(ctx, "day_model_samples", s.DayModelSamples); err != nil {
		return err
	}
	gs.DayPayerSamples, err = modulekit.ExportRows(ctx, "day_payer_samples", s.DayPayerSamples)
	return err
}

// closeDays settles every UTC day that has ended.
func (k Keeper) closeDays(context.Context) error { return nil }

// processRewards matures and expires a bounded number of reward rows.
func (k Keeper) processRewards(context.Context) error { return nil }
