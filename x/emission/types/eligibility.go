package types

import (
	"fmt"
	"math"
	"math/bits"
	"sort"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"

	shared "github.com/TrueOpen/node/x/shared/types"
)

// Store prefixes 64-79 belong to the limits on what counts for emission.
var (
	WorkerSharesPrefix     = collections.NewPrefix(64)
	ShareTotalsPrefix      = collections.NewPrefix(65)
	ConcentrationCursorKey = collections.NewPrefix(66)
	OrderLimitsPrefix      = collections.NewPrefix(67)
	WorkerDayFlowsPrefix   = collections.NewPrefix(68)
	WorkerBondsPrefix      = collections.NewPrefix(69)
	ShareWaitKey           = collections.NewPrefix(71)
	CapCursorKey           = collections.NewPrefix(72)
	CapRewardsPrefix       = collections.NewPrefix(73)
	CapSummedKey           = collections.NewPrefix(74)
	CapModelsPrefix        = collections.NewPrefix(75)
	RecordDayFlowsPrefix   = collections.NewPrefix(76)
	DayCheckFeesPrefix     = collections.NewPrefix(77)
	CheckFeeCursorKey      = collections.NewPrefix(78)
)

const (
	// EventTypeConcentrationLimited reports a gateway and a model with flow above
	// the concentration limit on a day.
	EventTypeConcentrationLimited  = "concentration_limited"
	AttributeKeyGateway            = "gateway_address"
	AttributeKeyExcludedAmount     = "excluded_amount"
	AttributeKeyConcentrationTotal = "amount"

	// ShareDenominator is a weight share of one.
	ShareDenominator = uint64(1_000_000_000)
	// ShareWindowDays is how many days, the limited one included, the largest
	// weight share of a node is taken from. An order may become final after its
	// node left the pool.
	ShareWindowDays = uint64(3)
	// RecordLagDays is how many days after its record day an order may become final and
	// still count for the limits of that day. A batch, the wait for a billing check and
	// a challenge together take less.
	RecordLagDays = uint64(14)

	// ShareWaitSeconds is how long the close of a day waits for a read of the pool
	// when the days its shares are taken from had none.
	ShareWaitSeconds = uint64(3_600)
	// EventTypeSharesMissing reports a day that is limited without any weight share:
	// only the exempt amounts count.
	EventTypeSharesMissing = "weight_shares_missing"

	// EventTypeOrderLimitReference reports a model whose order limits of a day are
	// the reference values of its whitelist entry, for lack of samples.
	EventTypeOrderLimitReference = "order_limit_reference"

	// The next four apply while their field of EmissionParamsV1 is zero.

	// OutlierMinSamples is how many samples the days of the window need together
	// before their percentile is used.
	OutlierMinSamples = uint64(100)
	// OutlierQuantityMultipleBps of the percentile is the quantity limit.
	OutlierQuantityMultipleBps = uint64(20_000)
	// OutlierPriceCapMultipleBps of the reference price bounds the price limit.
	OutlierPriceCapMultipleBps = uint64(30_000)
	// maxOutlierMultipleBps bounds both multiples.
	maxOutlierMultipleBps = uint32(1_000_000)
	// ConcentrationExemptBondBps of a node's bond is the most that is exempt from
	// the concentration limit for it, next to concentration_exempt_amount.
	ConcentrationExemptBondBps = uint64(100)

	// MinReferenceOrder and MaxReferenceOrder bound what an order of the reference
	// price and quantity costs.
	MinReferenceOrder = UTO1PerTO1 / 10
	MaxReferenceOrder = 3_000 * UTO1PerTO1
	// minOutlierBucketWidthBps bounds the steps to find a bucket to a few thousand.
	minOutlierBucketWidthBps = uint32(100)
)

// WorkerFlow is what one gateway sent one node for one model on one day.
type WorkerFlow struct {
	Amount uint64
	// Exempt counts in any case.
	Exempt uint64
	// Share is the node's part of the weight of the model's pool, out of
	// ShareDenominator.
	Share uint64
	// Unlimited marks a node whose share is not known.
	Unlimited bool
}

// orConstant is the value of a parameter, or the constant while it is zero.
func orConstant(parameter uint32, constant uint64) uint64 {
	if parameter == 0 {
		return constant
	}
	return uint64(parameter)
}

// OrderSamplesNeeded is how many samples a percentile needs.
func (p EmissionParamsV1) OrderSamplesNeeded() uint64 {
	return orConstant(p.OutlierMinSamples, OutlierMinSamples)
}

// ExemptAmount is what a node with this bond has exempt on a day, out of amount.
func (p EmissionParamsV1) ExemptAmount(amount, bond uint64) uint64 {
	return min(amount, mulDivSaturating(bond, orConstant(p.ConcentrationExemptBondBps, ConcentrationExemptBondBps), uint64(maxBasisPoints)))
}

// LimitConcentration returns how much of each flow counts. A node counts for at
// most
//
//	max(exempt, share * sent, multipleBps / 10000 * share * total)
//
// where sent is all the flows together and total is what counts of them. The result
// is the largest one that satisfies this. A multiple of zero disables the limit.
func LimitConcentration(flows []WorkerFlow, multipleBps uint32) ([]uint64, error) {
	counted, floors, sent := make([]uint64, len(flows)), make([]uint64, len(flows)), uint64(0)
	for i, flow := range flows {
		if flow.Share > ShareDenominator {
			return nil, fmt.Errorf("weight share %d exceeds %d", flow.Share, ShareDenominator)
		}
		counted[i] = flow.Amount
		sum, carry := bits.Add64(sent, flow.Amount, 0)
		if carry != 0 {
			return nil, fmt.Errorf("the flows overflow")
		}
		sent = sum
	}
	if multipleBps == 0 {
		return counted, nil
	}
	for i, flow := range flows {
		floors[i] = max(flow.Exempt, mulDivSaturating(sent, flow.Share, ShareDenominator))
	}
	// count fills in what counts when total does, and returns the sum.
	count := func(total uint64) (sum uint64) {
		for i, flow := range flows {
			if !flow.Unlimited {
				// share * multiple is below 2^62.
				limit := mulDivSaturating(total, flow.Share*uint64(multipleBps), ShareDenominator*uint64(maxBasisPoints))
				counted[i] = min(flow.Amount, max(floors[i], limit))
			}
			sum += counted[i]
		}
		return sum
	}
	// No limit rises faster than total, so count(total) >= total holds up to one
	// value and not above it.
	low, high := uint64(0), sent
	for low < high {
		middle := high - (high-low)/2
		if count(middle) >= middle {
			low = middle
		} else {
			high = middle - 1
		}
	}
	count(low)
	return counted, nil
}

// mulDivSaturating is floor(a * b / divisor), at most the largest uint64.
func mulDivSaturating(a, b, divisor uint64) uint64 {
	hi, lo := bits.Mul64(a, b)
	if hi >= divisor {
		return math.MaxUint64
	}
	quotient, _ := bits.Div64(hi, lo, divisor)
	return quotient
}

// ShareRoundedUp is part / total out of ShareDenominator, rounded up.
func ShareRoundedUp(part, total uint64) (uint64, error) {
	if part > total || total == 0 {
		return 0, fmt.Errorf("part %d is not within the total %d", part, total)
	}
	return mulDivCeil(part, ShareDenominator, total), nil
}

// mulDivCeil is ceil(a * b / divisor) for a result that fits, which it does when
// a or b is at most the divisor.
func mulDivCeil(a, b, divisor uint64) uint64 {
	hi, lo := bits.Mul64(a, b)
	quotient, rest := bits.Div64(hi, lo, divisor)
	if rest != 0 {
		quotient++
	}
	return quotient
}

// ExcludedInference is the part of an inference amount, or of a gateway amount,
// that leaves with excluded out of amount, rounded up.
func ExcludedInference(excluded, inference, amount uint64) (uint64, error) {
	if excluded > amount || inference > amount {
		return 0, fmt.Errorf("excluded %d and inference %d must be within the amount %d", excluded, inference, amount)
	}
	if amount == 0 {
		return 0, nil
	}
	return mulDivCeil(excluded, inference, amount), nil
}

// OrderSize is what the per-order limit looks at. Amount is the net compute
// amount of the order.
type OrderSize struct {
	ModelID        []byte
	ProfileVersion uint32
	Payer          sdk.AccAddress
	UnitPrice      uint64
	Units          uint64
	Amount         uint64
}

// OrderLimits are the largest unit price and quantity that count in full.
type OrderLimits struct{ UnitPrice, Quantity uint64 }

// NewOrderLimits returns the limits for the percentiles of the days before, or for
// none. The reference values of the whitelist entry count in full in any case.
func (p EmissionParamsV1) NewOrderLimits(reference, percentile OrderLimits) OrderLimits {
	return OrderLimits{
		UnitPrice: min(max(reference.UnitPrice, percentile.UnitPrice), mulDivSaturating(reference.UnitPrice, orConstant(p.OutlierPriceCapMultipleBps, OutlierPriceCapMultipleBps), uint64(maxBasisPoints))),
		Quantity:  max(reference.Quantity, mulDivSaturating(percentile.Quantity, orConstant(p.OutlierQuantityMultipleBps, OutlierQuantityMultipleBps), uint64(maxBasisPoints))),
	}
}

// ValidateReference checks that the reference values describe an ordinary order:
// they are the limits of a model without samples.
func (e WhitelistEntry) ValidateReference() error {
	price, err := shared.ParseAmount(e.ReferenceUnitPrice)
	if err != nil {
		return fmt.Errorf("reference_unit_price: %w", err)
	}
	// A price is per million units.
	if cost := mulDivSaturating(price, e.ReferenceQuantity, 1_000_000); cost < MinReferenceOrder || cost > MaxReferenceOrder {
		return fmt.Errorf("an order of the reference price and quantity costs %d, which is not in [%d, %d]", cost, MinReferenceOrder, MaxReferenceOrder)
	}
	return nil
}

// Limit truncates an amount to the limits: a price or a quantity above its limit
// counts as if it were at the limit.
func (l OrderLimits) Limit(order OrderSize) uint64 {
	amount := order.Amount
	if order.UnitPrice > l.UnitPrice {
		amount = mulDivSaturating(amount, l.UnitPrice, order.UnitPrice)
	}
	if order.Units > l.Quantity {
		amount = mulDivSaturating(amount, l.Quantity, order.Units)
	}
	return amount
}

// OrderCap is max_order_amount. Empty or zero sets no limit.
func (p EmissionParamsV1) OrderCap() (uint64, error) {
	if p.MaxOrderAmount.AtomicUnits == "" {
		return 0, nil
	}
	return shared.ParseAmount(p.MaxOrderAmount)
}

// LimitOrderAmount cuts an amount to max_order_amount.
func (p EmissionParamsV1) LimitOrderAmount(amount uint64) (uint64, error) {
	most, err := p.OrderCap()
	if err != nil || most == 0 {
		return amount, err
	}
	return min(amount, most), nil
}

// nextBucketBound returns the largest value of the bucket after the one that ends
// at bound.
func nextBucketBound(bound uint64, widthBps uint32) uint64 {
	if bound == math.MaxUint64 {
		return bound
	}
	return max(bound+1, mulDivSaturating(bound, uint64(maxBasisPoints)+uint64(widthBps), uint64(maxBasisPoints)))
}

// BucketIndex returns the histogram bucket of a value. Bucket 0 holds the values
// up to one, and each later one is widthBps wide, relative to where it starts,
// and holds one value at least.
func BucketIndex(value uint64, widthBps uint32) uint32 {
	index := uint32(0)
	for bound := uint64(1); value > bound; index++ {
		bound = nextBucketBound(bound, widthBps)
	}
	return index
}

// AddSample counts a value in ascending buckets.
func AddSample(buckets []HistogramBucket, index uint32) []HistogramBucket {
	at := sort.Search(len(buckets), func(i int) bool { return buckets[i].Index >= index })
	if at < len(buckets) && buckets[at].Index == index {
		buckets[at].Count++
		return buckets
	}
	buckets = append(buckets, HistogramBucket{})
	copy(buckets[at+1:], buckets[at:])
	buckets[at] = HistogramBucket{Index: index, Count: 1}
	return buckets
}

// SampleCount is a number of samples with a value of at most Bound, and above the
// bucket before it.
type SampleCount struct{ Bound, Count uint64 }

// BucketCounts gives the buckets of one histogram their bounds. Histograms with
// different widths can be joined afterwards.
func BucketCounts(buckets []HistogramBucket, widthBps uint32) ([]SampleCount, error) {
	counts := make([]SampleCount, 0, len(buckets))
	index, bound := uint32(0), uint64(1)
	for i, bucket := range buckets {
		if i != 0 && bucket.Index <= buckets[i-1].Index {
			return nil, fmt.Errorf("histogram buckets must ascend")
		}
		for ; index < bucket.Index; index++ {
			if bound == math.MaxUint64 {
				return nil, fmt.Errorf("histogram bucket %d is out of range", bucket.Index)
			}
			bound = nextBucketBound(bound, widthBps)
		}
		counts = append(counts, SampleCount{Bound: bound, Count: bucket.Count})
	}
	return counts, nil
}

// SamplePercentile returns the bound of the first bucket that at least bps of the
// samples do not exceed, and the number of samples.
func SamplePercentile(counts []SampleCount, bps uint32) (value, samples uint64) {
	sort.SliceStable(counts, func(i, j int) bool { return counts[i].Bound < counts[j].Bound })
	for _, count := range counts {
		samples += count.Count
	}
	passed := uint64(0)
	for _, count := range counts {
		passed += count.Count
		value = count.Bound
		if mulDivSaturating(passed, uint64(maxBasisPoints), 1) >= mulDivSaturating(samples, uint64(bps), 1) {
			break
		}
	}
	return value, samples
}
