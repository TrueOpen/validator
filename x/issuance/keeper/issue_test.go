package keeper

import (
	"math"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/issuance/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

func TestAMintIsRecordedAndCounted(t *testing.T) {
	f := newFixture(t)
	f.at(3 * day)
	require.NoError(t, f.k.MintFor(f.ctx, 42, f.alice, 100, "IN-1"))
	require.Equal(t, uint64(100), f.balance(f.alice))
	mint, err := f.k.Mints.Get(f.ctx, 1)
	require.NoError(t, err)
	require.Equal(t, types.MintRecord{
		Sequence: 1, DepositReference: "IN-1", RecipientAddress: f.alice, Amount: shared.NewAmount(100),
		ProposalId: 42, Height: 11, Time: (startDay + 3) * day,
	}, mint)
	zero := shared.NewAmount(0)
	require.Equal(t, types.IssuanceTotals{OpeningSupply: zero, Minted: shared.NewAmount(100), MintCount: 1, Reminted: zero, Burned: zero}, f.totals())
	require.Equal(t, 1, f.events("EventMinted"))
}

func TestOneDepositIsMintedOnce(t *testing.T) {
	f := newFixture(t)
	f.mustMint(f.alice, 10, "IN-1")
	require.ErrorIs(t, f.mint(f.alice, 10, "IN-1"), types.ErrDepositMinted)
	require.ErrorIs(t, f.mint(f.bob, 11, "IN-1"), types.ErrDepositMinted, "whatever the rest says")
	f.at(400 * day)
	require.ErrorIs(t, f.mint(f.alice, 10, "IN-1"), types.ErrDepositMinted, "at any time")
	require.NoError(t, f.mint(f.alice, 10, "IN-2"))
	require.Equal(t, uint64(20), f.balance(f.alice))
}

func TestAMintThatIsRefused(t *testing.T) {
	f := newFixture(t)
	f.host.blocked = f.bob
	for name, tc := range map[string]struct {
		to, reference string
		amount        uint64
		want          error
	}{
		"nothing":                  {f.alice, "IN-1", 0, types.ErrInvalidMint},
		"above the limit":          {f.alice, "IN-1", mintLimit + 1, types.ErrMintLimit},
		"the largest number":       {f.alice, "IN-1", math.MaxUint64, types.ErrMintLimit},
		"no reference":             {f.alice, "", 1, types.ErrInvalidMint},
		"lower case":               {f.alice, "in-1", 1, types.ErrInvalidMint},
		"no address":               {"", "IN-1", 1, types.ErrInvalidMint},
		"an address in upper case": {strings.ToUpper(f.alice), "IN-1", 1, types.ErrInvalidMint},
		"an account of a module":   {f.bob, "IN-1", 1, types.ErrRecipient},
	} {
		require.ErrorIs(t, f.k.CheckMint(f.ctx, tc.to, tc.amount, tc.reference), tc.want, name)
		require.ErrorIs(t, f.mint(tc.to, tc.amount, tc.reference), tc.want, name)
	}
	require.Zero(t, f.totals().MintCount)
	require.NoError(t, f.mint(f.alice, mintLimit, "IN-1"), "the limit itself")
}

// TestAMintToTheTreasuryIsEnteredInItsBooks mints to the one module account that has
// books. The rules of every other mint hold.
func TestAMintToTheTreasuryIsEnteredInItsBooks(t *testing.T) {
	f := newFixture(t)
	require.NoError(t, f.mint(treasury.String(), mintLimit, "IN-1"))
	require.Equal(t, mintLimit, f.balance(treasury.String()))
	require.Equal(t, mintLimit, f.host.credited)
	require.Equal(t, shared.NewAmount(mintLimit), f.totals().Minted)
	require.ErrorIs(t, f.mint(treasury.String(), 1, "IN-1"), types.ErrDepositMinted)
	require.ErrorIs(t, f.mint(treasury.String(), mintLimit+1, "IN-2"), types.ErrMintLimit)
	f.mustMint(f.alice, mintLimit, "IN-2")
	require.ErrorIs(t, f.mint(treasury.String(), dailyLimit-2*mintLimit+1, "IN-3"), types.ErrDailyLimit)
	require.Equal(t, mintLimit, f.host.credited, "only what went to the treasury")
	_, err := f.k.PauseFor(f.ctx, f.bob, "a payment is in doubt")
	require.NoError(t, err)
	require.ErrorIs(t, f.mint(treasury.String(), 1, "IN-3"), types.ErrPaused)
}

func TestWithoutLimitsNothingIsMinted(t *testing.T) {
	f := emptyFixture(t)
	require.NoError(t, f.k.InitGenesis(f.ctx, *types.DefaultGenesis()))
	require.ErrorIs(t, f.mint(f.alice, 1, "IN-1"), types.ErrMintLimit)
}

func TestTheLimitOfTheDay(t *testing.T) {
	f := newFixture(t)
	params := testParams()
	params.MintLimit = shared.NewAmount(math.MaxUint64)
	require.NoError(t, f.k.SetParamsFor(f.ctx, 1, 1, params))
	left := func(amount uint64) {
		t.Helper()
		require.NoError(t, f.k.CheckMint(f.ctx, f.alice, amount, "IN-9"))
		require.ErrorIs(t, f.k.CheckMint(f.ctx, f.alice, amount+1, "IN-9"), types.ErrDailyLimit)
		require.ErrorIs(t, f.mint(f.alice, amount+1, "IN-9"), types.ErrDailyLimit, "also when it runs")
		require.ErrorIs(t, f.mint(f.alice, math.MaxUint64, "IN-9"), types.ErrDailyLimit, "no overflow")
	}
	left(dailyLimit)
	f.at(day - 1)
	f.mustMint(f.alice, 100, "IN-1")
	left(150)

	sequence := f.mustBurn(f.alice, 90, out(1))
	_, _, err := f.k.RemintFor(f.ctx, 2, sequence)
	require.NoError(t, err)
	left(60) // A remint counts and a burn gives nothing back.

	// A remint that waited runs whatever was used, and counts for its day.
	_, _, err = f.k.RemintFor(f.ctx, 3, f.mustBurn(f.alice, 90, out(2)))
	require.NoError(t, err)
	require.ErrorIs(t, f.mint(f.alice, 1, "IN-9"), types.ErrDailyLimit)
	f.at(day)
	left(dailyLimit) // A new UTC day.
}

func TestTheAmountOfABurnThatFailedIsMintedOnce(t *testing.T) {
	f := newFixture(t)
	f.mustMint(f.alice, 100, "IN-1")
	f.mustMint(f.alice, 100, "IN-2")
	sequence := f.mustBurn(f.alice, 150, out(1))
	require.Greater(t, uint64(150), mintLimit)

	recipient, amount, err := f.k.RemintFor(f.ctx, 7, sequence)
	require.NoError(t, err, "the limit of one mint does not apply")
	require.Equal(t, f.alice, recipient)
	require.Equal(t, uint64(150), amount)
	require.Equal(t, uint64(200), f.balance(f.alice))
	burn, err := f.k.Burns.Get(f.ctx, sequence)
	require.NoError(t, err)
	require.Equal(t, uint64(7), burn.Remint.ProposalId)
	require.Equal(t, shared.NewAmount(150), f.totals().Reminted)
	require.Equal(t, shared.NewAmount(200), f.totals().Minted, "counted apart")
	require.Equal(t, 1, f.events("EventReminted"))

	_, _, err = f.k.RemintFor(f.ctx, 8, sequence)
	require.ErrorIs(t, err, types.ErrBurnReminted)
	for _, unknown := range []uint64{0, sequence + 1} {
		_, _, err = f.k.RemintFor(f.ctx, 8, unknown)
		require.ErrorIs(t, err, types.ErrNotFound)
	}
	require.Equal(t, uint64(200), f.balance(f.alice))
}

func TestAPauseStopsMintsAndNotBurns(t *testing.T) {
	f := newFixture(t)
	f.mustMint(f.alice, 100, "IN-1")
	sequence := f.mustBurn(f.alice, 10, out(1))
	require.ErrorIs(t, f.k.ResumeFor(f.ctx, 1, "nothing to do"), types.ErrNotPaused)

	changed, err := f.k.PauseFor(f.ctx, f.bob, "a key is lost")
	require.NoError(t, err)
	require.True(t, changed)
	changed, err = f.k.PauseFor(f.ctx, f.alice, "again")
	require.NoError(t, err)
	require.False(t, changed)
	pause, err := f.k.Pause.Get(f.ctx)
	require.NoError(t, err)
	require.Equal(t, f.bob, pause.PausedByAddress, "the first one stays")
	require.Equal(t, 1, f.events("EventIssuancePaused"))

	require.ErrorIs(t, f.mint(f.alice, 1, "IN-2"), types.ErrPaused)
	_, _, err = f.k.RemintFor(f.ctx, 1, sequence)
	require.ErrorIs(t, err, types.ErrPaused)
	f.mustBurn(f.alice, 10, out(2))

	require.NoError(t, f.k.ResumeFor(f.ctx, 9, "a new key"))
	require.Equal(t, 1, f.events("EventIssuanceResumed"))
	require.NoError(t, f.mint(f.alice, 1, "IN-2"), "the pause used up no reference")
	_, _, err = f.k.RemintFor(f.ctx, 1, sequence)
	require.NoError(t, err)
}

func TestWithABridgeNothingIsMintedOrBurned(t *testing.T) {
	f := newFixture(t)
	f.mustMint(f.alice, 100, "IN-1")
	sequence := f.mustBurn(f.alice, 10, out(1))
	f.host.bridged = true
	require.ErrorIs(t, f.mint(f.alice, 1, "IN-2"), types.ErrBridge)
	_, _, err := f.k.RemintFor(f.ctx, 1, sequence)
	require.ErrorIs(t, err, types.ErrBridge)
	_, err = f.burn(f.alice, 10, out(2))
	require.ErrorIs(t, err, types.ErrBridge)
	f.host.write(f.ctx, supplyKey, 7)
	require.NoError(t, f.k.CheckSupply(f.ctx), "the bridge changes the supply")
}

func TestTheLimitsAreReplacedByVersion(t *testing.T) {
	f := newFixture(t)
	next := testParams()
	next.MintLimit = shared.NewAmount(1)
	require.ErrorIs(t, f.k.SetParamsFor(f.ctx, 3, 2, next), types.ErrParamsVersion)
	require.NoError(t, f.k.SetParamsFor(f.ctx, 3, 1, next))
	require.ErrorIs(t, f.k.SetParamsFor(f.ctx, 4, 1, testParams()), types.ErrParamsVersion, "written before the change")
	require.ErrorIs(t, f.mint(f.alice, 2, "IN-1"), types.ErrMintLimit)
	response, err := f.query.Params(f.ctx, nil)
	require.NoError(t, err)
	require.Equal(t, next, response.Params)
	require.Equal(t, uint64(2), response.Meta.ParamsVersion)
	require.Equal(t, 1, f.events("EventIssuanceParamsUpdated"))
	next.DailyMintLimit.AtomicUnits = "01"
	require.ErrorIs(t, f.k.SetParamsFor(f.ctx, 5, 2, next), types.ErrInvalidParams)
}

func TestTotalsDoNotOverflow(t *testing.T) {
	f := newFixture(t)
	f.mustMint(f.alice, 10, "IN-1")
	totals := f.totals()
	totals.Minted = shared.NewAmount(math.MaxUint64 - 5)
	require.NoError(t, f.k.Totals.Set(f.ctx, totals))
	require.ErrorIs(t, f.mint(f.alice, 6, "IN-2"), types.ErrOverflow)
}

func TestTheSupplyMustBeWhatTheRecordsSay(t *testing.T) {
	f := newFixture(t)
	f.mustMint(f.alice, 100, "IN-1")
	require.NoError(t, f.k.CheckSupply(f.ctx))
	for _, supply := range []uint64{99, 101} {
		ctx, _ := f.ctx.CacheContext()
		f.host.write(ctx, supplyKey, supply)
		require.ErrorIs(t, f.k.CheckSupply(ctx), types.ErrSupply)
		require.ErrorIs(t, f.k.MintFor(ctx, 1, f.alice, 1, "IN-2"), types.ErrSupply, "found in the block that does it")
		_, err := NewMsgServerImpl(f.k).Burn(ctx, &types.MsgBurn{BurnerAddress: f.alice, Amount: shared.NewAmount(10), WithdrawalReference: out(1)})
		require.ErrorIs(t, err, types.ErrSupply)
		status, err := f.query.Status(ctx, nil)
		require.NoError(t, err)
		require.False(t, status.Balanced)
	}
}

func TestADepositIsMintedOnceHoweverItIsSpelled(t *testing.T) {
	f := newFixture(t)
	f.mustMint(f.alice, 1, "INV-1001")
	for _, reference := range []string{"INV-1001", "INV.1001", "INV_1001", "INV1001", "-INV--1001."} {
		require.ErrorIs(t, f.mint(f.alice, 1, reference), types.ErrDepositMinted, reference)
		found, err := f.query.Mint(f.ctx, &types.QueryMintRequest{DepositReference: reference})
		require.NoError(t, err)
		require.Equal(t, "INV-1001", found.Mint.DepositReference)
	}
	require.NoError(t, f.mint(f.alice, 1, "INV-1002"))
	gs, err := f.k.ExportGenesis(f.ctx)
	require.NoError(t, err)
	gs.Mints[1].DepositReference = "INV.1001"
	require.ErrorContains(t, gs.Validate(), "is there twice")
}
