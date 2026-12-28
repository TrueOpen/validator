package keeper

import (
	"fmt"
	"math/rand"
	"testing"

	storetypes "cosmossdk.io/store/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/emission/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

const validatorRole = types.RewardRole_REWARD_ROLE_VALIDATOR

func (f *ledgerFixture) debt(b byte) uint64 {
	f.t.Helper()
	debt, err := f.k.rewardDebt(f.last, who(b).String())
	require.NoError(f.t, err)
	return debt
}

func (f *ledgerFixture) forfeit(day uint64, b byte, role types.RewardRole) bool {
	f.t.Helper()
	found, err := f.k.ForfeitDayReward(f.last, day, who(b), role)
	require.NoError(f.t, err)
	return found
}

func newClawbackLedger(t *testing.T, from uint64) *ledgerFixture {
	f := newLedger(t)
	params := types.DefaultParams()
	params.MintedDayClawbackFromDay = from
	require.NoError(t, f.k.Params.Set(f.ctx, params))
	return f
}

// TestDaysBeforeTheRuleAreLeftAlone has the rule off, or starting a day later than the
// day in question. A forfeit is refused, a revoked order is owed as it was before the
// rule, and no row is written.
func TestDaysBeforeTheRuleAreLeftAlone(t *testing.T) {
	for name, from := range map[string]uint64{"off": 0, "from the next day": testGenesisDay + 1} {
		t.Run(name, func(t *testing.T) {
			f := newClawbackLedger(t, from)
			f.block(testGenesisDay)
			first, second := f.order(1, 10, 20, 100*to1), f.order(1, 10, 20, 300*to1)
			f.send(first)
			f.send(second)
			f.block(testGenesisDay + 1)
			f.send(f.order(1, 10, 20, 200*to1))
			require.NoError(t, f.k.RevokeOrderFlow(f.last, first, who(20)))
			f.run(testGenesisDay+2, testGenesisDay+8)
			earned, err := f.k.earnedReward(f.last, testGenesisDay, who(20).String(), inferenceRole)
			require.NoError(t, err)
			require.NotZero(t, units(t, f.claim(who(20), 1).Amount))
			_, err = f.k.ForfeitDayReward(f.last, testGenesisDay, who(20), inferenceRole)
			require.ErrorIs(t, err, types.ErrDayMatured)
			require.NoError(t, f.k.RevokeOrderFlow(f.last, second, who(20)))
			require.InDelta(t, earned.amount-earned.amount/4, f.debt(20), 1)
			gs, err := f.k.ExportGenesis(f.last)
			require.NoError(t, err)
			require.Empty(t, gs.DayClawbacks)

			before := f.debt(20)
			if _, err = f.k.ForfeitDayReward(f.last, testGenesisDay+1, who(20), inferenceRole); from == 0 {
				require.ErrorIs(t, err, types.ErrDayMatured)
				return
			}
			require.NoError(t, err)
			require.Greater(t, f.debt(20), before)
		})
	}
}

// TestForfeitedMintedDayIsOwedOnce takes a paid day back from the next rewards of
// its payee, and never more of it than it earned.
func TestForfeitedMintedDayIsOwedOnce(t *testing.T) {
	for name, claimFirst := range map[string]bool{"claimed": true, "not claimed": false} {
		t.Run(name, func(t *testing.T) {
			f := newClawbackLedger(t, testGenesisDay)
			f.block(testGenesisDay)
			part := f.order(1, 10, 20, 100*to1)
			f.send(part)
			f.send(f.order(1, 10, 20, 200*to1))
			f.send(f.order(1, 10, 21, 300*to1))
			f.block(testGenesisDay + 1)
			f.send(f.order(1, 10, 20, 600*to1))
			f.run(testGenesisDay+2, testGenesisDay+7)
			earned, err := f.k.earnedReward(f.last, testGenesisDay, who(20).String(), inferenceRole)
			require.NoError(t, err)
			require.NotZero(t, earned.amount)
			if claimFirst {
				require.Equal(t, earned.amount, units(t, f.claim(who(20), 1).Amount))
			}
			// One order first, then the whole day: together it is one day.
			require.NoError(t, f.k.RevokeOrderFlow(f.last, part, who(20)))
			require.Equal(t, earned.amount/3, f.debt(20))
			for range 3 {
				require.True(t, f.forfeit(testGenesisDay, 20, inferenceRole))
				require.Equal(t, earned.amount, f.debt(20))
				require.NoError(t, f.k.RevokeOrderFlow(f.last, part, who(20)))
			}
			require.Equal(t, earned.amount, f.debt(20))
			require.False(t, f.forfeit(testGenesisDay, 20, checkerRole), "it earned nothing as a Checker")
			require.Zero(t, f.debt(21))

			// A chain that starts from the exported state knows how much is owed.
			want := exported(t, f)
			gs, err := f.k.ExportGenesis(f.last)
			require.NoError(t, err)
			require.Len(t, gs.DayClawbacks, 1)
			require.NoError(t, gs.Validate())
			again := newStore(t)
			require.NoError(t, again.k.InitGenesis(again.ctx, *gs))
			again.last = again.ctx
			require.Equal(t, want, exported(t, again))
			require.True(t, again.forfeit(testGenesisDay, 20, inferenceRole))
			require.Equal(t, earned.amount, again.debt(20))

			f.block(testGenesisDay + 8)
			f.checkBooks()
			next, err := f.k.earnedReward(f.last, testGenesisDay+1, who(20).String(), inferenceRole)
			require.NoError(t, err)
			paid := next.amount
			if claimFirst {
				paid -= earned.amount
			}
			require.Equal(t, paid, units(t, f.claim(who(20), 9).Amount))
			require.Zero(t, f.debt(20))
			f.checkBooks()
		})
	}
}

// TestDebtCountsWhatWasRevokedBeforeTheMint revokes one order before the day is
// minted and forfeits the day after that.
func TestDebtCountsWhatWasRevokedBeforeTheMint(t *testing.T) {
	for name, claimFirst := range map[string]bool{"claimed": true, "not claimed": false} {
		t.Run(name, func(t *testing.T) {
			f := newClawbackLedger(t, testGenesisDay)
			f.block(testGenesisDay)
			part := f.order(1, 10, 20, 100*to1)
			f.send(part)
			f.send(f.order(1, 10, 20, 300*to1))
			f.block(testGenesisDay + 1)
			require.NoError(t, f.k.RevokeOrderFlow(f.last, part, who(20)))
			f.run(testGenesisDay+2, testGenesisDay+7)
			earned, err := f.k.earnedReward(f.last, testGenesisDay, who(20).String(), inferenceRole)
			require.NoError(t, err)
			paid := earned.amount - earned.amount/4
			if claimFirst {
				require.Equal(t, paid, units(t, f.claim(who(20), 1).Amount))
			}
			require.True(t, f.forfeit(testGenesisDay, 20, inferenceRole))
			require.Equal(t, paid, f.debt(20))
			if !claimFirst {
				claim := f.claim(who(20), 1)
				require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, claim.Status)
				require.Zero(t, units(t, claim.Amount))
				require.Zero(t, f.debt(20), "the reward of the day itself pays first")
			}
			f.checkBooks()
		})
	}
}

// TestDebtIsCollectedFromTheOtherRole has one address work as Worker and Checker.
func TestDebtIsCollectedFromTheOtherRole(t *testing.T) {
	f := newClawbackLedger(t, testGenesisDay)
	f.block(testGenesisDay)
	f.send(f.order(1, 10, 20, 100*to1))
	f.block(testGenesisDay + 1)
	f.send(f.order(1, 10, 21, 1_000*to1, types.CheckerFee{Checker: who(20), Amount: 50 * to1}))
	f.run(testGenesisDay+2, testGenesisDay+7)
	require.NotZero(t, units(t, f.claim(who(20), 1).Amount))
	require.True(t, f.forfeit(testGenesisDay, 20, inferenceRole))
	owed := f.debt(20)
	require.NotZero(t, owed)
	f.block(testGenesisDay + 8)
	asChecker, err := f.k.earnedReward(f.last, testGenesisDay+1, who(20).String(), checkerRole)
	require.NoError(t, err)
	taken := min(owed, asChecker.amount)
	require.NotZero(t, taken)
	got := f.claim(who(20), 9)
	require.Equal(t, asChecker.amount-taken, sum(t, got.Amount))
	require.Equal(t, owed-taken, f.debt(20))
	f.checkBooks()
}

// TestMintedValidatorDayLeavesTheDelegators owes the validator's own part only,
// whatever forfeit_delegator_rewards says.
func TestMintedValidatorDayLeavesTheDelegators(t *testing.T) {
	for _, withDelegators := range []bool{false, true} {
		t.Run(fmt.Sprint(withDelegators), func(t *testing.T) {
			f := newClawbackLedger(t, testGenesisDay)
			params, err := f.k.Params.Get(f.ctx)
			require.NoError(t, err)
			params.ForfeitDelegatorRewards = withDelegators
			require.NoError(t, f.k.Params.Set(f.ctx, params))
			info := f.addValidator(101, 1_000, 3_000, 500)
			info.shares[who(150).String()] = "3000"
			f.run(testGenesisDay, testGenesisDay+7)
			row := f.validatorRow(testGenesisDay, 101)
			require.True(t, f.forfeit(testGenesisDay, 101, validatorRole))
			require.Equal(t, units(t, row.MintedAmount)-units(t, row.DelegatorMinted), f.debt(101))
			require.Zero(t, f.debt(150))
			require.Equal(t, units(t, row.DelegatorMinted), units(t, f.claim(who(150), 1).Amount))
			f.checkBooks()
		})
	}
}

// TestDebtOfADayNeverExceedsTheDay mixes revocations and forfeits at random
// moments; what is taken in total is at most what the day earned.
func TestDebtOfADayNeverExceedsTheDay(t *testing.T) {
	for seed := range int64(200) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			r := rand.New(rand.NewSource(seed))
			f := newClawbackLedger(t, testGenesisDay)
			f.block(testGenesisDay)
			var orders []types.OrderFlow
			for range 2 + r.Intn(6) {
				order := f.order(byte(1+r.Intn(2)), 10, 20, uint64(1+r.Intn(500))*to1)
				f.send(order)
				orders = append(orders, order)
			}
			f.block(testGenesisDay + 1)
			earned, err := f.k.earnedReward(f.last, testGenesisDay, who(20).String(), inferenceRole)
			require.NoError(t, err)
			split := r.Intn(len(orders))
			for _, order := range orders[:split] {
				require.NoError(t, f.k.RevokeOrderFlow(f.last, order, who(20)))
			}
			f.run(testGenesisDay+2, testGenesisDay+7)
			paid := uint64(0)
			if r.Intn(2) == 0 {
				paid = units(t, f.claim(who(20), 1).Amount)
			}
			forfeitAt := r.Intn(len(orders) + 1)
			for i, order := range orders[split:] {
				if split+i == forfeitAt {
					f.forfeit(testGenesisDay, 20, inferenceRole)
				}
				require.NoError(t, f.k.RevokeOrderFlow(f.last, order, who(20)))
			}
			row, err := f.k.dayClawback(f.last, testGenesisDay, who(20).String(), inferenceRole)
			require.NoError(t, err)
			require.NoError(t, row.Validate())
			require.LessOrEqual(t, f.debt(20)+units(t, row.RevokedBeforeMint), earned.amount)
			if paid != 0 {
				require.LessOrEqual(t, f.debt(20), paid)
			}
			f.checkBooks()
		})
	}
}

// A day that something was taken back of keeps its limit when the rule is moved past it
// or taken away.
func TestDayKeepsItsLimitWithoutTheRule(t *testing.T) {
	for name, from := range map[string]uint64{"off": 0, "moved": testGenesisDay + 20} {
		t.Run(name, func(t *testing.T) {
			f := newClawbackLedger(t, testGenesisDay)
			f.block(testGenesisDay)
			first, second := f.order(1, 10, 20, 100*to1), f.order(1, 10, 20, 300*to1)
			f.send(first)
			f.send(second)
			f.run(testGenesisDay+1, testGenesisDay+8)
			earned, err := f.k.earnedReward(f.last, testGenesisDay, who(20).String(), inferenceRole)
			require.NoError(t, err)
			require.NotZero(t, earned.amount)
			require.True(t, f.forfeit(testGenesisDay, 20, inferenceRole))
			require.Equal(t, earned.amount, f.debt(20))

			params, err := f.k.Params.Get(f.last)
			require.NoError(t, err)
			params.MintedDayClawbackFromDay = from
			require.NoError(t, f.k.Params.Set(f.last, params))
			for _, order := range []types.OrderFlow{first, second} {
				require.NoError(t, f.k.RevokeOrderFlow(f.last, order, who(20)))
			}
			require.Equal(t, earned.amount, f.debt(20))
		})
	}
}

func TestDayClawbacksGenesisIsChecked(t *testing.T) {
	row := func(change func(*types.DayClawback)) types.DayClawback {
		out := types.DayClawback{
			Day: testGenesisDay, PayeeAddress: who(20).String(), Role: inferenceRole,
			Earned: shared.NewAmount(10), RevokedBeforeMint: shared.NewAmount(4), Owed: shared.NewAmount(6),
		}
		change(&out)
		return out
	}
	require.NoError(t, row(func(*types.DayClawback) {}).Validate())
	for want, change := range map[string]func(*types.DayClawback){
		"more is taken back": func(r *types.DayClawback) { r.Owed = shared.NewAmount(7) },
		"holds no reward":    func(r *types.DayClawback) { r.Role = types.RewardRole_REWARD_ROLE_UNSPECIFIED },
		"payee_address":      func(r *types.DayClawback) { r.PayeeAddress = "x" },
	} {
		require.ErrorContains(t, row(change).Validate(), want)
	}
	f := newStore(t)
	gs := ledgerGenesis()
	gs.DayClawbacks = []types.DayClawback{row(func(*types.DayClawback) {}), row(func(*types.DayClawback) {})}
	require.Error(t, f.k.InitGenesis(f.ctx, *gs), "one row for a payee, a role and a day")
}

// TestClawbackRuleIsReadWithoutGas keeps the cost of a claim what it was before there
// was a rule to look up.
func TestClawbackRuleIsReadWithoutGas(t *testing.T) {
	f := newClawbackLedger(t, 0)
	f.block(testGenesisDay)
	meter := storetypes.NewGasMeter(1_000_000)
	clawed, err := f.k.clawsBack(sdk.UnwrapSDKContext(f.last).WithGasMeter(meter), testGenesisDay)
	require.NoError(t, err)
	require.False(t, clawed)
	require.Zero(t, meter.GasConsumed())
}
