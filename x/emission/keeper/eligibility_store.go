package keeper

import (
	"context"
	"errors"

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
// next to the samples of DayStore. Nothing is written before orders earn emission.
// WorkerDayFlows is built again from the flows after an import; the limits of an order
// and the cursor come out the same when they are computed again.
type EligibilityStore struct {
	// WorkerDayFlows is what all gateways sent a node for all models on a day.
	WorkerDayFlows collections.Map[collections.Pair[uint64, string], uint64]
	// WorkerShares is the largest part of a model's dispatch weight a node had on
	// a day, out of types.ShareDenominator.
	WorkerShares collections.Map[workerShareKey, uint64]
	// WorkerBonds is the largest bond a node had on a day: in the pool, bootstrap funds
	// included, or what it had at stake when a check fee of it was recorded.
	WorkerBonds collections.Map[collections.Pair[uint64, string], uint64]
	// ShareTotals has a row for every day and model the shares were read for: the
	// weight of the pool at the last read.
	ShareTotals collections.Map[collections.Pair[uint64, ModelKey], uint64]
	// ShareWait is a day whose close waits for a read of the pool, and the second it
	// stops waiting.
	ShareWait collections.Item[collections.Pair[uint64, uint64]]
	// ConcentrationCursor is the last DayDispatchFlow the limit was applied to.
	ConcentrationCursor collections.Item[dispatchFlowKey]
	// OrderLimits keeps the unit price and the quantity limit of a day.
	OrderLimits collections.Map[collections.Pair[uint64, ModelKey], collections.Pair[uint64, uint64]]
}

func newEligibilityStore(sb *collections.SchemaBuilder, addressCodec address.Codec) EligibilityStore {
	addressKey := shared.AddressStringKeyCodec{AddressCodec: addressCodec}
	dayModel := collections.PairKeyCodec(collections.Uint64Key, modelKeyCodec)
	return EligibilityStore{
		WorkerDayFlows: collections.NewMap(sb, types.WorkerDayFlowsPrefix, "worker_day_flows",
			collections.PairKeyCodec(collections.Uint64Key, addressKey), collections.Uint64Value),
		WorkerShares: collections.NewMap(sb, types.WorkerSharesPrefix, "worker_shares",
			collections.TripleKeyCodec(collections.Uint64Key, modelKeyCodec, collections.StringKey), collections.Uint64Value),
		WorkerBonds: collections.NewMap(sb, types.WorkerBondsPrefix, "worker_bonds",
			collections.PairKeyCodec(collections.Uint64Key, collections.StringKey), collections.Uint64Value),
		ShareTotals: collections.NewMap(sb, types.ShareTotalsPrefix, "share_totals", dayModel, collections.Uint64Value),
		ShareWait: collections.NewItem(sb, types.ShareWaitKey, "share_wait",
			collcodec.KeyToValueCodec(collections.PairKeyCodec(collections.Uint64Key, collections.Uint64Key))),
		ConcentrationCursor: collections.NewItem(sb, types.ConcentrationCursorKey, "concentration_cursor",
			collcodec.KeyToValueCodec(collections.QuadKeyCodec(collections.Uint64Key, addressKey, modelKeyCodec, addressKey))),
		OrderLimits: collections.NewMap(sb, types.OrderLimitsPrefix, "order_limits", dayModel,
			collcodec.KeyToValueCodec(collections.PairKeyCodec(collections.Uint64Key, collections.Uint64Key))),
	}
}

// addWorkerDayFlow replaces the part before of a node's flow of the day by after.
func (s EligibilityStore) addWorkerDayFlow(ctx context.Context, day uint64, worker string, before, after uint64) error {
	key := collections.Join(day, worker)
	flow, err := s.WorkerDayFlows.Get(ctx, key)
	if err != nil && !errors.Is(err, collections.ErrNotFound) {
		return err
	}
	if flow, err = replacePart(flow, before, after); err != nil {
		return err
	}
	return s.WorkerDayFlows.Set(ctx, key, flow)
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
	if err := pruneDays(ctx, k.WorkerDayFlows, func(key collections.Pair[uint64, string]) bool { return key.K1() < next }); err != nil {
		return err
	}
	if err := pruneDays(ctx, k.DayCheckFees, func(key checkFeeKey) bool { return key.K1() < next }); err != nil {
		return err
	}
	// Its orders may have been recorded RecordLagDays before, and what they left of the
	// limits is in the days since.
	if err := pruneDays(ctx, k.RecordDayFlows, func(key recordDayKey) bool { return key.K1()+types.RecordLagDays < next }); err != nil {
		return err
	}
	if err := pruneDays(ctx, k.WorkerBonds, func(key collections.Pair[uint64, string]) bool {
		return key.K1()+types.RecordLagDays+types.ShareWindowDays <= next
	}); err != nil {
		return err
	}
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
