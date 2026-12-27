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
	workerShareKey  = collections.Triple[uint64, string, ModelKey]
)

// EligibilityStore holds what the limits on the flow of a day are computed from,
// next to the samples of DayStore. Nothing is written before orders earn emission.
// WorkerDayFlows is built again from the flows after an import; the limits of an order
// and the cursor come out the same when they are computed again.
type EligibilityStore struct {
	// WorkerDayFlows is what all gateways sent a node for a model on a day.
	WorkerDayFlows collections.Map[workerShareKey, uint64]
	// WorkerShares is the largest part of the stake of a model's pool a node had on a
	// day, out of types.ShareDenominator, times the models it served at that read.
	WorkerShares collections.Map[workerShareKey, uint64]
	// WorkerBonds is the largest bond a node had in the pool on a day, bootstrap
	// funds included.
	WorkerBonds collections.Map[collections.Pair[uint64, string], uint64]
	// ShareTotals has a row for every day and model the shares were read for: the
	// stake of the pool at the last read.
	ShareTotals collections.Map[collections.Pair[uint64, ModelKey], uint64]
	// DayQuotaBps is the part of its bond a node's flow of a day may count for, as it
	// was when the day opened.
	DayQuotaBps collections.Map[uint64, uint32]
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
			collections.TripleKeyCodec(collections.Uint64Key, addressKey, modelKeyCodec), collections.Uint64Value),
		WorkerShares: collections.NewMap(sb, types.WorkerSharesPrefix, "worker_shares",
			collections.TripleKeyCodec(collections.Uint64Key, collections.StringKey, modelKeyCodec), collections.Uint64Value),
		WorkerBonds: collections.NewMap(sb, types.WorkerBondsPrefix, "worker_bonds",
			collections.PairKeyCodec(collections.Uint64Key, collections.StringKey), collections.Uint64Value),
		ShareTotals: collections.NewMap(sb, types.ShareTotalsPrefix, "share_totals", dayModel, collections.Uint64Value),
		DayQuotaBps: collections.NewMap(sb, types.DayQuotaBpsPrefix, "day_quota_bps", collections.Uint64Key, collections.Uint32Value),
		ShareWait: collections.NewItem(sb, types.ShareWaitKey, "share_wait",
			collcodec.KeyToValueCodec(collections.PairKeyCodec(collections.Uint64Key, collections.Uint64Key))),
		ConcentrationCursor: collections.NewItem(sb, types.ConcentrationCursorKey, "concentration_cursor",
			collcodec.KeyToValueCodec(collections.QuadKeyCodec(collections.Uint64Key, addressKey, modelKeyCodec, addressKey))),
		OrderLimits: collections.NewMap(sb, types.OrderLimitsPrefix, "order_limits", dayModel,
			collcodec.KeyToValueCodec(collections.PairKeyCodec(collections.Uint64Key, collections.Uint64Key))),
	}
}

// workerDayFlow is what a node was sent on a day for all models, and for one of them.
func (s EligibilityStore) workerDayFlow(ctx context.Context, day uint64, worker string, model ModelKey) (all, one uint64, err error) {
	err = s.WorkerDayFlows.Walk(ctx, collections.NewSuperPrefixedTripleRange[uint64, string, ModelKey](day, worker), func(key workerShareKey, flow uint64) (bool, error) {
		all = shared.SaturatingAddUint64(all, flow)
		if modelGateIndexKey(key.K3().K1(), key.K3().K2()) == modelGateIndexKey(model.K1(), model.K2()) {
			one = flow
		}
		return false, nil
	})
	return all, one, err
}

// addWorkerDayFlow replaces the part before of a node's flow of the day by after.
func (s EligibilityStore) addWorkerDayFlow(ctx context.Context, day uint64, worker string, model ModelKey, before, after uint64) error {
	key := collections.Join3(day, worker, model)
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
	// It also reads the flow of the day before.
	if err := pruneDays(ctx, k.WorkerDayFlows, func(key workerShareKey) bool { return key.K1()+1 < next }); err != nil {
		return err
	}
	if err := pruneDays(ctx, k.DayQuotaBps, func(day uint64) bool { return day < next }); err != nil {
		return err
	}
	if err := pruneDays(ctx, k.WorkerBonds, func(key collections.Pair[uint64, string]) bool { return key.K1()+types.ShareWindowDays <= next }); err != nil {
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
