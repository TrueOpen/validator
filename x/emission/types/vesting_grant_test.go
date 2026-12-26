package types_test

import (
	"math"
	"math/rand"
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/emission/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

func vestingAddress(b byte) string { return sdk.AccAddress(append(make([]byte, 19), b)).String() }

func validGrant(t *testing.T) types.VestingGrant {
	return types.VestingGrant{
		Id: 1, Category: types.VestingCategory_VESTING_CATEGORY_TEAM, BeneficiaryAddress: vestingAddress(1),
		Total: shared.NewAmount(840_000_000 * to1), StartTime: uint64(unix(t, "2027-01-31T08:00:00Z")),
		CliffMonths: 12, LinearMonths: 24, Released: shared.NewAmount(0),
	}
}

func TestVestingGrantValidate(t *testing.T) {
	require.NoError(t, validGrant(t).Validate())
	for want, mutate := range map[string]func(*types.VestingGrant){
		"id must be positive":            func(g *types.VestingGrant) { g.Id = 0 },
		"cannot hold a grant":            func(g *types.VestingGrant) { g.Category = types.VestingCategory_VESTING_CATEGORY_UNSPECIFIED },
		"beneficiary_address":            func(g *types.VestingGrant) { g.BeneficiaryAddress = "" },
		"pending_beneficiary_address":    func(g *types.VestingGrant) { g.PendingBeneficiaryAddress = "x" },
		"is the current beneficiary":     func(g *types.VestingGrant) { g.PendingBeneficiaryAddress = g.BeneficiaryAddress },
		"pending times without":          func(g *types.VestingGrant) { g.PendingExpiryTime = 1 },
		"start_time is required":         func(g *types.VestingGrant) { g.StartTime = 0 },
		"outside the vesting calendar":   func(g *types.VestingGrant) { g.StartTime = math.MaxUint64 },
		"total must be positive":         func(g *types.VestingGrant) { g.Total = shared.NewAmount(0) },
		"linear_months must be positive": func(g *types.VestingGrant) { g.LinearMonths = 0 },
		"last release is outside":        func(g *types.VestingGrant) { g.CliffMonths, g.LinearMonths = math.MaxUint32, math.MaxUint32 },
		"exceeds the total":              func(g *types.VestingGrant) { g.Released = shared.NewAmount(840_000_000*to1 + 1) },
		"released: amount":               func(g *types.VestingGrant) { g.Released = shared.Amount{} },
	} {
		grant := validGrant(t)
		mutate(&grant)
		require.ErrorContains(t, grant.Validate(), want)
	}
	for _, tc := range []struct {
		effective, expiry uint64
		ok                bool
	}{{1, 2, true}, {0, 0, false}, {0, 2, false}, {2, 2, false}, {3, 2, false}, {1, math.MaxUint64, false}} {
		grant := validGrant(t)
		grant.PendingBeneficiaryAddress = vestingAddress(2)
		grant.PendingEffectiveTime, grant.PendingExpiryTime = tc.effective, tc.expiry
		require.Equal(t, tc.ok, grant.Validate() == nil, "%d %d", tc.effective, tc.expiry)
	}
	// The last month of the calendar is still usable.
	grant := validGrant(t)
	grant.StartTime, grant.CliffMonths, grant.LinearMonths = uint64(unix(t, "9999-01-31T23:59:59Z")), 1, 10
	require.NoError(t, grant.Validate())
	grant.LinearMonths++
	require.Error(t, grant.Validate())
}

func TestVestingOutstandingOverflow(t *testing.T) {
	a, b := validGrant(t), validGrant(t)
	a.Total, a.Released = shared.NewAmount(math.MaxUint64), shared.NewAmount(1)
	b.Total = shared.NewAmount(1)
	sum, err := types.VestingOutstanding([]types.VestingGrant{a, b})
	require.NoError(t, err)
	require.Equal(t, uint64(math.MaxUint64), sum)
	b.Total = shared.NewAmount(2)
	_, err = types.VestingOutstanding([]types.VestingGrant{a, b})
	require.ErrorContains(t, err, "exceeds uint64")
}

func TestNextReleaseMonthEnds(t *testing.T) {
	terms := types.VestingTerms{Total: 100, StartUnix: unix(t, "2027-08-31T17:30:00Z"), CliffMonths: 5, LinearMonths: 3}
	for _, tc := range []struct{ now, want string }{
		{"2026-01-01T00:00:00Z", "2028-02-29T17:30:00Z"}, // before the start; leap year
		{"2028-01-31T17:30:00Z", "2028-02-29T17:30:00Z"}, // the end of the cliff
		{"2028-02-29T17:29:59Z", "2028-02-29T17:30:00Z"},
		{"2028-02-29T17:30:00Z", "2028-03-31T17:30:00Z"},
		{"2028-03-31T17:30:00Z", "2028-04-30T17:30:00Z"},
	} {
		require.Equal(t, unix(t, tc.want), terms.NextReleaseUnix(unix(t, tc.now)), tc.now)
	}
	require.Zero(t, terms.NextReleaseUnix(unix(t, "2028-04-30T17:30:00Z")))
}

// The announced time is exactly the second the vested amount steps up.
func TestNextReleaseMatchesVestedAmount(t *testing.T) {
	random := rand.New(rand.NewSource(4))
	for i := 0; i < 300; i++ {
		terms := types.VestingTerms{
			Total: 1_000_000, StartUnix: random.Int63n(4_000_000_000),
			CliffMonths: uint32(random.Intn(15)), LinearMonths: 1 + uint32(random.Intn(40)),
		}
		now, steps := terms.StartUnix, uint32(0)
		for next := terms.NextReleaseUnix(now); next != 0; next = terms.NextReleaseUnix(now) {
			require.Greater(t, next, now)
			before, err := terms.VestedAmount(next - 1)
			require.NoError(t, err)
			current, err := terms.VestedAmount(now)
			require.NoError(t, err)
			require.Equal(t, current, before, "nothing vests between two releases")
			after, err := terms.VestedAmount(next)
			require.NoError(t, err)
			require.Greater(t, after, before)
			now, steps = next, steps+1
		}
		require.Equal(t, terms.LinearMonths, steps)
		vested, err := terms.VestedAmount(now)
		require.NoError(t, err)
		require.Equal(t, terms.Total, vested)
	}
}

func TestBeneficiaryChangeWindowBounds(t *testing.T) {
	const day = uint64(86_400)
	for _, tc := range []struct {
		delay, expiry uint64
		ok            bool
	}{
		{types.PresetBeneficiaryChangeDelay, types.PresetBeneficiaryChangeExpiry, true},
		{day, 8 * day, true},
		{day - 1, 30 * day, false},
		{0, 0, false},
		{7 * day, 14*day - 1, false},
		{358 * day, 365 * day, true},
		{7 * day, 365*day + 1, false},
		{math.MaxUint64, 30 * day, false},
	} {
		require.Equal(t, tc.ok, types.ValidateBeneficiaryChangeWindow(tc.delay, tc.expiry) == nil, "%d %d", tc.delay, tc.expiry)
	}
}
