package keeper

import (
	"context"

	"cosmossdk.io/collections"
	collcodec "cosmossdk.io/collections/codec"
	"cosmossdk.io/core/address"

	"github.com/TrueOpen/node/x/emission/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// maxEligibilityPrune bounds the old rows of each kind removed per block.
const maxEligibilityPrune = 1_024

type (
	dispatchFlowKey = collections.Quad[uint64, string, ModelKey, string]
	workerShareKey  = collections.Triple[uint64, ModelKey, string]
)

// EligibilityStore holds what the limits on the flow of a day are computed from,
// next to the samples of DayStore. Genesis has no field for these rows. Without
// them a node has no known share and is not limited, until the pool was read on
// every day of the window again.
type EligibilityStore struct {
	// WorkerShares is the largest part of a model's dispatch weight a node had on
	// a day, out of types.ShareDenominator.
	WorkerShares collections.Map[workerShareKey, uint64]
	// ShareTotals has a row for every day and model the shares were read for: the
	// weight of the pool at the last read.
	ShareTotals collections.Map[collections.Pair[uint64, ModelKey], uint64]
	// ConcentrationCursor is the last DayDispatchFlow the limit was applied to.
	ConcentrationCursor collections.Item[dispatchFlowKey]
	// OrderLimits keeps the unit price and the quantity limit of a day.
	OrderLimits collections.Map[collections.Pair[uint64, ModelKey], collections.Pair[uint64, uint64]]
}

func newEligibilityStore(sb *collections.SchemaBuilder, addressCodec address.Codec) EligibilityStore {
	addressKey := shared.AddressStringKeyCodec{AddressCodec: addressCodec}
	dayModel := collections.PairKeyCodec(collections.Uint64Key, modelKeyCodec)
	return EligibilityStore{
		WorkerShares: collections.NewMap(sb, types.WorkerSharesPrefix, "worker_shares",
			collections.TripleKeyCodec(collections.Uint64Key, modelKeyCodec, collections.StringKey), collections.Uint64Value),
		ShareTotals: collections.NewMap(sb, types.ShareTotalsPrefix, "share_totals", dayModel, collections.Uint64Value),
		ConcentrationCursor: collections.NewItem(sb, types.ConcentrationCursorKey, "concentration_cursor",
			collcodec.KeyToValueCodec(collections.QuadKeyCodec(collections.Uint64Key, addressKey, modelKeyCodec, addressKey))),
		OrderLimits: collections.NewMap(sb, types.OrderLimitsPrefix, "order_limits", dayModel,
			collcodec.KeyToValueCodec(collections.PairKeyCodec(collections.Uint64Key, collections.Uint64Key))),
	}
}

// pruneEligibility removes the rows no later day reads.
func (k Keeper) pruneEligibility(ctx context.Context) error {
	bucket, err := k.Bucket.Get(ctx)
	if err != nil {
		return err
	}
	today, ok := ledgerDay(ctx)
	if !ok {
		return nil
	}
	params, err := k.Params.Get(ctx)
	if err != nil {
		return err
	}
	// The next day to close is the last one of its ShareWindowDays days.
	next := bucket.Day + 1
	if err := pruneDays(ctx, k.WorkerShares, func(key workerShareKey) bool { return key.K1()+types.ShareWindowDays <= next }); err != nil {
		return err
	}
	if err := pruneDays(ctx, k.ShareTotals, func(key collections.Pair[uint64, ModelKey]) bool { return key.K1()+types.ShareWindowDays <= next }); err != nil {
		return err
	}
	if err := pruneDays(ctx, k.DayModelSamples, func(key collections.Pair[uint64, ModelKey]) bool {
		return key.K1()+uint64(params.OutlierWindowDays) < today
	}); err != nil {
		return err
	}
	if err := pruneDays(ctx, k.OrderLimits, func(key collections.Pair[uint64, ModelKey]) bool { return key.K1() < today }); err != nil {
		return err
	}
	return pruneDays(ctx, k.DayPayerSamples, func(key collections.Triple[uint64, ModelKey, string]) bool { return key.K1() < today })
}

// pruneDays removes rows from the start of a map whose keys begin with the day.
func pruneDays[K, V any](ctx context.Context, rows collections.Map[K, V], old func(K) bool) error {
	iter, err := rows.Iterate(ctx, nil)
	if err != nil {
		return err
	}
	var keys []K
	for ; iter.Valid() && len(keys) < maxEligibilityPrune; iter.Next() {
		key, err := iter.Key()
		if err != nil {
			_ = iter.Close()
			return err
		}
		if !old(key) {
			break
		}
		keys = append(keys, key)
	}
	if err := iter.Close(); err != nil {
		return err
	}
	for _, key := range keys {
		if err := rows.Remove(ctx, key); err != nil {
			return err
		}
	}
	return nil
}
