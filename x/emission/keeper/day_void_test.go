package keeper

import (
	"context"
	"testing"

	"cosmossdk.io/collections"
	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/emission/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// A day that nobody can repair is given up: it pays nothing, its reserve goes back, and
// the days after it can expire. The fees its validators earned stay theirs.
func TestVoidDay(t *testing.T) {
	const bad = testGenesisDay + 1
	for name, undivided := range map[string]bool{"never settled": false, "not divided": true} {
		t.Run(name, func(t *testing.T) {
			key := collections.Join(bad, modelKey(testModel(1), 1))
			broken := true
			f := undividedLedger(t, key)
			if !undivided {
				f = setAsideLedger(t, &broken)
			}
			require.ErrorIs(t, f.k.VoidDay(f.last, testGenesisDay+2), types.ErrInvalidRequest, "a day that is fine")
			raw, err := collections.EncodeKeyWithPrefix(types.DayModelFlowsPrefix, f.k.DayModelFlows.KeyCodec(), key)
			require.NoError(t, err)
			f.last.KVStore(f.store).Set(raw, []byte{0xff})
			_, err = f.k.DayModelFlows.Get(f.last, key)
			require.Error(t, err)
			require.Equal(t, types.DayStatus_DAY_STATUS_SET_ASIDE, f.record(bad).Status)
			before, err := f.k.Bucket.Get(f.last)
			require.NoError(t, err)
			reserved := units(t, f.record(bad).SetAside.Reserved)
			require.NotZero(t, reserved)
			cash := map[string]string{}
			rows, err := f.k.validatorDayRows(f.last, bad)
			require.NoError(t, err)
			for _, row := range rows {
				cash[row.ValidatorAddress] = row.CashAmount.AtomicUnits
			}

			require.NoError(t, f.k.VoidDay(f.last, bad))
			f.checkBooks()
			record := f.record(bad)
			require.Equal(t, types.DayStatus_DAY_STATUS_PUBLISHED, record.Status)
			after, err := f.k.Bucket.Get(f.last)
			require.NoError(t, err)
			require.Equal(t, units(t, before.Water)+reserved, units(t, after.Water))
			require.Equal(t, reserved, units(t, record.SetAside.Returned))
			rows, err = f.k.validatorDayRows(f.last, bad)
			require.NoError(t, err)
			require.Len(t, rows, len(cash))
			for _, row := range rows {
				require.Equal(t, cash[row.ValidatorAddress], row.CashAmount.AtomicUnits)
				require.Zero(t, units(t, row.MintedAmount))
			}
			require.ErrorIs(t, f.k.VoidDay(f.last, bad), types.ErrInvalidRequest, "once")

			copied := newStore(t)
			importInto(t, f, copied)
			requireSameExport(t, f, copied)

			for day := testGenesisDay + 4; day <= testGenesisDay+12; day++ {
				f.setAsideDay(day)
			}
			require.Equal(t, types.DayStatus_DAY_STATUS_MATURED, f.record(bad).Status)
			require.Equal(t, uint32(5), f.claim(who(20), 30).DaysClaimed, "the days next to it, and none for it")
			for day := testGenesisDay + 13; day <= testGenesisDay+110; day++ {
				f.block(day)
			}
			f.checkBooks()
			expired, err := f.k.sweepState(f.last, expirySweep)
			require.NoError(t, err)
			require.Greater(t, expired.Day, bad+1, "the days after it expire")
			models, err := dayKeys(f.last, f.k.DayModelFlows, collections.NewPrefixedPairRange[uint64, ModelKey](bad))
			require.NoError(t, err)
			require.Empty(t, models)
		})
	}
}

// undividedLedger is setAsideLedger with a second day whose amounts are out, but whose
// pools cannot be added up over the payees.
func undividedLedger(t *testing.T, model collections.Pair[uint64, ModelKey]) *ledgerFixture {
	f := newLedger(t)
	f.addValidator(100, 1_000, 500, 500).shares[who(150).String()] = "500"
	f.setAsideDay(testGenesisDay)
	f.setAsideDay(testGenesisDay + 1)
	f.block(testGenesisDay + 2)
	damaged, err := f.k.DayModelFlows.Get(f.last, model)
	require.NoError(t, err)
	damaged.GpuTotalWeight = 1
	require.NoError(t, f.k.DayModelFlows.Set(f.last, model, damaged))
	require.NoError(t, f.k.RemainderCursor.Set(f.last, types.DayPayeeWeight{Day: model.K1()}))
	f.setAsideDay(testGenesisDay + 2)
	f.setAsideDay(testGenesisDay + 3)
	require.NotZero(t, f.record(model.K1()).ClosedHeight)
	return f
}

// A day can fail twice: it is set aside before its amounts are computed, a later attempt
// computes them and returns what they do not need, and then they cannot be added up over
// the payees. Giving it up returns the rest of the reserve, not all of it again.
func TestVoidDayWhoseReserveWentBackInPart(t *testing.T) {
	const bad = testGenesisDay + 1
	for name, room := range map[string]uint64{"room": 1 << 62, "no room": 0, "a little room": 5} {
		t.Run(name, func(t *testing.T) {
			broken := true
			f := setAsideLedger(t, &broken)
			water := func() uint64 {
				bucket, err := f.k.Bucket.Get(f.last)
				require.NoError(t, err)
				return units(t, bucket.Water)
			}
			reserved := units(t, f.record(bad).SetAside.Reserved)
			overflow := units(t, f.record(bad).Overflow)
			start := water()

			// The amounts are computed, but do not add up over the payees.
			broken = false
			key := collections.Join(bad, modelKey(testModel(1), 1))
			model, err := f.k.DayModelFlows.Get(f.last, key)
			require.NoError(t, err)
			model.GatewayTotalWeight = 1
			require.NoError(t, f.k.DayModelFlows.Set(f.last, key, model))
			f.retryNow(testGenesisDay + 3)
			record := f.record(bad)
			require.NotZero(t, record.ClosedHeight)
			require.Equal(t, types.DayStatus_DAY_STATUS_SET_ASIDE, record.Status)
			first := water() - start
			kept := units(t, record.Pay) + units(t, record.ValidatorTopUp)
			require.NotZero(t, first)
			require.NotZero(t, kept)
			require.Equal(t, reserved, first+kept)

			// Their sum over the payees goes on failing.
			for range 2 * closeAttempts {
				f.block(testGenesisDay + 3)
			}
			record = f.record(bad)
			require.Equal(t, types.DayStatus_DAY_STATUS_SET_ASIDE, record.Status)
			require.NotZero(t, record.ClosedHeight)

			// An order was revoked meanwhile, and the row of the validator broke.
			payee := who(20).String()
			revoked := collections.Join3(bad, payee, uint32(types.RewardRole_REWARD_ROLE_INFERENCE))
			require.NoError(t, f.k.RewardBalances.Set(f.last, revoked, types.RewardBalance{
				Day: bad, PayeeAddress: payee, Role: types.RewardRole_REWARD_ROLE_INFERENCE, Amount: zeroAmount, ExpiredAmount: zeroAmount,
				ConvertedAmount: zeroAmount, CompoundedAmount: zeroAmount, ClaimedAmount: zeroAmount,
			}))
			rows, err := f.k.validatorDayRows(f.last, bad)
			require.NoError(t, err)
			require.Len(t, rows, 1)
			require.NotZero(t, units(t, rows[0].MintedAmount))
			rows[0].TotalShares = "broken"
			require.NoError(t, f.k.ValidatorDayRewards.Set(f.last, collections.Join(bad, rows[0].ValidatorAddress), rows[0]))

			bucket, err := f.k.Bucket.Get(f.last)
			require.NoError(t, err)
			capacity := units(t, bucket.SupplySideStandard) * record.Params.DailyParams().BucketCapDays
			if room < capacity {
				bucket.Water = shared.NewAmount(capacity - room)
				require.NoError(t, f.k.Bucket.Set(f.last, bucket))
			}
			before, fits := water(), min(room, kept)

			require.NoError(t, f.k.VoidDay(f.last, bad))
			record = f.record(bad)
			require.Equal(t, fits, water()-before)
			require.Equal(t, first+fits, units(t, record.SetAside.Returned))
			require.Equal(t, overflow+kept-fits, units(t, record.Overflow))
			require.Equal(t, reserved, first+(water()-before)+units(t, record.Overflow)-overflow)
			rows, err = f.k.validatorDayRows(f.last, bad)
			require.NoError(t, err)
			require.Zero(t, units(t, rows[0].MintedAmount))
			require.Zero(t, units(t, rows[0].MintedEqualAmount))
			require.Zero(t, units(t, rows[0].DelegatorMinted))
			left, err := f.k.RewardBalances.Has(f.last, revoked)
			require.NoError(t, err)
			require.False(t, left)
		})
	}
}

// A day that was given up takes nothing of the limits of its record days, and leaves
// nothing of a step that was under way.
func TestVoidDayFreesTheLimitsOfItsRecordDays(t *testing.T) {
	broken := true
	f, bad := setAsideRecordLedger(t, &broken)
	first := bad - 1
	f.blocks(bad+1, 2*closeAttempts)
	require.Equal(t, types.DayStatus_DAY_STATUS_SET_ASIDE, f.record(bad).Status)
	// As a settlement leaves it whose sum over the payees fails.
	row := f.recordDayRow(bad, 20, first)
	row.CountedAmount, row.Reward = shared.NewAmount(15_000*to1), 3_000*to1
	require.NoError(t, f.k.RecordDayFlows.Set(f.last, recordDayRowKey(row), row))
	fee := collections.Join4(bad, modelKey(testModel(1), 1), who(20).String(), who(21).String())
	require.NoError(t, f.k.CheckFeeCursor.Set(f.last, fee))
	require.NoError(t, f.k.CapSummed.Set(f.last, collections.Join(bad, uint64(7))))

	require.NoError(t, f.k.VoidDay(f.last, bad))
	require.Empty(t, f.recordDayRows())
	for name, has := range map[string]func(context.Context) (bool, error){
		"fee":      func(ctx context.Context) (bool, error) { return f.k.DayCheckFees.Has(ctx, fee) },
		"fees":     f.k.CheckFeeCursor.Has,
		"the sums": f.k.CapSummed.Has,
	} {
		left, err := has(f.last)
		require.NoError(t, err)
		require.False(t, left, name)
	}

	f.sendRecorded(first, f.order(1, 10, 20, 9_000*to1))
	f.blocks(bad+2, 2)
	require.NotZero(t, f.record(bad+1).ClosedHeight)
	after := f.recordDayRow(bad+1, 20, first)
	require.Equal(t, 9_000*to1, units(t, after.CountedAmount))
	require.NotZero(t, after.Reward)
	f.checkBooks()
}
