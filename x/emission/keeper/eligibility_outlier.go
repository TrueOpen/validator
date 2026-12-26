package keeper

import (
	"context"
	"errors"

	"cosmossdk.io/collections"

	"github.com/TrueOpen/node/x/emission/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// LimitOrder returns the part of a final order's compute amount that is within
// the unit price and quantity limits of its model, and counts the order as a
// sample for the days after. x/task calls it once for each order that earns
// emission otherwise. What is cut settles as usual.
//
// The limits of a day do not depend on the orders of the day, so neither its own
// size nor the order of the transactions changes what an order counts for.
func (k Keeper) LimitOrder(ctx context.Context, order types.OrderSize) (uint64, error) {
	if !k.Enabled(ctx) {
		return 0, types.ErrDisabled
	}
	if order.UnitPrice == 0 || order.Units == 0 || len(order.Payer) == 0 {
		return 0, types.ErrInvalidRequest.Wrap("an order needs a payer, a unit price and a quantity")
	}
	record, err := k.openDay(ctx)
	if err != nil {
		return 0, err
	}
	key := modelKey(order.ModelID, order.ProfileVersion)
	entry, err := k.Whitelist.Get(ctx, key)
	if errors.Is(err, collections.ErrNotFound) {
		return 0, types.ErrInvalidRequest.Wrap("the model is not on the whitelist")
	}
	if err != nil {
		return 0, err
	}
	limits, err := k.orderLimits(ctx, record, entry)
	if err != nil {
		return 0, err
	}
	if err := k.sampleOrder(ctx, record, key, order); err != nil {
		return 0, err
	}
	return limits.Limit(order), nil
}

// orderLimits returns the limits of a model for the open day. They are the
// percentile of the days before, and never below the reference values of the
// whitelist entry.
func (k Keeper) orderLimits(ctx context.Context, record types.DayRecord, entry types.WhitelistEntry) (types.OrderLimits, error) {
	key := collections.Join(record.Day, whitelistKey(entry))
	known, err := k.OrderLimits.Get(ctx, key)
	if err == nil {
		return types.OrderLimits{UnitPrice: known.K1(), Quantity: known.K2()}, nil
	}
	if !errors.Is(err, collections.ErrNotFound) {
		return types.OrderLimits{}, err
	}
	price, err := shared.ParseAmount(entry.ReferenceUnitPrice)
	if err != nil {
		return types.OrderLimits{}, err
	}
	limits := types.OrderLimits{UnitPrice: price, Quantity: entry.ReferenceQuantity}
	prices, quantities, complete, err := k.windowSamples(ctx, record, whitelistKey(entry))
	if err != nil {
		return types.OrderLimits{}, err
	}
	if complete {
		if value, samples := types.SamplePercentile(prices, record.Params.OutlierPercentileBps); samples >= types.OutlierMinSamples {
			limits.UnitPrice = max(limits.UnitPrice, value)
		}
		if value, samples := types.SamplePercentile(quantities, record.Params.OutlierPercentileBps); samples >= types.OutlierMinSamples {
			limits.Quantity = max(limits.Quantity, value)
		}
	}
	return limits, k.OrderLimits.Set(ctx, key, collections.Join(limits.UnitPrice, limits.Quantity))
}

// windowSamples joins the samples of the outlier_window_days before the day of
// record. It is not complete when a day has none.
func (k Keeper) windowSamples(ctx context.Context, record types.DayRecord, model ModelKey) (prices, quantities []types.SampleCount, complete bool, err error) {
	for back := uint64(1); back <= uint64(record.Params.OutlierWindowDays); back++ {
		if back > record.Day {
			return nil, nil, false, nil
		}
		day := record.Day - back
		samples, err := k.DayModelSamples.Get(ctx, collections.Join(day, model))
		if errors.Is(err, collections.ErrNotFound) {
			return nil, nil, false, nil
		}
		if err != nil {
			return nil, nil, false, err
		}
		// The width the samples of that day were counted with.
		earlier, err := k.DayRecords.Get(ctx, day)
		if errors.Is(err, collections.ErrNotFound) {
			return nil, nil, false, nil
		}
		if err != nil {
			return nil, nil, false, err
		}
		dayPrices, err := types.BucketCounts(samples.UnitPriceBuckets, earlier.Params.OutlierBucketWidthBps)
		if err != nil {
			return nil, nil, false, err
		}
		dayQuantities, err := types.BucketCounts(samples.QuantityBuckets, earlier.Params.OutlierBucketWidthBps)
		if err != nil {
			return nil, nil, false, err
		}
		prices, quantities = append(prices, dayPrices...), append(quantities, dayQuantities...)
	}
	return prices, quantities, true, nil
}

// sampleOrder counts an order in the histograms of the day, up to a number of
// orders of one payer.
func (k Keeper) sampleOrder(ctx context.Context, record types.DayRecord, model ModelKey, order types.OrderSize) error {
	payer, err := k.addressCodec.BytesToString(order.Payer)
	if err != nil {
		return err
	}
	payerRow := collections.Join3(record.Day, model, payer)
	counted, err := k.DayPayerSamples.Get(ctx, payerRow)
	if errors.Is(err, collections.ErrNotFound) {
		counted, err = types.DayPayerSamples{Day: record.Day, ModelId: model.K1(), ProfileVersion: model.K2(), PayerAddress: payer}, nil
	}
	if err != nil || counted.Count >= record.Params.OutlierPayerDailySamples {
		return err
	}
	counted.Count++
	if err := k.DayPayerSamples.Set(ctx, payerRow, counted); err != nil {
		return err
	}
	row := collections.Join(record.Day, model)
	samples, err := k.DayModelSamples.Get(ctx, row)
	if errors.Is(err, collections.ErrNotFound) {
		samples, err = types.DayModelSamples{Day: record.Day, ModelId: model.K1(), ProfileVersion: model.K2()}, nil
	}
	if err != nil {
		return err
	}
	width := record.Params.OutlierBucketWidthBps
	samples.UnitPriceBuckets = types.AddSample(samples.UnitPriceBuckets, types.BucketIndex(order.UnitPrice, width))
	samples.QuantityBuckets = types.AddSample(samples.QuantityBuckets, types.BucketIndex(order.Units, width))
	return k.DayModelSamples.Set(ctx, row, samples)
}
