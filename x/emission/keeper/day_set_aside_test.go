package keeper

import (
	"math/rand"
	"strconv"
	"testing"
	"time"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/emission/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// setAsideLedger runs the first days of a chain on which the second day cannot be
// settled while *broken is set. Every day has the same orders.
func setAsideLedger(t *testing.T, broken *bool) *ledgerFixture {
	f := newLedger(t)
	f.addValidator(100, 1_000, 500, 500).shares[who(150).String()] = "500"
	f.broken = func(day uint64) bool { return *broken && day == testGenesisDay+1 }
	for day := testGenesisDay; day < testGenesisDay+4; day++ {
		f.setAsideDay(day)
	}
	return f
}

func (f *ledgerFixture) setAsideDay(day uint64) {
	for i := 0; i < 2*closeAttempts; i++ {
		f.block(day)
		if i == 0 {
			f.send(f.order(1, 10, 20, 1_000*to1))
			f.send(f.order(2, 11, 21, 777*to1+13))
		}
	}
	f.checkBooks()
}

// retryNow moves on to the next height at which a set-aside day is tried again.
func (f *ledgerFixture) retryNow(day uint64) {
	height := f.ctx.BlockHeight()
	f.ctx = f.ctx.WithBlockHeight(height - height%setAsideRetryBlocks + setAsideRetryBlocks - 1)
	f.block(day)
}

// A row the model gate cannot read fails its own day only: the days after it are
// finished, settled and paid on time. Once the row is repaired the day follows, and
// its older sample does not replace the newer one.
func TestDayWithABrokenSampleDoesNotHoldBackLaterDays(t *testing.T) {
	const bad = testGenesisDay + 1
	k := newStore(t).k
	sample, err := collections.EncodeKeyWithPrefix(types.ModelGateSamplesPrefix, k.ModelGateSamples.KeyCodec(), collections.Join(bad, modelKey(testModel(1), 1)))
	require.NoError(t, err)
	seen, err := collections.EncodeKeyWithPrefix(types.ModelGateSeenPrefix, k.ModelGateSeen.KeyCodec(), bad)
	require.NoError(t, err)
	for name, row := range map[string][]byte{"sample": sample, "last second": seen} {
		t.Run(name, func(t *testing.T) { testBrokenModelGateRow(t, bad, row) })
	}
}

func testBrokenModelGateRow(t *testing.T, bad uint64, row []byte) {
	f := newLedger(t)
	f.addValidator(100, 1_000, 500, 500)
	f.gate = f.k.modelGate()
	key := modelKey(testModel(1), 1)
	var failed map[string]int
	block := func(day uint64) {
		// The gate runs before the ledger, as in BeginBlock.
		ctx := f.ctx.WithBlockTime(time.Unix(int64(day*secondsPerDay)+f.ctx.BlockHeight(), 0).UTC()).WithEventManager(sdk.NewEventManager())
		require.NoError(t, f.k.sampleModelGates(ctx))
		f.block(day)
		failed = map[string]int{}
		for _, event := range gateEvents(ctx, types.EventTypeModelGateFailed) {
			if event[types.AttributeKeyStep] == finishDays {
				failed[event[types.AttributeKeyDay]]++
			}
		}
	}
	read := func(day uint64) {
		for model := byte(1); model <= 3; model++ {
			reading := collections.Join(1_000*to1+day, uint32(3))
			require.NoError(t, f.k.ModelGateReadings.Set(f.last, collections.Join3(day, modelKey(testModel(model), 1), uint64(0)), reading))
		}
	}
	var good []byte
	for day := testGenesisDay; day < testGenesisDay+4; day++ {
		block(day)
		read(day)
		f.send(f.order(1, 10, 20, 1_000*to1))
		for i := 0; i < 2*closeAttempts; i++ {
			block(day)
		}
		if day == bad {
			store := f.last.KVStore(f.store)
			good = store.Get(row)
			require.NotEmpty(t, good)
			store.Set(row, []byte{0xff})
		} else if day > bad {
			require.Equal(t, map[string]int{strconv.FormatUint(bad, 10): 1}, failed)
		}
	}
	require.Equal(t, types.DayStatus_DAY_STATUS_SET_ASIDE, f.record(bad).Status)
	next := f.record(bad + 1)
	require.Equal(t, types.DayStatus_DAY_STATUS_PUBLISHED, next.Status, "%v", next)
	require.Zero(t, next.FailedAttempts)
	require.Equal(t, f.record(testGenesisDay).QualifiedFlow, next.QualifiedFlow)
	require.NotZero(t, units(t, next.QualifiedFlow))
	last, err := f.k.ModelGateLast.Get(f.last, key)
	require.NoError(t, err)
	require.Equal(t, bad+1, last.Day)

	f.last.KVStore(f.store).Set(row, good)
	block(testGenesisDay + 3)
	require.Empty(t, failed)
	f.retryNow(testGenesisDay + 3)
	late := f.record(bad)
	require.Equal(t, types.DayStatus_DAY_STATUS_PUBLISHED, late.Status, "%v", late)
	require.Equal(t, next.QualifiedFlow, late.QualifiedFlow)
	kept, err := f.k.ModelGateLast.Get(f.last, key)
	require.NoError(t, err)
	require.Equal(t, last, kept, "the sample of the later day stays")

	for day := testGenesisDay + 4; day <= testGenesisDay+10; day++ {
		block(day)
		read(day)
		f.setAsideDay(day)
	}
	require.Equal(t, types.DayStatus_DAY_STATUS_MATURED, f.record(bad+1).Status)
	require.Equal(t, types.DayStatus_DAY_STATUS_MATURED, f.record(bad).Status)
}

func TestFailedDayDoesNotHoldBackLaterDays(t *testing.T) {
	never, broken := false, true
	good, f := setAsideLedger(t, &never), setAsideLedger(t, &broken)
	const bad = testGenesisDay + 1

	record, bucket := f.record(bad), func(f *ledgerFixture) types.BucketState {
		bucket, err := f.k.Bucket.Get(f.last)
		require.NoError(t, err)
		return bucket
	}
	require.Equal(t, types.DayStatus_DAY_STATUS_SET_ASIDE, record.Status)
	require.Equal(t, uint32(closeAttempts), record.FailedAttempts)
	most, _, err := settle(good.record(bad), *record.SetAside.Bucket, 1<<63, true)
	require.NoError(t, err)
	require.Equal(t, most.Paid+most.ValidatorTopUp, units(t, record.SetAside.Reserved), "the most the day can pay")
	require.Equal(t, units(t, good.record(bad).WaterBefore), units(t, record.WaterBefore))
	require.Equal(t, testGenesisDay+2, bucket(f).Day, "the days after it are closed")
	require.Equal(t, bucket(good).Day, bucket(f).Day)
	require.Equal(t, bucket(good).SupplySideStandard, bucket(f).SupplySideStandard)
	unused := units(t, record.SetAside.Reserved) - sum(t, good.record(bad).Pay, good.record(bad).ValidatorTopUp)
	require.Equal(t, units(t, bucket(good).Water), units(t, bucket(f).Water)+unused)

	// The first day matures on time, and so does the one after the bad one.
	for day := testGenesisDay + 4; day <= testGenesisDay+9; day++ {
		good.setAsideDay(day)
		f.setAsideDay(day)
	}
	require.Equal(t, types.DayStatus_DAY_STATUS_MATURED, f.record(testGenesisDay).Status)
	require.Equal(t, types.DayStatus_DAY_STATUS_SET_ASIDE, f.record(bad).Status)
	require.Equal(t, types.DayStatus_DAY_STATUS_MATURED, f.record(testGenesisDay+2).Status)
	require.Equal(t, uint32(2), f.claim(who(20), 30).DaysClaimed)
	first := units(t, f.claim(who(150), 30).Amount)
	require.NotZero(t, first)
	cursor, err := f.k.RewardClaimCursors.Get(f.last, collections.Join(who(150).String(), who(100).String()))
	require.NoError(t, err)
	require.Equal(t, []uint64{bad}, cursor.SkippedMintedDays)
	require.Zero(t, units(t, f.claim(who(150), 30).Amount), "nothing twice")

	// It is tried again in vain, and nothing changes.
	f.retryNow(testGenesisDay + 9)
	require.Equal(t, uint32(closeAttempts+1), f.record(bad).FailedAttempts)
	require.Equal(t, types.DayStatus_DAY_STATUS_SET_ASIDE, f.record(bad).Status)

	// An export keeps everything the settlement needs.
	copied := newStore(t)
	importInto(t, f, copied)
	requireSameExport(t, f, copied)
	last, err := f.k.LastBlockTime.Get(f.last)
	require.NoError(t, err)
	require.NoError(t, copied.k.LastBlockTime.Set(copied.last, last))
	// An import sums the remainder of the last closed day again, and that goes first.
	copied.block(testGenesisDay + 9)

	for name, f := range map[string]*ledgerFixture{"the same chain": f, "an imported one": copied} {
		f.broken = nil
		before := units(t, bucket(f).Water)
		f.retryNow(testGenesisDay + 9)
		late, want := f.record(bad), good.record(bad)
		require.Equal(t, types.DayStatus_DAY_STATUS_PUBLISHED, late.Status, "%s: %v", name, late)
		for _, pair := range [][2]shared.Amount{
			{want.Pay, late.Pay}, {want.GpuAmount, late.GpuAmount}, {want.GatewayAmount, late.GatewayAmount}, {want.ValidatorAmount, late.ValidatorAmount},
			{want.ValidatorTopUp, late.ValidatorTopUp}, {want.TeamAmount, late.TeamAmount}, {want.QualifiedFlow, late.QualifiedFlow}, {want.ValidatorFloor, late.ValidatorFloor},
		} {
			require.Equal(t, pair[0], pair[1], name)
		}
		require.Equal(t, unused, units(t, late.SetAside.Returned))
		require.Equal(t, before+unused, units(t, bucket(f).Water), "the unused part is back")
		f.checkBooks()

		// Its rewards wait as long as others, from now on.
		for day := testGenesisDay + 10; day < testGenesisDay+16; day++ {
			f.setAsideDay(day)
			require.Equal(t, types.DayStatus_DAY_STATUS_PUBLISHED, f.record(bad).Status, "day %d", day)
		}
		f.setAsideDay(testGenesisDay + 16)
		require.Equal(t, types.DayStatus_DAY_STATUS_MATURED, f.record(bad).Status, name)
		vaulted, err := f.k.LateDays.Has(f.last, bad)
		require.NoError(t, err)
		require.False(t, vaulted, "the sweep of the day is over")
	}
	for day := testGenesisDay + 10; day <= testGenesisDay+16; day++ {
		good.setAsideDay(day)
	}
	for _, payee := range []sdk.AccAddress{who(10), who(11), who(20), who(21), who(100), who(150)} {
		var paid [3]uint64
		for i, f := range []*ledgerFixture{good, f, copied} {
			paid[i] = units(t, f.claim(payee, 30).Amount)
			f.checkBooks()
		}
		switch {
		case payee.Equals(who(20)):
			paid[0] -= 2 * paid[0] / 10
		case payee.Equals(who(150)):
			paid[0] -= first
		}
		// The rounding remainder of the day went to the vault, not to the day after.
		require.InDelta(t, paid[0], paid[1], 3, payee.String())
		require.Equal(t, paid[1], paid[2])
	}
	cursor, err = f.k.RewardClaimCursors.Get(f.last, collections.Join(who(150).String(), who(100).String()))
	require.NoError(t, err)
	require.Empty(t, cursor.SkippedMintedDays)
}

// The rewards of a day that was set aside do not expire before it is settled, and then
// they have as long as others to be claimed.
func TestADaySetAsideKeepsItsTimeToBeClaimed(t *testing.T) {
	f, broken := newLedger(t), true
	params, err := f.k.Params.Get(f.ctx)
	require.NoError(t, err)
	params.ClaimExpiryDays = 2
	require.NoError(t, f.k.Params.Set(f.ctx, params))
	f.addValidator(100, 1_000, 500, 500)
	const bad = testGenesisDay + 1
	f.broken = func(day uint64) bool { return broken && day == bad }
	expired := func() uint64 {
		state, err := f.k.sweepState(f.last, expirySweep)
		require.NoError(t, err)
		return state.Day
	}
	day := testGenesisDay
	for ; day < testGenesisDay+20; day++ {
		f.setAsideDay(day)
	}
	require.Equal(t, types.DayStatus_DAY_STATUS_SET_ASIDE, f.record(bad).Status)
	require.Equal(t, uint64(bad), expired(), "the sweep waits in front of it")

	broken = false
	f.retryNow(day - 1)
	for ; f.record(bad).Status != types.DayStatus_DAY_STATUS_MATURED; day++ {
		require.Less(t, day, testGenesisDay+40)
		f.setAsideDay(day)
	}
	require.Equal(t, uint64(bad), expired())
	require.NotZero(t, f.reward(bad, 20, inferenceRole))
	before := f.record(bad)
	f.setAsideDay(day)
	require.Equal(t, uint64(bad), expired(), "one more day to claim")
	require.Equal(t, before.Status, f.record(bad).Status)
	require.NotZero(t, units(t, f.claim(who(20), 30).Amount))
	f.setAsideDay(day + 1)
	f.setAsideDay(day + 2)
	require.Greater(t, expired(), uint64(bad))
}

// An order of a day that waits for its settlement can still be taken back.
func TestRevokeOnADaySetAside(t *testing.T) {
	broken := true
	f := setAsideLedger(t, &broken)
	const bad = testGenesisDay + 1
	flow := f.order(1, 10, 20, 1_000*to1)
	flow.Day = bad
	require.NoError(t, f.k.RevokeOrderFlow(f.last, flow, who(20)))
	broken = false
	f.retryNow(testGenesisDay + 3)
	require.Equal(t, uint64(777*to1+13), units(t, f.record(bad).QualifiedFlow))
	f.checkBooks()
}

// A reserve that finds no room in the bucket is overflow of the day.
func TestUnusedReserveOverflows(t *testing.T) {
	broken := true
	f := setAsideLedger(t, &broken)
	const bad = testGenesisDay + 1
	bucket, err := f.k.Bucket.Get(f.last)
	require.NoError(t, err)
	record := f.record(bad)
	capacity := units(t, bucket.SupplySideStandard) * record.Params.DailyParams().BucketCapDays
	bucket.Water = shared.NewAmount(capacity - 5)
	require.NoError(t, f.k.Bucket.Set(f.ctx, bucket))
	broken = false
	f.retryNow(testGenesisDay + 3)
	late := f.record(bad)
	require.Equal(t, uint64(5), units(t, late.SetAside.Returned))
	extra := units(t, record.SetAside.Reserved) - sum(t, late.Pay, late.ValidatorTopUp) - 5
	require.Equal(t, units(t, record.Overflow)+extra, units(t, late.Overflow))
	require.Equal(t, record.Params.DailyParams().OverflowBuilderPart(units(t, late.Overflow)), units(t, late.OverflowBuilderAmount))
	bucket, err = f.k.Bucket.Get(f.last)
	require.NoError(t, err)
	require.Equal(t, capacity, units(t, bucket.Water))
}

// A day whose pools cannot be added up over the payees does not hold back the
// others either, and is not minted.
func TestUndividedDayIsSetAside(t *testing.T) {
	f := newLedger(t)
	f.addValidator(100, 1_000, 0, 500)
	f.block(testGenesisDay)
	f.send(f.order(1, 10, 20, 1_000*to1))
	f.block(testGenesisDay + 1)
	// The amounts are out; now a weight above the total of its model appears.
	key := collections.Join(testGenesisDay, modelKey(testModel(1), 1))
	model, err := f.k.DayModelFlows.Get(f.ctx, key)
	require.NoError(t, err)
	damaged := model
	damaged.GpuTotalWeight = 1
	require.NoError(t, f.k.DayModelFlows.Set(f.ctx, key, damaged))
	require.NoError(t, f.k.RemainderCursor.Set(f.ctx, types.DayPayeeWeight{Day: testGenesisDay}))
	for day := testGenesisDay + 1; day < testGenesisDay+12; day++ {
		for i := 0; i < closeAttempts; i++ {
			f.block(day)
		}
	}
	record := f.record(testGenesisDay)
	require.Equal(t, types.DayStatus_DAY_STATUS_SET_ASIDE, record.Status)
	require.NotZero(t, record.ClosedHeight)
	require.Equal(t, types.DayStatus_DAY_STATUS_MATURED, f.record(testGenesisDay+1).Status)
	f.retryNow(testGenesisDay + 11)
	f.block(testGenesisDay + 11)
	require.Equal(t, types.DayStatus_DAY_STATUS_SET_ASIDE, f.record(testGenesisDay).Status, "still damaged")

	require.NoError(t, f.k.DayModelFlows.Set(f.ctx, key, model))
	f.retryNow(testGenesisDay + 11)
	f.block(testGenesisDay + 11)
	require.Equal(t, types.DayStatus_DAY_STATUS_PUBLISHED, f.record(testGenesisDay).Status)
	for day := testGenesisDay + 12; day < testGenesisDay+19; day++ {
		f.block(day)
	}
	require.Equal(t, types.DayStatus_DAY_STATUS_MATURED, f.record(testGenesisDay).Status)
	f.checkBooks()
	require.NotZero(t, units(t, f.claim(who(20), 30).Amount))
	f.checkBooks()
}

// The real model gate still has its samples when the day is settled late.
func TestSamplesOfADaySetAsideStay(t *testing.T) {
	broken := true
	f := setAsideLedger(t, &broken)
	const bad = testGenesisDay + 1
	for _, day := range []uint64{bad, bad + 1} {
		require.NoError(t, f.k.ModelGateTotals.Set(f.ctx, day, 1))
		require.NoError(t, f.k.WorkerBonds.Set(f.ctx, collections.Join(day, who(20).String()), 1))
	}
	require.NoError(t, f.k.pruneModelGate(f.last, testGenesisDay+30))
	require.NoError(t, f.k.pruneEligibility(f.last))
	has := func(day uint64) (bool, bool) {
		total, err := f.k.ModelGateTotals.Has(f.last, day)
		require.NoError(t, err)
		bond, err := f.k.WorkerBonds.Has(f.last, collections.Join(day, who(20).String()))
		require.NoError(t, err)
		return total, bond
	}
	total, bond := has(bad)
	require.True(t, total)
	require.True(t, bond)
	gateLimit, _, err := f.k.modelGateDayLimits(f.last, bad)
	require.NoError(t, err)
	most, _, err := settle(f.record(bad), *f.record(bad).SetAside.Bucket, 1<<63, true)
	require.NoError(t, err)
	require.Equal(t, most.MaxOut, gateLimit, "the limit of the day is computed with the bucket it found")

	broken = false
	f.retryNow(testGenesisDay + 3)
	require.NoError(t, f.k.pruneModelGate(f.last, testGenesisDay+30))
	total, _ = has(bad)
	require.False(t, total)
	_, _, err = f.k.modelGateDayLimits(f.last, bad)
	require.Error(t, err, "a settled day has no limit any more")
}

func TestGenesisRefusesADaySetAsideWithoutItsBucket(t *testing.T) {
	broken := true
	f := setAsideLedger(t, &broken)
	gs, err := f.k.ExportGenesis(f.last)
	require.NoError(t, err)
	require.NoError(t, gs.Validate())
	gs.DayRecords[1].SetAside.Bucket = nil
	require.ErrorContains(t, gs.Validate(), "without what it needs")
	gs.DayRecords[1].SetAside = nil
	require.ErrorContains(t, gs.Validate(), "without what it needs")
}

// TestRandomDaysConserveWithFailures lets days fail for a while and checks after every
// day that the books balance.
func TestRandomDaysConserveWithFailures(t *testing.T) {
	aside, late := 0, 0
	for seed := int64(0); seed < 6; seed++ {
		f := newLedger(t)
		randomStakes(f)
		f.step = 250 // every fourth block tries a waiting day again
		random := rand.New(rand.NewSource(seed + 100))
		until := map[uint64]uint64{}
		f.broken = func(day uint64) bool {
			end, known := until[day]
			if !known {
				if random.Intn(5) == 0 {
					end = day + 4 + uint64(random.Intn(16))
				}
				until[day] = end
			}
			today, _ := ledgerDay(f.last)
			return today < end
		}
		params := types.DefaultParams()
		params.ClaimExpiryDays, params.MaxRewardRowsPerBlock = 9, uint32(5+seed*20)
		require.NoError(t, f.k.Params.Set(f.ctx, params))
		randomDays(f, random, testGenesisDay, 60)
		require.NoError(t, f.k.DayRecords.Walk(f.last, nil, func(_ uint64, record types.DayRecord) (bool, error) {
			if record.SetAside != nil {
				aside++
				if record.Status == types.DayStatus_DAY_STATUS_MATURED {
					late++
				}
			}
			return false, nil
		}))
		copied := newStore(t)
		importInto(t, f, copied)
		requireSameExport(t, f, copied)
	}
	require.Greater(t, aside, 10)
	require.Greater(t, late, 3, "days that were set aside are paid")
}
