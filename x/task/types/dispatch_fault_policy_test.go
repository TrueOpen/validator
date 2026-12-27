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
	kindDouble   = shared.DispatchChallengeKindV1_DISPATCH_CHALLENGE_KIND_V1_DOUBLE_DISPATCH
	kindRoster   = shared.DispatchChallengeKindV1_DISPATCH_CHALLENGE_KIND_V1_ROSTER_UNAVAILABLE
)

func TestDispatchFaultPolicyZeroValueIsTheFixedAmount(t *testing.T) {
	var p DispatchFaultPolicy
	require.NoError(t, p.Validate())
	require.Equal(t, p, RecommendedDispatchFaultPolicy().ForFeeRule(4), "only rule 5 takes the policy")
	require.Equal(t, RecommendedDispatchFaultPolicy(), RecommendedDispatchFaultPolicy().ForFeeRule(5))
	rich := DispatchPurse{Balance: math.MaxUint64, DayStart: math.MaxUint64}
	for kind := shared.DispatchChallengeKindV1(1); int(kind) <= dispatchChallengeKindCount; kind++ {
		for _, charged := range []uint64{0, 10_000, math.MaxUint64} {
			require.EqualValues(t, 10_000, p.Penalty(kind, 10_000, 10_000, 5_000_000, charged, charged))
		}
		// What the account does not hold is dropped, as it is today.
		require.Equal(t, DispatchCollection{FromAccount: 7_000}, p.Collect(kind, 10_000, DispatchPurse{Balance: 7_000, DayStart: 1, TakenToday: 9}, rich))
	}
	require.False(t, p.Suspends(DispatchDay{Records: 1, FaultyOrders: math.MaxUint64, FaultyBuyers: math.MaxUint64}))
}

func TestDispatchFaultPolicyAmounts(t *testing.T) {
	p := RecommendedDispatchFaultPolicy()
	require.NoError(t, p.Validate())
	const fixed, value = uint64(10_000), uint64(2_000_000)
	// 2 TO1 order: 3 times its value, and no more for a second fault of it.
	require.EqualValues(t, 6_000_000, p.Penalty(kindDraw, fixed, fixed, value, 0, 0))
	require.EqualValues(t, 6_000_000, p.Penalty(kindDouble, fixed, fixed, value, 0, 0))
	require.Zero(t, p.Penalty(kindDraw, fixed, fixed, value, 6_000_000, 0))
	require.EqualValues(t, 5, p.Penalty(kindDraw, fixed, fixed, value, 5_999_995, 0))
	// Compensation of the order counts against its cap, before and with the fault.
	require.EqualValues(t, 4_200_000, p.Penalty(kindDraw, fixed, fixed, value, 1_800_000, 0))
	require.EqualValues(t, fixed, p.Penalty(kindOmission, fixed, fixed, value, 0, 1_800_000))
	require.Zero(t, p.Penalty(kindOmission, fixed, fixed, value, 4_200_000, 1_800_000))
	// An order of little value costs the fixed amount, once.
	require.EqualValues(t, fixed, p.Penalty(kindDraw, fixed, fixed, 10, 0, 0))
	require.Zero(t, p.Penalty(kindDraw, fixed, fixed, 10, fixed, 0))
	// The other kinds stay small whatever the order is worth, and owe nothing.
	for _, kind := range []shared.DispatchChallengeKindV1{kindOmission, kindSkip, kindRoster} {
		require.EqualValues(t, fixed, p.Penalty(kind, fixed, fixed, math.MaxUint64, 0, 0))
		require.Zero(t, p.Collect(kind, fixed, DispatchPurse{}, DispatchPurse{Balance: math.MaxUint64, DayStart: math.MaxUint64}))
	}
}

func TestDispatchFaultPolicyCollectsWithinTheDayAndKeepsTheRestOwed(t *testing.T) {
	p := RecommendedDispatchFaultPolicy()
	account := DispatchPurse{Balance: 1_000_000, DayStart: 1_000_000}
	stake := DispatchPurse{Balance: 100_000_000, DayStart: 100_000_000}
	require.Equal(t, DispatchCollection{FromAccount: 200_000}, p.Collect(kindDraw, 200_000, account, stake))
	require.Equal(t, DispatchCollection{FromAccount: 200_000, FromStake: 1}, p.Collect(kindDraw, 200_001, account, stake))
	require.Equal(t, DispatchCollection{FromAccount: 200_000, FromStake: 1_000_000, Owed: 4_800_000}, p.Collect(kindDraw, 6_000_000, account, stake))
	// The bounds of the day are used up: all of the next penalty is owed, none of it is dropped.
	account.TakenToday, stake.TakenToday = 200_000, 1_000_000
	require.Equal(t, DispatchCollection{Owed: 6_000_000}, p.Collect(kindDraw, 6_000_000, account, stake))
}

func TestDispatchFaultPolicySuspendsOnRatioCountAndBuyers(t *testing.T) {
	p := RecommendedDispatchFaultPolicy()
	require.False(t, p.Suspends(DispatchDay{19, 19, 19}), "too few")
	require.True(t, p.Suspends(DispatchDay{400, 20, 5}))
	require.False(t, p.Suspends(DispatchDay{400, 20, 4}), "too few buyers")
	require.False(t, p.Suspends(DispatchDay{401, 20, 20}), "below the ratio")
	require.False(t, p.Suspends(DispatchDay{1_000_000, 1_000, 1_000}), "a large gateway with a small share")
	require.True(t, p.Suspends(DispatchDay{math.MaxUint64, math.MaxUint64, 5}))
}

func TestDispatchFaultPolicyBoundsHoldForAnySequence(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	pick := func() uint64 { return r.Uint64() >> uint(1+r.Intn(63)) }
	for range 20_000 {
		p := DispatchFaultPolicy{OrderMultipleBps: 1 + uint32(r.Intn(int(MaxDispatchOrderMultipleBps))),
			AccountDailyCapBps: 1 + uint32(r.Intn(10_000)), StakeDailyCapBps: uint32(r.Intn(10_001))}
		p.OrderCapMultipleBps = p.OrderMultipleBps + uint32(r.Intn(int(MaxDispatchOrderMultipleBps-p.OrderMultipleBps)+1))
		require.NoError(t, p.Validate())
		value, largest := pick(), pick()
		balance, held := pick(), pick()
		account, stake := DispatchPurse{Balance: balance, DayStart: balance}, DispatchPurse{Balance: held, DayStart: held}
		var charged, compensated uint64
		for range 6 {
			kind := shared.DispatchChallengeKindV1(1 + r.Intn(dispatchChallengeKindCount))
			fixed := min(pick(), largest)
			var compensation uint64
			if kind == kindOmission && compensated < 1<<60 {
				compensation = min(pick()>>8, account.Balance)
			}
			penalty := p.Penalty(kind, fixed, largest, value, charged, compensation)
			if penalty != 0 {
				require.LessOrEqual(t, charged+compensation+penalty, p.OrderCap(value, largest))
			}
			charged, compensated = charged+compensation+penalty, compensated+compensation
			require.LessOrEqual(t, charged-min(charged, compensated), p.OrderCap(value, largest), "penalties alone")
			account.Balance -= compensation

			got := p.Collect(kind, penalty, account, stake)
			require.LessOrEqual(t, got.FromAccount, account.Balance)
			require.LessOrEqual(t, got.FromStake, stake.Balance)
			if OrderSizedDispatchFault(kind) {
				require.Equal(t, penalty, got.FromAccount+got.FromStake+got.Owed, "nothing is dropped")
			} else {
				require.Zero(t, got.FromStake+got.Owed)
			}
			account.Balance, account.TakenToday = account.Balance-got.FromAccount, account.TakenToday+got.FromAccount
			stake.Balance, stake.TakenToday = stake.Balance-got.FromStake, stake.TakenToday+got.FromStake
			require.LessOrEqual(t, account.TakenToday, saturatingBps(account.DayStart, p.AccountDailyCapBps))
			require.LessOrEqual(t, stake.TakenToday, saturatingBps(stake.DayStart, p.StakeDailyCapBps))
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
			p.OrderMultipleBps, p.OrderCapMultipleBps = MaxDispatchOrderMultipleBps+1, MaxDispatchOrderMultipleBps+1
		},
		"cap below one fault":    func(p *DispatchFaultPolicy) { p.OrderCapMultipleBps = p.OrderMultipleBps - 1 },
		"cap without a multiple": func(p *DispatchFaultPolicy) { p.OrderMultipleBps = 0 },
		"account over 100%":      func(p *DispatchFaultPolicy) { p.AccountDailyCapBps = 10_001 },
		"stake over 100%":        func(p *DispatchFaultPolicy) { p.StakeDailyCapBps = 10_001 },
		"ratio over 100%":        func(p *DispatchFaultPolicy) { p.SuspendRatioBps = 10_001 },
		"ratio without count":    func(p *DispatchFaultPolicy) { p.SuspendMinFaults = 0 },
		"ratio without buyers":   func(p *DispatchFaultPolicy) { p.SuspendMinBuyers = 0 },
		"count without ratio":    func(p *DispatchFaultPolicy) { p.SuspendRatioBps = 0 },
	} {
		p := RecommendedDispatchFaultPolicy()
		change(&p)
		require.Error(t, p.Validate(), name)
	}
}
