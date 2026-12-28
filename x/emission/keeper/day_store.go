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
	// RewardDebts is what a payee owes for revoked orders that were paid for.
	RewardDebts collections.Map[string, types.RewardDebt]
	// DayClawbacks bounds what a payee can owe for one day in one role.
	DayClawbacks collections.Map[collections.Triple[uint64, string, uint32], types.DayClawback]

	// The rows below are derived and not exported. The indexes hold one key for
	// every payee and role of DayPayeeWeights, and PayeeModels one per row.
	PayeeDays   collections.KeySet[collections.Triple[string, uint64, uint32]]
	DayPayees   collections.KeySet[collections.Triple[uint64, string, uint32]]
	PayeeModels collections.KeySet[collections.Quad[uint64, string, uint32, ModelKey]]
	// LastBlockTime is the UNIX time of the last block, to notice a halt.
	LastBlockTime collections.Item[uint64]
	// ValidatorRowsDue is the day whose ValidatorDayReward rows are not open yet.
	ValidatorRowsDue collections.Item[uint64]
	// RemainderCursor is set while the rounding remainder of the last closed day
	// is being summed: the key fields name the last row, weight is the sum.
	RemainderCursor collections.Item[types.DayPayeeWeight]
	// LateDays holds the days that were set aside until their rewards have been
	// swept, with the position of that sweep.
	LateDays collections.Map[uint64, types.RewardSweepState]
}

// Derived rows of the daily ledger, out of the range 16-39.
var (
	payeeDaysPrefix     = collections.NewPrefix(31)
	dayPayeesPrefix     = collections.NewPrefix(32)
	validatorRowsDueKey = collections.NewPrefix(33)
	remainderCursorKey  = collections.NewPrefix(34)
	lastBlockTimeKey    = collections.NewPrefix(35)
	payeeModelsPrefix   = collections.NewPrefix(36)
	rewardDebtsPrefix   = collections.NewPrefix(37)
	dayClawbacksPrefix  = collections.NewPrefix(79)
	lateDaysPrefix      = collections.NewPrefix(38)
)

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
		PayeeDays: collections.NewKeySet(sb, payeeDaysPrefix, "payee_days",
			collections.TripleKeyCodec(addressKey, collections.Uint64Key, collections.Uint32Key)),
		DayPayees: collections.NewKeySet(sb, dayPayeesPrefix, "day_payees",
			collections.TripleKeyCodec(collections.Uint64Key, addressKey, collections.Uint32Key)),
		PayeeModels: collections.NewKeySet(sb, payeeModelsPrefix, "payee_models",
			collections.QuadKeyCodec(collections.Uint64Key, addressKey, collections.Uint32Key, modelKeyCodec)),
		RewardDebts: collections.NewMap(sb, rewardDebtsPrefix, "reward_debts", addressKey, codec.CollValue[types.RewardDebt](cdc)),
		DayClawbacks: collections.NewMap(sb, dayClawbacksPrefix, "day_clawbacks",
			collections.TripleKeyCodec(collections.Uint64Key, addressKey, collections.Uint32Key), codec.CollValue[types.DayClawback](cdc)),
		LastBlockTime:    collections.NewItem(sb, lastBlockTimeKey, "last_block_time", collections.Uint64Value),
		ValidatorRowsDue: collections.NewItem(sb, validatorRowsDueKey, "validator_rows_due", collections.Uint64Value),
		RemainderCursor:  collections.NewItem(sb, remainderCursorKey, "remainder_cursor", codec.CollValue[types.DayPayeeWeight](cdc)),
		LateDays:         collections.NewMap(sb, lateDaysPrefix, "late_days", collections.Uint64Key, codec.CollValue[types.RewardSweepState](cdc)),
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
	if err := modulekit.ImportRows(ctx, "reward_debts", s.RewardDebts, gs.RewardDebts,
		func(v types.RewardDebt) string { return v.PayeeAddress }); err != nil {
		return err
	}
	if err := modulekit.ImportRows(ctx, "day_clawbacks", s.DayClawbacks, gs.DayClawbacks,
		func(v types.DayClawback) collections.Triple[uint64, string, uint32] {
			return collections.Join3(v.Day, v.PayeeAddress, uint32(v.Role))
		}); err != nil {
		return err
	}
	if err := s.rebuildDerived(ctx, gs); err != nil {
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

// rebuildDerived writes the indexes, and starts summing the remainder of the
// last closed day again: the export does not tell how far it was, and the sum
// comes out the same.
func (s DayStore) rebuildDerived(ctx context.Context, gs types.GenesisState) error {
	for _, row := range gs.DayPayeeWeights {
		if err := s.indexPayee(ctx, row); err != nil {
			return err
		}
	}
	if err := s.rebuildLateDays(ctx, gs); err != nil {
		return err
	}
	for _, record := range gs.DayRecords {
		if record.Day == gs.Bucket.Day && record.Status == types.DayStatus_DAY_STATUS_PUBLISHED {
			return s.RemainderCursor.Set(ctx, types.DayPayeeWeight{Day: record.Day})
		}
	}
	return nil
}

func (s DayStore) indexPayee(ctx context.Context, row types.DayPayeeWeight) error {
	if err := s.PayeeDays.Set(ctx, collections.Join3(row.PayeeAddress, row.Day, uint32(row.Role))); err != nil {
		return err
	}
	if err := s.PayeeModels.Set(ctx, collections.Join4(row.Day, row.PayeeAddress, uint32(row.Role), modelKey(row.ModelId, row.ProfileVersion))); err != nil {
		return err
	}
	return s.DayPayees.Set(ctx, collections.Join3(row.Day, row.PayeeAddress, uint32(row.Role)))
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
	if gs.RewardDebts, err = modulekit.ExportRows(ctx, "reward_debts", s.RewardDebts); err != nil {
		return err
	}
	if gs.DayClawbacks, err = modulekit.ExportRows(ctx, "day_clawbacks", s.DayClawbacks); err != nil {
		return err
	}
	gs.DayPayerSamples, err = modulekit.ExportRows(ctx, "day_payer_samples", s.DayPayerSamples)
	return err
}
