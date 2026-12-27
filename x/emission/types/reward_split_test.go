package types

import (
	"math"
	"math/big"
	"math/rand"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestShares(t *testing.T) {
	share, err := ShareOf(math.MaxUint64, math.MaxUint64-1, math.MaxUint64)
	require.NoError(t, err)
	require.Equal(t, uint64(math.MaxUint64-1), share)
	share, err = ShareOf(5, 0, 0)
	require.NoError(t, err)
	require.Zero(t, share)
	_, err = ShareOf(5, 2, 1)
	require.Error(t, err)
	huge := new(big.Int).Lsh(big.NewInt(1), 100)
	share, err = ShareOfBig(math.MaxUint64, huge, huge)
	require.NoError(t, err)
	require.Equal(t, uint64(math.MaxUint64), share)
	_, err = ShareOfBig(1, huge, big.NewInt(1))
	require.Error(t, err)
	_, err = ShareOfBig(1, big.NewInt(-1), big.NewInt(1))
	require.Error(t, err)
	for _, text := range []string{"01", "-1", "+1", "1e3", " 1"} {
		_, err := ParseInteger(text)
		require.Error(t, err, text)
	}
	for text, want := range map[string]int64{"": 0, "0": 0, "70": 70} {
		got, err := ParseInteger(text)
		require.NoError(t, err)
		require.Equal(t, want, got.Int64())
	}
}

func TestDelegatorPart(t *testing.T) {
	// 100 of income, one part own and three parts delegated: gross 75, and a
	// commission of 5% is rounded up to 4.
	part, err := DelegatorPart(100, 10, 30, 500)
	require.NoError(t, err)
	require.Equal(t, uint64(71), part)
	part, err = DelegatorPart(100, 10, 0, 500)
	require.NoError(t, err)
	require.Zero(t, part)
	part, err = DelegatorPart(100, 0, 0, 0)
	require.NoError(t, err)
	require.Zero(t, part)
	_, err = DelegatorPart(1, 1, 1, 10_001)
	require.Error(t, err)
	_, err = DelegatorPart(1, math.MaxUint64, 1, 0)
	require.Error(t, err)

	random := rand.New(rand.NewSource(1))
	for i := 0; i < 5_000; i++ {
		income, added := uint64(random.Int63n(1e9)), uint64(random.Int63n(1e4))
		self, delegated, commission := uint64(random.Int63n(1e6)), uint64(random.Int63n(1e7)), uint32(random.Intn(10_001))
		before, err := DelegatorPart(income, self, delegated, commission)
		require.NoError(t, err)
		after, err := DelegatorPart(income+added, self, delegated, commission)
		require.NoError(t, err)
		require.LessOrEqual(t, before, after)
		require.LessOrEqual(t, after-before, added, "a credit never owes the delegators more than it brought")
	}
}

func TestReplacedFloorIsInForceOnItsFirstDay(t *testing.T) {
	params := DefaultParams().DailyParams()
	for _, day := range []uint64{0, 1, 29, 30, 60} {
		for _, floor := range []uint64{1, 2, 32, 33, 34, 97, 100, 300_000 * UTO1PerTO1, MaxSupplySideMint} {
			state := SettlementState{Day: day, SupplyQuota: MaxSupplySideMint, ValidatorFloor: 5}
			state, err := state.WithValidatorFloor(floor, params)
			require.NoError(t, err)
			result, next, err := SettleDay(state, params, 0)
			require.NoError(t, err)
			require.Equal(t, floor, result.ValidatorFloor, "day %d", day)
			require.Equal(t, floor, next.ValidatorFloor)
		}
	}
	_, err := (SettlementState{Day: 30}).WithValidatorFloor(math.MaxUint64, params)
	require.Error(t, err)
}

func TestOrderFlowValidate(t *testing.T) {
	good := func() OrderFlow {
		return OrderFlow{
			Day: 1, ModelID: make([]byte, 32), ProfileVersion: 1, Payer: []byte{1}, Gateway: []byte{2}, Worker: []byte{3},
			ComputeAmount: 100, InferenceFee: 98, CheckerFees: []CheckerFee{{Checker: []byte{4}, Amount: 2}}, Basis: DispatchBasisDrawn,
		}
	}
	require.NoError(t, good().Validate())
	for name, mutate := range map[string]func(*OrderFlow){
		"model":   func(f *OrderFlow) { f.ModelID = f.ModelID[:31] },
		"version": func(f *OrderFlow) { f.ProfileVersion = 0 },
		"payer":   func(f *OrderFlow) { f.Payer = nil },
		"gateway": func(f *OrderFlow) { f.Gateway = nil },
		"worker":  func(f *OrderFlow) { f.Worker = nil },
		"fee":     func(f *OrderFlow) { f.InferenceFee = 101 },
		"basis":   func(f *OrderFlow) { f.Basis = 0 },
		"basis 4": func(f *OrderFlow) { f.Basis = 4 },
		"checker": func(f *OrderFlow) { f.CheckerFees[0].Checker = nil },
	} {
		flow := good()
		mutate(&flow)
		require.Error(t, flow.Validate(), name)
	}
}
