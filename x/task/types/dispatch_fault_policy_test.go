package types

import (
	"math"
	"math/big"
	"math/rand"
	"testing"

	"github.com/stretchr/testify/require"

	shared "github.com/TrueOpen/node/x/shared/types"
)

const (
	kindDraw     = shared.DispatchChallengeKindV1_DISPATCH_CHALLENGE_KIND_V1_DRAW
	kindOmission = shared.DispatchChallengeKindV1_DISPATCH_CHALLENGE_KIND_V1_OMISSION
	kindSkip     = shared.DispatchChallengeKindV1_DISPATCH_CHALLENGE_KIND_V1_SKIP
	kindRoster   = shared.DispatchChallengeKindV1_DISPATCH_CHALLENGE_KIND_V1_ROSTER_UNAVAILABLE
)

func TestDispatchFaultPolicyZeroValueIsTheFixedAmount(t *testing.T) {
	var p DispatchFaultPolicy
	require.NoError(t, p.Validate())
	for kind := shared.DispatchChallengeKindV1(1); int(kind) <= dispatchChallengeKindCount; kind++ {
		for _, charged := range []uint64{0, 10_000, math.MaxUint64} {
			require.EqualValues(t, 10_000, p.Penalty(kind, 10_000, 10_000, 5_000_000, charged))
		}
		require.Zero(t, p.StakeShortfall(kind, 10_000, 0, math.MaxUint64, 0))
	}
	require.False(t, p.Suspends(math.MaxUint64, 1))
}

func TestDispatchFaultPolicyAmounts(t *testing.T) {
	p := RecommendedDispatchFaultPolicy()
	require.NoError(t, p.Validate())
	const fixed = uint64(10_000)
	// 2 TO1 order: 10 times its value, twice at most.
	require.EqualValues(t, 20_000_000, p.Penalty(kindDraw, fixed, fixed, 2_000_000, 0))
	require.EqualValues(t, 20_000_000, p.Penalty(kindOmission, fixed, fixed, 2_000_000, 20_000_000))
	require.Zero(t, p.Penalty(kindOmission, fixed, fixed, 2_000_000, 40_000_000))
	require.EqualValues(t, 5, p.Penalty(kindDraw, fixed, fixed, 2_000_000, 39_999_995))
	// An order of little value costs the fixed amount, once.
	require.EqualValues(t, fixed, p.Penalty(kindDraw, fixed, fixed, 10, 0))
	require.Zero(t, p.Penalty(kindOmission, fixed, fixed, 10, fixed))
	// Faults upheld for want of an answer stay small whatever the order is worth.
	for _, kind := range []shared.DispatchChallengeKindV1{kindSkip, kindRoster} {
		require.EqualValues(t, fixed, p.Penalty(kind, fixed, fixed, math.MaxUint64, 0))
		require.Zero(t, p.StakeShortfall(kind, fixed, 0, math.MaxUint64, 0))
	}
}

func TestDispatchFaultPolicyStakeCoversOnlyTheShortfall(t *testing.T) {
	p := RecommendedDispatchFaultPolicy()
	require.Zero(t, p.StakeShortfall(kindDraw, 100, 100, 1_000_000, 0))
	require.EqualValues(t, 40, p.StakeShortfall(kindDraw, 100, 60, 1_000_000, 0))
	require.EqualValues(t, 10_000, p.StakeShortfall(kindDraw, 1_000_000, 0, 1_000_000, 0))
	require.EqualValues(t, 1, p.StakeShortfall(kindDraw, 1_000_000, 0, 1_000_000, 9_999))
	require.Zero(t, p.StakeShortfall(kindDraw, 1_000_000, 0, 1_000_000, 20_000))
}

func TestDispatchFaultPolicySuspendsOnRatioAndCount(t *testing.T) {
	p := RecommendedDispatchFaultPolicy()
	require.False(t, p.Suspends(19, 19), "too few")
	require.True(t, p.Suspends(20, 400))
	require.False(t, p.Suspends(20, 401), "below the ratio")
	require.False(t, p.Suspends(1_000, 1_000_000), "a large gateway with a small share")
	require.True(t, p.Suspends(math.MaxUint64, math.MaxUint64))
}

func TestDispatchFaultPolicyBoundsHoldForAnySequence(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	pick := func() uint64 { return r.Uint64() >> uint(r.Intn(64)) }
	for range 20_000 {
		p := DispatchFaultPolicy{OrderMultipleBps: 1 + uint32(r.Intn(int(MaxDispatchOrderMultipleBps))), StakeDailyCapBps: uint32(r.Intn(10_001))}
		p.OrderCapMultipleBps = p.OrderMultipleBps + uint32(r.Intn(int(MaxDispatchOrderMultipleBps-p.OrderMultipleBps)+1))
		require.NoError(t, p.Validate())
		value, largest, stake := pick(), pick(), pick()
		charged, taken := new(big.Int), uint64(0)
		for range 6 {
			kind := shared.DispatchChallengeKindV1(1 + r.Intn(dispatchChallengeKindCount))
			fixed := min(pick(), largest)
			penalty := p.Penalty(kind, fixed, largest, value, charged.Uint64())
			charged.Add(charged, new(big.Int).SetUint64(penalty))
			require.True(t, charged.IsUint64())
			require.LessOrEqual(t, charged.Uint64(), p.OrderCap(value, largest))
			paid := min(pick(), penalty)
			fromStake := p.StakeShortfall(kind, penalty, paid, stake, taken)
			require.LessOrEqual(t, fromStake, penalty-paid)
			taken += fromStake
			require.LessOrEqual(t, taken, stake)
			require.LessOrEqual(t, taken, saturatingBps(stake, p.StakeDailyCapBps))
		}
	}
}

func TestSaturatingBpsAgainstBigInt(t *testing.T) {
	r := rand.New(rand.NewSource(2))
	for range 20_000 {
		amount, bps := r.Uint64()>>uint(r.Intn(64)), uint32(r.Intn(int(MaxDispatchOrderMultipleBps)+1))
		want := new(big.Int).Mul(new(big.Int).SetUint64(amount), big.NewInt(int64(bps)))
		want.Quo(want, big.NewInt(10_000))
		if !want.IsUint64() {
			want.SetUint64(math.MaxUint64)
		}
		require.Equal(t, want.Uint64(), saturatingBps(amount, bps))
	}
}

func TestDispatchFaultPolicyRefusesInconsistentValues(t *testing.T) {
	for name, change := range map[string]func(*DispatchFaultPolicy){
		"multiple too large": func(p *DispatchFaultPolicy) {
			p.OrderMultipleBps = MaxDispatchOrderMultipleBps + 1
			p.OrderCapMultipleBps = p.OrderMultipleBps
		},
		"cap below one fault": func(p *DispatchFaultPolicy) { p.OrderCapMultipleBps = p.OrderMultipleBps - 1 },
		"stake over 100%":     func(p *DispatchFaultPolicy) { p.StakeDailyCapBps = 10_001 },
		"ratio over 100%":     func(p *DispatchFaultPolicy) { p.SuspendRatioBps = 10_001 },
		"ratio without count": func(p *DispatchFaultPolicy) { p.SuspendMinFaults = 0 },
		"count without ratio": func(p *DispatchFaultPolicy) { p.SuspendRatioBps = 0 },
	} {
		p := RecommendedDispatchFaultPolicy()
		change(&p)
		require.Error(t, p.Validate(), name)
	}
}
