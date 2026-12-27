package types

import (
	"math"
	"math/rand"
	"sort"
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	shared "github.com/TrueOpen/node/x/shared/types"
)

const (
	testMultiple = uint32(30_000)
	testExempt   = uint64(3_000)
)

func percent(value uint64) uint64 { return value * ShareDenominator / 100 }

func countedOf(t *testing.T, multiple uint32, exempt uint64, flows ...WorkerFlow) []uint64 {
	t.Helper()
	flows = append([]WorkerFlow(nil), flows...)
	for i := range flows {
		flows[i].Exempt = exempt
	}
	counted, err := LimitConcentration(flows, multiple)
	require.NoError(t, err)
	require.Len(t, counted, len(flows))
	return counted
}

func total(values []uint64) (sum uint64) {
	for _, value := range values {
		sum += value
	}
	return sum
}

func TestLimitConcentration(t *testing.T) {
	for name, tc := range map[string]struct {
		flows []WorkerFlow
		want  []uint64
	}{
		"nothing":                       {nil, []uint64{}},
		"within three times its weight": {[]WorkerFlow{{Amount: 300_000, Share: percent(10)}, {Amount: 700_000, Share: percent(90)}}, []uint64{300_000, 700_000}},
		"a third of the weight is never limited": {
			[]WorkerFlow{{Amount: 1_000_000, Share: ShareDenominator/3 + 1}}, []uint64{1_000_000},
		},
		"alone below a third keeps its share": {[]WorkerFlow{{Amount: 1_000_000, Share: percent(20)}}, []uint64{200_000}},
		"no weight keeps the exempt amount": {
			[]WorkerFlow{{Amount: 10_000, Share: 0}, {Amount: 90_000, Share: percent(100)}}, []uint64{testExempt, 90_000},
		},
		"a small flow is not limited": {[]WorkerFlow{{Amount: testExempt, Share: 0}}, []uint64{testExempt}},
		"an unknown share is not limited": {
			[]WorkerFlow{{Amount: 1_000_000, Unlimited: true}}, []uint64{1_000_000},
		},
		// The share of what was sent is more than 0.3 * (x + 100000).
		"the share of what was sent counts": {
			[]WorkerFlow{{Amount: 900_000, Share: percent(10)}, {Amount: 100_000, Share: percent(90)}}, []uint64{100_000, 100_000},
		},
		// x = 0.3 * (x + 500000)
		"what does not count does not raise the multiple": {
			[]WorkerFlow{{Amount: 500_000, Share: percent(10)}, {Amount: 500_000, Share: percent(90)}}, []uint64{214_285, 500_000},
		},
	} {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, tc.want, countedOf(t, testMultiple, testExempt, tc.flows...))
		})
	}
	require.Equal(t, []uint64{5_000}, countedOf(t, 0, 0, WorkerFlow{Amount: 5_000}), "a multiple of zero disables the limit")
	_, err := LimitConcentration([]WorkerFlow{{Amount: math.MaxUint64}, {Amount: 1}}, testMultiple)
	require.Error(t, err)
	_, err = LimitConcentration([]WorkerFlow{{Share: ShareDenominator + 1}}, testMultiple)
	require.Error(t, err)
	require.Equal(t, []uint64{math.MaxUint64}, countedOf(t, 1_000_000, 0, WorkerFlow{Amount: math.MaxUint64, Share: ShareDenominator}))
}

// Every result is its own limit, more flow never lowers what counts in total, and
// dividing a node does not raise it.
func TestLimitConcentrationProperties(t *testing.T) {
	random := rand.New(rand.NewSource(14))
	for run := 0; run < 2_000; run++ {
		flows := make([]WorkerFlow, 1+random.Intn(12))
		left := ShareDenominator
		for i := range flows {
			flows[i] = WorkerFlow{Amount: uint64(random.Int63n(1_000_000_000)), Share: uint64(random.Int63n(int64(left/2 + 1)))}
			left -= flows[i].Share
		}
		counted := countedOf(t, testMultiple, testExempt, flows...)
		sum, sent := total(counted), uint64(0)
		for _, flow := range flows {
			sent += flow.Amount
		}
		for i, flow := range flows {
			require.LessOrEqual(t, counted[i], flow.Amount)
			limit := max(testExempt, mulDivFloor(sent, flow.Share, ShareDenominator), mulDivFloor(sum, 3*flow.Share, ShareDenominator))
			require.InDelta(t, float64(min(flow.Amount, limit)), float64(counted[i]), float64(3*len(flows)+1))
		}
		more := append([]WorkerFlow(nil), flows...)
		more[0].Amount += 1_000
		require.GreaterOrEqual(t, total(countedOf(t, testMultiple, testExempt, more...))+uint64(3*len(more)), sum, "up to rounding")

		split := append([]WorkerFlow(nil), flows...)
		half := split[0]
		half.Amount, half.Share = half.Amount/2, half.Share/2
		split[0].Amount -= half.Amount
		split[0].Share -= half.Share
		split = append(split, half)
		require.LessOrEqual(t, total(countedOf(t, testMultiple, 0, split...)), total(countedOf(t, testMultiple, 0, flows...))+uint64(3*len(split)),
			"dividing a node gains nothing beyond rounding")
	}
}

// Honest draws by weight are not limited, whatever the sizes of the nodes, as long
// as a third of the weight or more takes orders.
func TestLimitConcentrationLeavesHonestDispatchAlone(t *testing.T) {
	random := rand.New(rand.NewSource(15))
	for name, tc := range map[string]struct {
		weights []uint64
		online  int
	}{
		"equal nodes":         {[]uint64{10, 10, 10, 10, 10, 10, 10, 10, 10, 10}, 10},
		"one large node":      {[]uint64{500, 10, 10, 10, 10, 10, 10, 10, 10, 10}, 10},
		"half of them online": {[]uint64{10, 10, 10, 10, 10, 10, 10, 10, 10, 10}, 5},
	} {
		t.Run(name, func(t *testing.T) {
			all, online := uint64(0), uint64(0)
			for i, weight := range tc.weights {
				all += weight
				if i < tc.online {
					online += weight
				}
			}
			for day := 0; day < 200; day++ {
				flows := make([]WorkerFlow, tc.online)
				for i := range flows {
					flows[i].Share = mulDivCeil(tc.weights[i], ShareDenominator, all)
				}
				sent := uint64(0)
				for order := 0; order < 2_000; order++ {
					draw := uint64(random.Int63n(int64(online)))
					for i := range flows {
						if draw < tc.weights[i] {
							flows[i].Amount += 100
							break
						}
						draw -= tc.weights[i]
					}
					sent += 100
				}
				require.Equal(t, sent, total(countedOf(t, testMultiple, testExempt, flows...)))
			}
		})
	}
}

// With few nodes taking orders each still counts for its share of what was sent, so
// what counts falls with the part that takes orders and does not vanish.
func TestLimitConcentrationWithFewNodesOnline(t *testing.T) {
	for online, want := range map[int]uint64{100: 100, 50: 100, 34: 100, 30: 30, 20: 20, 10: 10, 1: 1} {
		flows := make([]WorkerFlow, online)
		for i := range flows {
			flows[i] = WorkerFlow{Amount: 44_100_000_000 / uint64(online), Share: percent(1)}
		}
		sent := flows[0].Amount * uint64(online)
		require.InDelta(t, float64(want), 100*float64(total(countedOf(t, testMultiple, 0, flows...)))/float64(sent), 0.01, "%d of 100", online)
	}
}

func TestExcludedInference(t *testing.T) {
	for _, tc := range [][4]uint64{{0, 98, 100, 0}, {100, 98, 100, 98}, {50, 98, 100, 49}, {1, 98, 100, 1}, {0, 0, 0, 0}, {math.MaxUint64, math.MaxUint64, math.MaxUint64, math.MaxUint64}} {
		got, err := ExcludedInference(tc[0], tc[1], tc[2])
		require.NoError(t, err)
		require.Equal(t, tc[3], got)
	}
	_, err := ExcludedInference(2, 1, 1)
	require.Error(t, err)
	_, err = ExcludedInference(1, 2, 1)
	require.Error(t, err)
	_, err = ShareRoundedUp(1, 0)
	require.Error(t, err)
}

func TestOrderLimits(t *testing.T) {
	limits := OrderLimits{UnitPrice: 100, Quantity: 1_000}
	require.Equal(t, uint64(900), limits.Limit(OrderSize{UnitPrice: 100, Units: 1_000, Amount: 900}))
	require.Equal(t, uint64(500), limits.Limit(OrderSize{UnitPrice: 200, Units: 1_000, Amount: 1_000}))
	require.Equal(t, uint64(250), limits.Limit(OrderSize{UnitPrice: 200, Units: 2_000, Amount: 1_000}))
	require.Zero(t, OrderLimits{}.Limit(OrderSize{UnitPrice: 1, Units: 1, Amount: 5}))

	reference := OrderLimits{UnitPrice: 100, Quantity: 1_000}
	require.Equal(t, reference, DefaultParams().NewOrderLimits(reference, OrderLimits{}))
	require.Equal(t, reference, DefaultParams().NewOrderLimits(reference, OrderLimits{UnitPrice: 1, Quantity: 1}), "never below the reference")
	require.Equal(t, OrderLimits{UnitPrice: 200, Quantity: 4_000}, DefaultParams().NewOrderLimits(reference, OrderLimits{UnitPrice: 200, Quantity: 2_000}))
	require.Equal(t, uint64(300), DefaultParams().NewOrderLimits(reference, OrderLimits{UnitPrice: 10_000}).UnitPrice)
	require.Equal(t, uint64(math.MaxUint64), DefaultParams().NewOrderLimits(reference, OrderLimits{Quantity: math.MaxUint64}).Quantity)
}

func TestValidateReference(t *testing.T) {
	for _, tc := range []struct {
		price, quantity uint64
		ok              bool
	}{
		{1, 1, false}, {MinReferenceOrder, 1_000_000, true}, {MinReferenceOrder - 1, 1_000_000, false},
		{MaxReferenceOrder, 1_000_000, true}, {MaxReferenceOrder + 1, 1_000_000, false}, {math.MaxUint64, math.MaxUint64, false},
	} {
		err := WhitelistEntry{ReferenceUnitPrice: shared.NewAmount(tc.price), ReferenceQuantity: tc.quantity}.ValidateReference()
		require.Equal(t, tc.ok, err == nil, "%d %d: %v", tc.price, tc.quantity, err)
	}
}

func TestHistogramBuckets(t *testing.T) {
	for _, width := range []uint32{minOutlierBucketWidthBps, 500, 10_000} {
		previous := uint32(0)
		for _, value := range []uint64{1, 2, 3, 20, 21, 500, 501, 1_000_000, 1 << 40, math.MaxUint64 - 1, math.MaxUint64} {
			index := BucketIndex(value, width)
			require.GreaterOrEqual(t, index, previous)
			previous = index
			counts, err := BucketCounts([]HistogramBucket{{Index: index, Count: 1}}, width)
			require.NoError(t, err)
			require.GreaterOrEqual(t, counts[0].Bound, value, "a value is within the bound of its bucket")
			if value > 1_000 {
				require.LessOrEqual(t, float64(counts[0].Bound), float64(value)*(1+float64(width)/10_000)*1.000001)
			}
		}
	}
	_, err := BucketCounts([]HistogramBucket{{Index: math.MaxUint32, Count: 1}}, 500)
	require.Error(t, err)
	_, err = BucketCounts([]HistogramBucket{{Index: 3}, {Index: 3}}, 500)
	require.Error(t, err)
	var buckets []HistogramBucket
	for _, index := range []uint32{5, 1, 5, 9, 1, 5} {
		buckets = AddSample(buckets, index)
	}
	require.Equal(t, []HistogramBucket{{Index: 1, Count: 2}, {Index: 5, Count: 3}, {Index: 9, Count: 1}}, buckets)
}

func TestSamplePercentile(t *testing.T) {
	value, samples := SamplePercentile(nil, 9_500)
	require.Zero(t, value)
	require.Zero(t, samples)
	value, samples = SamplePercentile([]SampleCount{{Bound: 9, Count: 5}, {Bound: 3, Count: 95}}, 9_500)
	require.Equal(t, uint64(3), value)
	require.Equal(t, uint64(100), samples)
	value, _ = SamplePercentile([]SampleCount{{Bound: 9, Count: 6}, {Bound: 3, Count: 94}}, 9_500)
	require.Equal(t, uint64(9), value)

	// Against the exact percentile of random values.
	random := rand.New(rand.NewSource(16))
	var values []uint64
	var buckets []HistogramBucket
	for i := 0; i < 5_000; i++ {
		value := uint64(math.Exp(random.NormFloat64()+10)) + 1
		values = append(values, value)
		buckets = AddSample(buckets, BucketIndex(value, 500))
	}
	sort.Slice(values, func(i, j int) bool { return values[i] < values[j] })
	counts, err := BucketCounts(buckets, 500)
	require.NoError(t, err)
	got, _ := SamplePercentile(counts, 9_500)
	exact := values[len(values)*95/100-1]
	require.GreaterOrEqual(t, got, exact)
	require.LessOrEqual(t, float64(got), float64(exact)*1.0501)
}

// Over n days in a row at most n+1 daily amounts count, however the flow is spread.
func TestDailyAllowance(t *testing.T) {
	require.Equal(t, uint64(math.MaxUint64), DailyAllowance(math.MaxUint64, 0))
	require.Zero(t, DailyAllowance(0, 5))
	random := rand.New(rand.NewSource(1))
	const daily, days = uint64(1_000), 200
	before, counted := uint64(0), uint64(0)
	for range days {
		flow := uint64(random.Intn(4_000))
		if random.Intn(3) == 0 {
			flow = 0
		}
		counted += min(flow, DailyAllowance(daily, before))
		before = flow
	}
	require.LessOrEqual(t, counted, (days+1)*daily)
	require.Greater(t, counted, days*daily/2)
}

func TestExemptAmount(t *testing.T) {
	require.Equal(t, uint64(3_000), DefaultParams().ExemptAmount(3_000, 300_000))
	require.Equal(t, uint64(2_999), DefaultParams().ExemptAmount(3_000, 299_999))
	require.Zero(t, DefaultParams().ExemptAmount(3_000, 0))
}

// The parameters replace the constants, and zero keeps them.
func TestLimitParametersReplaceTheConstants(t *testing.T) {
	params := DefaultParams()
	require.Equal(t, OutlierMinSamples, params.OrderSamplesNeeded())
	params.OutlierMinSamples, params.OutlierQuantityMultipleBps, params.OutlierPriceCapMultipleBps, params.ConcentrationExemptBondBps = 7, 15_000, 50_000, 200
	require.NoError(t, params.Validate())
	require.Equal(t, uint64(7), params.OrderSamplesNeeded())
	require.Equal(t, OrderLimits{UnitPrice: 500, Quantity: 3_000}, params.NewOrderLimits(OrderLimits{UnitPrice: 100, Quantity: 1_000}, OrderLimits{UnitPrice: 10_000, Quantity: 2_000}))
	require.Equal(t, uint64(2_000), params.ExemptAmount(3_000, 100_000))
	for name, mutate := range map[string]func(*EmissionParamsV1){
		"quantity below one time": func(p *EmissionParamsV1) { p.OutlierQuantityMultipleBps = 9_999 },
		"price below one time":    func(p *EmissionParamsV1) { p.OutlierPriceCapMultipleBps = 9_999 },
		"quantity too large":      func(p *EmissionParamsV1) { p.OutlierQuantityMultipleBps = 1_000_001 },
		"price too large":         func(p *EmissionParamsV1) { p.OutlierPriceCapMultipleBps = 1_000_001 },
		"more than the bond":      func(p *EmissionParamsV1) { p.ConcentrationExemptBondBps = 10_001 },
	} {
		changed := params
		mutate(&changed)
		require.Error(t, changed.Validate(), name)
	}
}

func TestGenesisLimitRowsValidate(t *testing.T) {
	worker, model := sdk.AccAddress(make([]byte, 20)).String(), make([]byte, 32)
	valid := func() *GenesisState {
		gs := DefaultGenesis()
		gs.NodeWeightShares = []NodeWeightShare{
			{Day: 1, ModelId: model, ProfileVersion: 1, WorkerAddress: worker, SharePpb: 2 * ShareDenominator},
			{Day: 1, ModelId: model, ProfileVersion: 2, WorkerAddress: worker, SharePpb: 1},
		}
		gs.DayModelPoolWeights = []DayModelPoolWeight{{Day: 1, ModelId: model, ProfileVersion: 1, TotalWeight: 1}}
		gs.NodeDayBonds = []NodeDayBond{{Day: 1, WorkerAddress: worker, Bond: shared.NewAmount(1)}}
		gs.DayNodeQuotas = []DayNodeQuota{{Day: 1, ValueBpsOfBond: 1}}
		return gs
	}
	require.NoError(t, valid().Validate())
	for name, mutate := range map[string]func(*GenesisState){
		"share above the models": func(gs *GenesisState) { gs.NodeWeightShares[0].SharePpb++ },
		"models of another day":  func(gs *GenesisState) { gs.NodeWeightShares[1].Day = 2 },
		"no share":               func(gs *GenesisState) { gs.NodeWeightShares[1].SharePpb = 0 },
		"share without a model":  func(gs *GenesisState) { gs.NodeWeightShares[0].ModelId = []byte{1} },
		"share without a node":   func(gs *GenesisState) { gs.NodeWeightShares[0].WorkerAddress = "x" },
		"total of no model":      func(gs *GenesisState) { gs.DayModelPoolWeights[0].ModelId = nil },
		"no total":               func(gs *GenesisState) { gs.DayModelPoolWeights[0].TotalWeight = 0 },
		"bond of nobody":         func(gs *GenesisState) { gs.NodeDayBonds[0].WorkerAddress = "" },
		"no quota":               func(gs *GenesisState) { gs.DayNodeQuotas[0].ValueBpsOfBond = 0 },
	} {
		gs := valid()
		mutate(gs)
		require.Error(t, gs.Validate(), name)
	}
}
