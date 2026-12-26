package keeper

import (
	"bytes"
	"math"
	"testing"

	"github.com/stretchr/testify/require"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/stakebook/types"
)

// quotaFixture has one channel with a daily quota of 100 and two payers.
func quotaFixture(t *testing.T) (f *fixture, owner, first, second string) {
	f = newFixture(t)
	owner, first, second = f.account(1, 10_000), f.account(2, 0), f.account(3, 0)
	_, err := f.deposit(owner, "", 1_514)
	require.NoError(t, err)
	require.Equal(t, testDay, f.bind(owner, first))
	require.Equal(t, testDay, f.bind(owner, second))
	return f, owner, first, second
}

func TestOrdersOfOneBlockShareTheQuota(t *testing.T) {
	f, owner, first, second := quotaFixture(t)
	total := uint64(0)
	for _, order := range []struct {
		payer          string
		amount, expect uint64
	}{{first, 40, 40}, {second, 40, 40}, {first, 40, 20}, {second, 40, 0}, {first, math.MaxUint64, 0}} {
		got, reserved := f.reserve(order.payer, testDay, order.amount)
		require.Equal(t, owner, got, "the channel is named even when nothing is left")
		require.Equal(t, order.expect, reserved)
		total += reserved
	}
	require.Equal(t, uint64(100), total)
	slot := f.slot(owner)
	require.Equal(t, shared.NewAmount(100), slot.Reserved)
	require.Equal(t, shared.NewAmount(0), slot.Remaining)
	require.Equal(t, (testDay+1)*secondsPerDay, slot.NextResetTime)

	got, reserved := f.reserve(f.account(9, 0), testDay, 10)
	require.Empty(t, got)
	require.Zero(t, reserved, "only bound payers use the quota")
}

func TestSettlingLessReturnsTheRestOnTheSameDay(t *testing.T) {
	f, owner, first, second := quotaFixture(t)
	_, reserved := f.reserve(first, testDay, 100)
	require.Equal(t, uint64(100), reserved)
	require.NoError(t, f.k.SettleQuota(f.ctx, owner, testDay, 100, 30))
	used, held, highest := f.usage(owner, testDay)
	require.Equal(t, []uint64{30, 0, 100}, []uint64{used, held, highest})
	_, reserved = f.reserve(second, testDay, 100)
	require.Equal(t, uint64(70), reserved)
	require.NoError(t, f.k.ReleaseQuota(f.ctx, owner, testDay, 70))
	_, reserved = f.reserve(second, testDay, 100)
	require.Equal(t, uint64(70), reserved)
}

func TestReturnsNeverReachALaterDay(t *testing.T) {
	f, owner, first, _ := quotaFixture(t)
	_, reserved := f.reserve(first, testDay, 90)
	require.Equal(t, uint64(90), reserved)
	f.at(testDay+1, 0)
	_, reserved = f.reserve(first, testDay+1, 60)
	require.Equal(t, uint64(60), reserved, "a new day has its own quota and nothing carried over")
	require.NoError(t, f.k.SettleQuota(f.ctx, owner, testDay, 90, 10))
	used, held, _ := f.usage(owner, testDay)
	require.Equal(t, []uint64{10, 0}, []uint64{used, held})
	_, reserved = f.reserve(first, testDay+1, 100)
	require.Equal(t, uint64(40), reserved, "the 80 returned belong to the day before")

	// An order that settles after its day was dropped changes nothing and is no
	// error, whether or not the day was pruned yet.
	f.at(testDay+2, 0)
	require.NoError(t, f.k.ReleaseQuota(f.ctx, owner, testDay+1, 40))
	f.at(testDay+3, 0)
	f.endBlock()
	before := f.store()
	require.NoError(t, f.k.SettleQuota(f.ctx, owner, testDay+1, 60, 60))
	require.Equal(t, before, f.store())
}

func TestStakeChangesDoNotResetTheDay(t *testing.T) {
	f, owner, first, _ := quotaFixture(t)
	_, reserved := f.reserve(first, testDay, 100)
	require.NoError(t, f.k.SettleQuota(f.ctx, owner, testDay, reserved, 80))
	entry, err := f.unbond(owner, 1_514)
	require.NoError(t, err)
	_, reserved = f.reserve(first, testDay, 100)
	require.Zero(t, reserved, "an unbonding channel has no quota")

	f.at(testDay, 200)
	_, err = f.deposit(owner, "", 1_514)
	require.NoError(t, err)
	_, reserved = f.reserve(first, testDay, 100)
	require.Equal(t, uint64(20), reserved, "staking again does not clear what was used")
	require.Equal(t, entry.MatureTime, f.slot(owner).Stake.Unbonding[0].MatureTime, "nor does it touch the clock")

	_, err = f.deposit(owner, "", 1_500)
	require.NoError(t, err)
	_, reserved = f.reserve(first, testDay, 500)
	require.Equal(t, uint64(100), reserved, "more stake counts on the same day")
	used, held, highest := f.usage(owner, testDay)
	require.Equal(t, []uint64{80, 120, 200}, []uint64{used, held, highest})
}

func TestUnbondingBelowTheReservedAmount(t *testing.T) {
	f, owner, first, _ := quotaFixture(t)
	_, reserved := f.reserve(first, testDay, 90)
	require.Equal(t, uint64(90), reserved)
	_, err := f.unbond(owner, 764)
	require.NoError(t, err)
	slot := f.slot(owner)
	require.Equal(t, shared.NewAmount(50), slot.Quota)
	require.Equal(t, shared.NewAmount(0), slot.Remaining)
	_, more := f.reserve(first, testDay, 1)
	require.Zero(t, more)
	// The admitted order keeps what it reserved.
	require.NoError(t, f.k.SettleQuota(f.ctx, owner, testDay, 90, 45))
	_, more = f.reserve(first, testDay, 100)
	require.Equal(t, uint64(5), more)
}

func TestHighestQuotaSurvivesAnUnbondingBeforeTheFirstOrder(t *testing.T) {
	f, owner, _, _ := quotaFixture(t)
	f.at(testDay+1, 0)
	_, err := f.unbond(owner, 1_514)
	require.NoError(t, err)
	_, _, highest := f.usage(owner, testDay+1)
	require.Equal(t, uint64(100), highest)
}

func TestQuotaCallRefusals(t *testing.T) {
	f, owner, first, _ := quotaFixture(t)
	_, reserved := f.reserve(first, testDay, 50)
	require.Equal(t, uint64(50), reserved)
	before := f.store()
	for _, day := range []uint64{testDay - 1, testDay + 1} {
		_, _, err := f.k.ReserveQuota(f.ctx, first, day, 1)
		require.ErrorIs(t, err, types.ErrInvalidQuota)
	}
	require.ErrorIs(t, f.k.SettleQuota(f.ctx, owner, testDay, 50, 51), types.ErrInvalidQuota)
	require.ErrorIs(t, f.k.SettleQuota(f.ctx, owner, testDay, 51, 0), types.ErrInvalidQuota)
	require.ErrorIs(t, f.k.SettleQuota(f.ctx, owner, testDay-1, 1, 0), types.ErrInvalidQuota)
	require.ErrorIs(t, f.k.SettleQuota(f.ctx, owner, testDay+5, 1, 0), types.ErrInvalidQuota)
	require.NoError(t, f.k.SettleQuota(f.ctx, "", testDay, 0, 0), "an order without a channel")
	require.Equal(t, before, f.store())
	in, over, err := f.k.ChannelFeeRates(f.ctx)
	require.NoError(t, err)
	require.Equal(t, []uint32{600, 2_100}, []uint32{in, over})
}

func TestSettleOrderQuotaNamesTheOrder(t *testing.T) {
	f, owner, first, _ := quotaFixture(t)
	_, reserved := f.reserve(first, testDay, 50)
	taskID := bytes.Repeat([]byte{7}, 32)
	count := func() (n int) {
		for _, event := range f.ctx.EventManager().Events() {
			if event.Type == "stakebook.v1.EventChannelQuotaUsed" {
				n++
			}
		}
		return n
	}
	require.NoError(t, f.k.SettleOrderQuota(f.ctx, first, taskID, owner, testDay, reserved, 30))
	require.Equal(t, 1, count())
	_, reserved = f.reserve(first, testDay, 10)
	require.NoError(t, f.k.SettleOrderQuota(f.ctx, first, taskID, owner, testDay, reserved, 0))
	require.Equal(t, 1, count(), "an order that used nothing emits nothing")
	used, held, _ := f.usage(owner, testDay)
	require.Equal(t, []uint64{30, 0}, []uint64{used, held})
}

func TestUsagePruningIsBounded(t *testing.T) {
	f := newFixture(t)
	const rows = maxChannelPrunePerBlock + 5
	for i := 0; i < rows; i++ {
		require.NoError(t, f.k.storeUsage(f.ctx, dayUsage{channel: f.account(i, 0), day: testDay, highest: 1}))
	}
	left := func() int {
		exported, err := f.k.ExportGenesis(f.ctx)
		require.NoError(t, err)
		return len(exported.ChannelDayUsages)
	}
	f.at(testDay+1, secondsPerDay-1)
	f.endBlock()
	require.Equal(t, rows, left(), "the previous day is kept")
	f.at(testDay+2, 0)
	require.NoError(t, f.k.EndBlocker(f.ctx))
	require.Equal(t, 5, left())
	f.requireRoundTrip()
	f.endBlock()
	require.Zero(t, left())
}
