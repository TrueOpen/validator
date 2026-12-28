package keeper

import (
	"testing"

	"cosmossdk.io/collections"
	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/emission/types"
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
