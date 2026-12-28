package keeper

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math/rand"
	"reflect"
	"slices"
	"strings"
	"testing"

	"cosmossdk.io/collections"
	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/emission/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

const to1 = types.UTO1PerTO1

func TestFirstDayMatchesTheModel(t *testing.T) {
	f := newLedger(t)
	f.addValidator(100, 1_000, 0, 500)
	f.block(testGenesisDay)
	f.block(testGenesisDay)
	f.send(f.order(1, 10, 20, 100*to1, types.CheckerFee{Checker: who(30), Amount: 2 * to1}))
	require.Equal(t, types.DayStatus_DAY_STATUS_OPEN, f.record(testGenesisDay).Status)
	f.block(testGenesisDay + 1)

	record := f.record(testGenesisDay)
	require.Equal(t, types.DayStatus_DAY_STATUS_PUBLISHED, record.Status)
	for name, pair := range map[string][2]uint64{
		"pay": {33 * to1, units(t, record.Pay)}, "gpu": {29 * to1, units(t, record.GpuAmount)},
		"validator": {2 * to1, units(t, record.ValidatorAmount)}, "gateway": {2 * to1, units(t, record.GatewayAmount)},
		"top up": {299_998 * to1, units(t, record.ValidatorTopUp)}, "team": {3_093_750, units(t, record.TeamAmount)},
		"investor": {3_093_750, units(t, record.InvestorAmount)}, "foundation": {3_093_750, units(t, record.FoundationAmount)},
		"water": {13_139_969 * to1, units(t, record.WaterAfter)},
	} {
		require.Equal(t, pair[0], pair[1], name)
	}
	bucket, err := f.k.Bucket.Get(f.ctx)
	require.NoError(t, err)
	require.Equal(t, testGenesisDay, bucket.Day)
	f.checkBooks()
}

// TestModelsShareThePoolBeforeTheirPayees is the example of the review: flow of
// 100 capped to 10 next to a flow of 10 gives both models half, not 100 to 10.
func TestModelsShareThePoolBeforeTheirPayees(t *testing.T) {
	gateAt := func(limit uint64) modelGateFunc {
		return func(_ context.Context, row *types.DayModelFlow, flow uint64) (uint64, error) {
			return min(flow, limit), nil
		}
	}
	t.Run("below the largest pay the cut stays in the bucket", func(t *testing.T) {
		f := newLedger(t)
		f.addValidator(100, 1_000, 0, 500)
		f.gate = gateAt(10_000 * to1)
		f.block(testGenesisDay)
		f.send(f.order(1, 10, 20, 100_000*to1))
		f.send(f.order(2, 11, 21, 10_000*to1))
		f.block(testGenesisDay + 1)
		record := f.record(testGenesisDay)
		require.Equal(t, uint64(20_000*to1), units(t, record.QualifiedFlow))
		require.Equal(t, uint64(6_600*to1), units(t, record.Pay))
		a, err := f.k.earnedReward(f.last, testGenesisDay, who(20).String(), types.RewardRole_REWARD_ROLE_INFERENCE)
		require.NoError(t, err)
		b, err := f.k.earnedReward(f.last, testGenesisDay, who(21).String(), types.RewardRole_REWARD_ROLE_INFERENCE)
		require.NoError(t, err)
		require.Equal(t, a, b)
		require.Equal(t, uint64(2_900*to1), a.amount)
		f.checkBooks()
	})
	t.Run("at the largest pay the other models take it up", func(t *testing.T) {
		f := newLedger(t)
		f.gate = gateAt(100_000_000 * to1)
		f.block(testGenesisDay)
		f.send(f.order(1, 10, 20, 200_000_000*to1))
		f.send(f.order(2, 11, 21, 100_000_000*to1))
		f.block(testGenesisDay + 1)
		record := f.record(testGenesisDay)
		require.Equal(t, uint64(13_440_000*to1), units(t, record.Pay))
		require.Zero(t, units(t, record.WaterAfter))
		models, err := f.k.dayModels(f.last, testGenesisDay)
		require.NoError(t, err)
		require.Equal(t, models[0].GpuAmount, models[1].GpuAmount)
		f.checkBooks()
	})
}

func TestExcludedFlowLeavesModelGatewayAndWorker(t *testing.T) {
	f := newLedger(t)
	f.block(testGenesisDay)
	f.send(f.order(1, 10, 20, 1_000*to1))
	f.send(f.order(1, 10, 21, 1_000*to1))
	// What the concentration limit will write before the day is closed.
	key := modelKey(testModel(1), 1)
	model, err := f.k.DayModelFlows.Get(f.last, collections.Join(testGenesisDay, key))
	require.NoError(t, err)
	model.ConcentrationExcludedAmount = shared.NewAmount(500 * to1)
	model.GpuTotalWeight -= 490 * to1
	model.GatewayTotalWeight -= 500 * to1
	require.NoError(t, f.k.DayModelFlows.Set(f.last, collections.Join(testGenesisDay, key), model))
	for _, row := range []struct {
		payee    string
		role     types.RewardRole
		excluded uint64
	}{{who(20).String(), types.RewardRole_REWARD_ROLE_INFERENCE, 490 * to1}, {who(10).String(), types.RewardRole_REWARD_ROLE_GATEWAY, 500 * to1}} {
		rowKey := collections.Join4(testGenesisDay, key, row.payee, uint32(row.role))
		weight, err := f.k.DayPayeeWeights.Get(f.last, rowKey)
		require.NoError(t, err)
		weight.ExcludedWeight = row.excluded
		require.NoError(t, f.k.DayPayeeWeights.Set(f.last, rowKey, weight))
	}
	f.block(testGenesisDay + 1)
	require.Equal(t, uint64(1_500*to1), units(t, f.record(testGenesisDay).QualifiedFlow))
	a, err := f.k.earnedReward(f.last, testGenesisDay, who(20).String(), types.RewardRole_REWARD_ROLE_INFERENCE)
	require.NoError(t, err)
	b, err := f.k.earnedReward(f.last, testGenesisDay, who(21).String(), types.RewardRole_REWARD_ROLE_INFERENCE)
	require.NoError(t, err)
	require.InDelta(t, float64(b.amount)/2, float64(a.amount), 1)
	f.checkBooks()
}

func TestOnlyQualifiedOrdersCount(t *testing.T) {
	f := newLedger(t)
	f.block(testGenesisDay)
	require.NoError(t, f.k.SubsidyPayers.Set(f.last, who(99).String(), types.SubsidyPayer{PayerAddress: who(99).String()}))
	disabled := ledgerGenesis().Whitelist[2]
	disabled.Status = types.WhitelistStatus_WHITELIST_STATUS_DISABLED
	require.NoError(t, f.k.Whitelist.Set(f.last, modelKey(disabled.ModelId, 1), disabled))

	unlisted, off, commercial, subsidy := f.order(9, 10, 20, 100), f.order(3, 10, 20, 100), f.order(1, 10, 20, 100), f.order(1, 10, 20, 100)
	commercial.Basis = types.DispatchBasisCommercial
	commercial.CheckerFees = []types.CheckerFee{{Checker: who(30), Amount: 7}}
	subsidy.Payer = who(99)
	subsidy.CheckerFees = commercial.CheckerFees
	for _, flow := range []types.OrderFlow{unlisted, off, commercial, subsidy} {
		f.send(flow)
	}
	models, err := f.k.dayModels(f.last, testGenesisDay)
	require.NoError(t, err)
	require.Empty(t, models)
	renewal := f.order(1, 10, 20, 100)
	renewal.Basis = types.DispatchBasisRenewal
	renewal.CheckerFees = []types.CheckerFee{{Checker: who(31), Amount: 5}}
	unpaid := f.order(1, 10, 20, 100)
	unpaid.ComputeAmount, unpaid.InferenceFee, unpaid.CheckerFees = 0, 0, []types.CheckerFee{{Checker: who(31), Amount: 3}}
	f.send(unpaid)
	f.send(renewal)
	models, err = f.k.dayModels(f.last, testGenesisDay)
	require.NoError(t, err)
	require.Len(t, models, 1)
	require.Equal(t, uint64(100), units(t, models[0].Amount))
	require.Equal(t, uint64(98+5+3), models[0].GpuTotalWeight)
	require.Equal(t, uint64(100), models[0].GatewayTotalWeight)

	wrongDay := f.order(1, 10, 20, 100)
	wrongDay.Day++
	require.ErrorIs(t, f.k.OnOrderFinal(f.last, wrongDay), types.ErrDayNotOpen)
	require.ErrorIs(t, f.k.OnOrderFinal(f.last, types.OrderFlow{}), types.ErrInvalidRequest)
	require.ErrorIs(t, f.k.OnOrderFinal(f.at(testGenesisDay+5, 0), f.order(1, 10, 20, 100)), types.ErrDayNotOpen)

	// An overflow in the last write leaves nothing of the earlier ones.
	before := exported(t, f)
	huge := f.order(1, 10, 20, ^uint64(0))
	require.Error(t, f.k.OnOrderFinal(f.last, huge))
	require.Equal(t, before, exported(t, f))
}

// The check fee of an order that was not paid, or was taken back, still earns the
// Checker its weight when the order qualified at dispatch. The GPU node and the gateway
// get none for it. A commercial order gives nobody any.
func TestCheckFeeOfAnUnpaidOrder(t *testing.T) {
	const fee = 7
	for name, tc := range map[string]struct {
		basis   types.DispatchBasis
		revoked bool
		want    uint64
	}{
		"drawn, not paid":      {types.DispatchBasisDrawn, false, fee},
		"renewal, not paid":    {types.DispatchBasisRenewal, false, fee},
		"drawn, taken back":    {types.DispatchBasisDrawn, true, fee},
		"commercial, not paid": {types.DispatchBasisCommercial, false, 0},
	} {
		t.Run(name, func(t *testing.T) {
			f := newLedger(t)
			f.block(testGenesisDay)
			flow := f.order(1, 10, 20, 100, types.CheckerFee{Checker: who(30), Amount: fee})
			flow.Basis = tc.basis
			if !tc.revoked {
				flow.ComputeAmount, flow.InferenceFee = 0, 0
			}
			f.send(flow)
			if tc.revoked {
				flow.CheckerFees = nil
				require.NoError(t, f.k.RevokeOrderFlow(f.last, flow, who(20)))
			}
			got := map[types.RewardRole]uint64{}
			require.NoError(t, f.k.DayPayeeWeights.Walk(f.last, nil, func(_ collections.Quad[uint64, ModelKey, string, uint32], row types.DayPayeeWeight) (bool, error) {
				got[row.Role] += row.Weight
				return false, nil
			}))
			require.Equal(t, tc.want, got[types.RewardRole_REWARD_ROLE_CHECKER])
			require.Zero(t, got[types.RewardRole_REWARD_ROLE_INFERENCE])
			require.Zero(t, got[types.RewardRole_REWARD_ROLE_GATEWAY])
			models, err := f.k.dayModels(f.last, testGenesisDay)
			require.NoError(t, err)
			for _, model := range models {
				require.Zero(t, units(t, model.Amount))
				require.Equal(t, tc.want, model.GpuTotalWeight)
				require.Zero(t, model.GatewayTotalWeight)
			}
		})
	}
}

// TestHaltOverManyDays stops the chain across a decay and compares every day
// with the settlement run day by day.
func TestHaltOverManyDays(t *testing.T) {
	f := newLedger(t)
	f.addValidator(100, 1_000, 0, 500)
	f.block(testGenesisDay)
	f.block(testGenesisDay)
	f.send(f.order(1, 10, 20, 1_000*to1))
	const gap = 35
	resumed := testGenesisDay + gap
	for i := uint64(0); i < gap; i++ {
		f.block(resumed)
		bucket, err := f.k.Bucket.Get(f.last)
		require.NoError(t, err)
		require.Equal(t, testGenesisDay+i, bucket.Day, "one day is closed per block")
		// the current day takes flow while the old ones are settled
		f.send(f.order(1, 10, 20, to1))
	}
	f.block(resumed)
	state := types.SettlementState{
		SupplyQuota: 13_440_000 * to1, BuilderQuota: 3_780_000 * to1, ValidatorFloor: 300_000 * to1,
	}
	for i := uint64(0); i < gap; i++ {
		flow := uint64(0)
		start := state
		if i == 0 {
			flow = 1_000 * to1
		}
		want, next, err := types.SettleDay(state, types.DefaultParams().DailyParams(), flow)
		require.NoError(t, err)
		if i != 0 {
			// nobody signed a block of the day, so the floor was not drawn
			start.ValidatorFloor = 0
			floor := next.ValidatorFloor
			want, next, err = types.SettleDay(start, types.DefaultParams().DailyParams(), 0)
			require.NoError(t, err)
			next.ValidatorFloor = floor
		}
		state = next
		record := f.record(testGenesisDay + i)
		require.Equal(t, want.SupplyQuota, units(t, record.SupplySideStandard), "day %d", i)
		require.Equal(t, want.BuilderQuota, units(t, record.BuilderSideStandard))
		require.Equal(t, want.WaterAfter, units(t, record.WaterAfter))
		require.Equal(t, next.ValidatorFloor, units(t, record.ValidatorFloor))
	}
	require.Equal(t, uint64(13_036_800*to1), units(t, f.record(testGenesisDay+30).SupplySideStandard))
	f.checkBooks()
}

func TestFailedDayIsRetriedAndStopsNothing(t *testing.T) {
	run := func(failures int, fail modelGateFunc) *ledgerFixture {
		f := newLedger(t)
		f.addValidator(100, 1_000, 500, 500)
		f.block(testGenesisDay)
		f.send(f.order(1, 10, 20, 1_000*to1))
		if failures != 0 {
			f.gate = fail
		}
		for i := 0; i < 6; i++ {
			if i == failures {
				f.gate = countAll
			}
			f.block(testGenesisDay + 1 + uint64(i)/3)
			f.send(f.order(2, 11, 21, 7*to1))
			if i < failures {
				record := f.record(testGenesisDay)
				require.Equal(t, types.DayStatus_DAY_STATUS_OPEN, record.Status)
				require.Equal(t, uint32(i+1), record.FailedAttempts)
				require.NotEmpty(t, record.LastFailureReason)
				require.Zero(t, f.bank.get(f.last, "supply"))
				require.Contains(t, f.last.EventManager().Events()[len(f.last.EventManager().Events())-1].Type, "EventDaySettlementFailed")
			}
		}
		for day := testGenesisDay + 3; day < testGenesisDay+12; day++ {
			f.block(day)
		}
		f.checkBooks()
		return f
	}
	strip := func(f *ledgerFixture) (records []types.DayRecord) {
		require.NoError(t, f.k.DayRecords.Walk(f.ctx, nil, func(_ uint64, record types.DayRecord) (bool, error) {
			record.FailedAttempts, record.LastFailureReason, record.ClosedHeight = 0, "", 0
			records = append(records, record)
			return false, nil
		}))
		return records
	}
	want := strip(run(0, nil))
	refuse := func(context.Context, *types.DayModelFlow, uint64) (uint64, error) { return 0, errors.New("no pool") }
	crash := func(context.Context, *types.DayModelFlow, uint64) (uint64, error) { panic("boom") }
	tooMuch := func(ctx context.Context, row *types.DayModelFlow, flow uint64) (uint64, error) {
		return applyModelGate(ctx, fakeGate{over: true}, row, flow)
	}
	require.Equal(t, want, strip(run(4, refuse)), "a day that failed ends like one that did not")
	require.Equal(t, want, strip(run(4, crash)))
	require.Equal(t, want, strip(run(1, tooMuch)))
	require.LessOrEqual(t, len(failureReason(errors.New(string(make([]byte, 5_000))))), maxFailureReasonBytes)
}

// fakeGate stands in for the model gate of the keeper.
type fakeGate struct{ over bool }

func (g fakeGate) gateModel(_ context.Context, _ uint64, _ ModelKey, flow uint64) (uint64, uint64, types.ModelDayOutcome, error) {
	if g.over {
		return flow + 1, 0, 0, nil
	}
	return flow / 2, 77, types.ModelDayOutcome_MODEL_DAY_OUTCOME_CAPPED, nil
}

func (g fakeGate) modelGateSample(context.Context, uint64, ModelKey) (types.DayModelFlow, bool, error) {
	return types.DayModelFlow{LowestPoolStake: shared.NewAmount(9), LowestEntityCount: 4, MinPoolStake: shared.NewAmount(8), MinEntities: 3, CapMultiplierBps: 20_000}, true, nil
}

func TestGateResultGoesIntoTheModelRow(t *testing.T) {
	f := newLedger(t)
	f.gate = func(ctx context.Context, row *types.DayModelFlow, flow uint64) (uint64, error) {
		return applyModelGate(ctx, fakeGate{}, row, flow)
	}
	f.block(testGenesisDay)
	f.send(f.order(1, 10, 20, 100*to1))
	f.block(testGenesisDay + 1)
	models, err := f.k.dayModels(f.last, testGenesisDay)
	require.NoError(t, err)
	row := models[0]
	require.Equal(t, uint64(50*to1), units(t, row.CountedAmount))
	require.Equal(t, uint64(77), units(t, row.ModelCap))
	require.Equal(t, types.ModelDayOutcome_MODEL_DAY_OUTCOME_CAPPED, row.Outcome)
	require.Equal(t, uint64(9), units(t, row.LowestPoolStake))
	require.Equal(t, uint32(4), row.LowestEntityCount)
	require.Equal(t, uint32(3), row.MinEntities)
	_, err = applyModelGate(f.last, fakeGate{over: true}, &row, 10)
	require.ErrorContains(t, err, "counted")
}

func TestGenesisDay(t *testing.T) {
	f := newLedger(t)
	day, err := f.k.GenesisDay(f.ctx)
	require.NoError(t, err)
	require.Equal(t, testGenesisDay, day)
	unset := newStore(t)
	_, err = unset.k.GenesisDay(unset.ctx)
	require.Error(t, err)
	require.NoError(t, unset.k.Bucket.Set(unset.ctx, types.BucketState{}))
	_, err = unset.k.GenesisDay(unset.ctx)
	require.ErrorIs(t, err, types.ErrDayNotOpen)
}

// TestBeginBlockerRunsTheLedger runs the block step the application calls. A day
// without flow needs no gate.
func TestBeginBlockerRunsTheLedger(t *testing.T) {
	f := newLedger(t)
	for day := testGenesisDay; day <= testGenesisDay+8; day++ {
		f.last = f.at(day, 0)
		require.NoError(t, f.k.BeginBlocker(f.last))
	}
	require.Equal(t, types.DayStatus_DAY_STATUS_MATURED, f.record(testGenesisDay+1).Status)
	require.Equal(t, types.DayStatus_DAY_STATUS_PUBLISHED, f.record(testGenesisDay+2).Status)
	f.checkBooks()
}

func exported(t testing.TB, f *ledgerFixture) string {
	t.Helper()
	gs, err := f.k.ExportGenesis(f.last)
	require.NoError(t, err)
	bz, err := json.Marshal(gs)
	require.NoError(t, err)
	return string(bz)
}

func requireSameExport(t *testing.T, want, got *ledgerFixture) {
	t.Helper()
	var a, b map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(exported(t, want)), &a))
	require.NoError(t, json.Unmarshal([]byte(exported(t, got)), &b))
	for name := range a {
		require.Equal(t, string(a[name]), string(b[name]), name)
	}
	require.Equal(t, exported(t, want), exported(t, got))
}

// randomDays drives a ledger with random orders, gates, signers, claims and
// forfeits. Two ledgers with the same seed and state behave alike.
func randomDays(f *ledgerFixture, random *rand.Rand, from, days uint64) {
	t := f.t
	var sent []types.OrderFlow
	for i := uint64(0); i < days; i++ {
		day := from + i
		limit := uint64(random.Int63n(60_000_000)) * to1
		f.gate = func(_ context.Context, row *types.DayModelFlow, flow uint64) (uint64, error) {
			row.Outcome = types.ModelDayOutcome_MODEL_DAY_OUTCOME_CAPPED
			return min(flow, limit>>(row.ModelId[0]*3)), nil
		}
		for block := 0; block < 3; block++ {
			var signers []*stakeInfo
			for _, info := range f.stakes.validators {
				if random.Intn(5) != 0 {
					signers = append(signers, info)
				}
			}
			f.blockSignedBy(day, signers...)
			for order := random.Intn(6); order > 0; order-- {
				amount := uint64(random.Int63n(1 << uint(10+random.Intn(36))))
				flow := f.order(byte(1+random.Intn(3)), byte(10+random.Intn(3)), byte(20+random.Intn(6)), amount+1)
				if random.Intn(3) == 0 {
					flow.CheckerFees = []types.CheckerFee{{Checker: who(byte(20 + random.Intn(9))), Amount: uint64(random.Intn(1_000_000))}}
				}
				f.send(flow)
				sent = append(sent, flow)
			}
			if random.Intn(2) == 0 {
				f.cash(uint64(random.Intn(100_000)))
			}
		}
		if random.Intn(4) == 0 {
			f.claim(who(byte(10+random.Intn(20))), uint32(1+random.Intn(5)))
		}
		if random.Intn(4) == 0 {
			f.claim(who(byte(100+random.Intn(3))), uint32(1+random.Intn(5)))
		}
		if random.Intn(4) == 0 {
			f.claim(who(150), uint32(1+random.Intn(5)))
		}
		if random.Intn(6) == 0 {
			_, err := f.k.ForfeitDayReward(f.last, day, who(byte(20+random.Intn(6))), types.RewardRole_REWARD_ROLE_INFERENCE)
			require.NoError(t, err)
		}
		if len(sent) != 0 && random.Intn(3) == 0 {
			i := random.Intn(len(sent))
			flow := sent[i]
			sent = append(sent[:i:i], sent[i+1:]...)
			flow.CheckerFees = nil
			fault := flow.Worker
			if random.Intn(2) == 0 {
				fault = flow.Gateway
			}
			if err := f.k.RevokeOrderFlow(f.last, flow, fault); err != nil {
				require.ErrorIs(t, err, types.ErrDayNotFound)
			}
		}
		if random.Intn(9) == 0 {
			_, err := f.k.ForfeitDayReward(f.last, day, who(101), types.RewardRole_REWARD_ROLE_VALIDATOR)
			require.NoError(t, err)
		}
		f.checkBooks()
	}
}

func randomStakes(f *ledgerFixture) {
	f.addValidator(100, 30_000_000*to1, 0, 500)
	f.addValidator(101, 30_000_000*to1, 299_999_999*to1, 1_000).shares[who(150).String()] = "12345678901"
	f.addValidator(102, 40_000_000*to1+7, 500_000_000*to1, 777).shares[who(150).String()] = "499999999999999"
}

// TestRandomDaysConserve checks after every day that what was given out and what
// stayed in the bucket add up to the quota, and that the accounts hold exactly
// what is owed.
func TestRandomDaysConserve(t *testing.T) {
	for seed := int64(0); seed < 6; seed++ {
		f := newLedger(t)
		randomStakes(f)
		f.stakes.compoundBps = uint64(seed * 1_000)
		for b := byte(20); b < 26; b++ {
			f.bank.set(f.ctx, f.stakes.slot(who(b), 1), uint64(b)*10_000*to1)
		}
		params := types.DefaultParams()
		params.ForfeitDelegatorRewards = seed%2 == 0
		params.ValidatorEqualShareBps = uint32(seed) * 2_000
		params.ClaimExpiryDays = 9
		params.MaxRewardRowsPerBlock = uint32(5 + seed*20)
		require.NoError(t, f.k.Params.Set(f.ctx, params))
		randomDays(f, rand.New(rand.NewSource(seed)), testGenesisDay, 45)
	}
}

// TestIssuanceRunsOutBelowTheCaps closes every day until the quotas are zero.
func TestIssuanceRunsOutBelowTheCaps(t *testing.T) {
	if testing.Short() {
		t.Skip("closes 27,000 days")
	}
	f := newLedger(t)
	f.addValidator(100, 1_000, 0, 500)
	random := rand.New(rand.NewSource(3))
	day := testGenesisDay
	for ; ; day++ {
		f.block(day)
		if day%3 != 0 {
			f.send(f.order(1, 10, 20, uint64(random.Int63n(200_000_000))*to1+1))
		}
		bucket, err := f.k.Bucket.Get(f.last)
		require.NoError(t, err)
		if units(t, bucket.SupplySideStandard) == 0 && units(t, bucket.Water) == 0 {
			break
		}
		if day%5_000 == 0 {
			f.checkBooks()
		}
	}
	for end := day + 8; day < end; day++ {
		f.block(day)
	}
	f.checkBooks()
	totals := ledgerTotals(t, f.k, f.last)
	require.NoError(t, totals.Validate())
	require.LessOrEqual(t, totals.SupplySide, uint64(types.MaxSupplySideMint))
	require.Greater(t, totals.SupplySide, uint64(types.MaxSupplySideMint-to1), "the quotas were used up")
	require.LessOrEqual(t, totals.BuilderSide, uint64(types.MaxBuilderSideMint))
	require.Greater(t, day-testGenesisDay, uint64(26_000))
}

func TestRemainderIsSummedInPieces(t *testing.T) {
	f := newLedger(t)
	params := types.DefaultParams()
	params.MaxRewardRowsPerBlock = 1_000
	require.NoError(t, f.k.Params.Set(f.ctx, params))
	f.block(testGenesisDay)
	const payees = 2_300
	for i := 0; i < payees; i++ {
		flow := f.order(1, 10, 20, 1_000_003)
		flow.Worker = who(1)
		flow.Worker[1], flow.Worker[2] = byte(i>>8), byte(i)
		f.send(flow)
	}
	f.closeCrowded(testGenesisDay)
	require.Zero(t, units(t, f.record(testGenesisDay).RemainderCarried))
	pending, err := f.k.RemainderCursor.Has(f.last)
	require.NoError(t, err)
	require.True(t, pending)

	// A second day has ended before the sum is ready: it waits.
	f.block(testGenesisDay + 2)
	require.Equal(t, types.DayStatus_DAY_STATUS_OPEN, f.record(testGenesisDay+1).Status)

	copied := newStore(t)
	importInto(t, f, copied)
	for i := 0; i < 5; i++ {
		f.block(testGenesisDay + 2)
		copied.block(testGenesisDay + 2)
	}
	require.NotZero(t, units(t, f.record(testGenesisDay).RemainderCarried))
	require.Equal(t, f.record(testGenesisDay).RemainderCarried, copied.record(testGenesisDay).RemainderCarried)
	require.Equal(t, types.DayStatus_DAY_STATUS_PUBLISHED, f.record(testGenesisDay+1).Status)
	require.Equal(t, f.record(testGenesisDay).RemainderCarried, f.record(testGenesisDay+1).RemainderCarried, "a day without flow passes it on")
	f.checkBooks()
}

// importInto starts dst from the export of src, with the same balances.
func importInto(t *testing.T, src, dst *ledgerFixture) {
	t.Helper()
	gs, err := src.k.ExportGenesis(src.last)
	require.NoError(t, err)
	require.NoError(t, dst.k.InitGenesis(dst.ctx, *gs))
	dst.ctx = dst.ctx.WithBlockHeight(src.ctx.BlockHeight())
	rows := src.last.KVStore(src.bank.key).Iterator(nil, nil)
	defer rows.Close()
	for ; rows.Valid(); rows.Next() {
		dst.ctx.KVStore(dst.bank.key).Set(rows.Key(), rows.Value())
	}
	dst.last = dst.ctx.WithBlockTime(src.last.BlockTime())
	dst.stakes.validators, dst.stakes.compoundBps = src.stakes.validators, src.stakes.compoundBps
}

// TestExportAndImport stops a chain in the middle of everything, starts another
// from the export, and runs both on.
func TestExportAndImport(t *testing.T) {
	f := newLedger(t)
	randomStakes(f)
	params := types.DefaultParams()
	params.ClaimExpiryDays, params.MaxRewardRowsPerBlock = 5, 4
	params.OperatorDailyRewardBpsOfBond = 1
	f.nodeBond = 300_000 * to1
	require.NoError(t, f.k.Params.Set(f.ctx, params))
	randomDays(f, rand.New(rand.NewSource(9)), testGenesisDay, 20)
	capped := 0
	require.NoError(t, f.k.DayModelFlows.Walk(f.last, nil, func(_ collections.Pair[uint64, ModelKey], row types.DayModelFlow) (bool, error) {
		if row.CappedGpuWeight != 0 {
			capped++
		}
		return false, nil
	}))
	require.NotZero(t, capped)
	next := testGenesisDay + 20
	message := &types.MsgUpdateEmissionParams{Authority: authority(f), ExpectedVersion: 1, Params: params}
	message.Params.ClaimExpiryDays = 30
	floor := shared.NewAmount(123 * to1)
	message.ValidatorFloor = &floor
	_, err := NewMsgServerImpl(f.k).UpdateEmissionParams(f.last, message)
	require.NoError(t, err)

	copied := newStore(t)
	copied.nodeBond = f.nodeBond
	importInto(t, f, copied)
	requireSameExport(t, f, copied)
	// The first block after an import counts as one after a halt, which lengthens
	// the claim periods by a day. Without that both go on alike.
	last, err := f.k.LastBlockTime.Get(f.last)
	require.NoError(t, err)
	require.NoError(t, copied.k.LastBlockTime.Set(copied.last, last))
	randomDays(f, rand.New(rand.NewSource(10)), next, 15)
	randomDays(copied, rand.New(rand.NewSource(10)), next, 15)
	// The import sums the remainder of the newest closed day again, which can
	// move the height the next day is closed at. No amount depends on it.
	for _, ledger := range []*ledgerFixture{f, copied} {
		require.NoError(t, ledger.k.DayRecords.Walk(ledger.last, nil, func(day uint64, record types.DayRecord) (bool, error) {
			record.ClosedHeight, record.MaturedHeight = 0, 0
			return false, ledger.k.DayRecords.Set(ledger.last, day, record)
		}))
	}
	requireSameExport(t, f, copied)
}

// setFields adds the path of every field of a value that is not zero, with one path
// for all rows of a list.
func setFields(value reflect.Value, path string, all, set map[string]bool) {
	switch value.Kind() {
	case reflect.Pointer:
		all[path] = true
		if !value.IsNil() {
			set[path] = true
			setFields(value.Elem(), path, all, set)
		}
	case reflect.Struct:
		if amount, ok := value.Interface().(shared.Amount); ok {
			all[path] = true
			if amount.AtomicUnits != "" && amount.AtomicUnits != "0" {
				set[path] = true
			}
			return
		}
		for i := range value.NumField() {
			setFields(value.Field(i), path+"."+value.Type().Field(i).Name, all, set)
		}
	case reflect.Slice:
		all[path] = true
		if value.Len() != 0 {
			set[path] = true
		}
		if value.Type().Elem().Kind() == reflect.Struct {
			setFields(reflect.Zero(value.Type().Elem()), path+"[]", all, map[string]bool{})
			for i := range value.Len() {
				setFields(value.Index(i), path+"[]", all, set)
			}
		}
	default:
		all[path] = true
		if !value.IsZero() {
			set[path] = true
		}
	}
}

// fillFields gives a value to every field that is not in set, in the first row of a
// list and in a new row where a list has none.
func fillFields(value reflect.Value, path string, set map[string]bool) {
	if kind := value.Kind(); kind != reflect.Struct && kind != reflect.Slice && kind != reflect.Pointer && set[path] {
		return
	}
	switch value.Kind() {
	case reflect.Pointer:
		if value.IsNil() {
			value.Set(reflect.New(value.Type().Elem()))
		}
		fillFields(value.Elem(), path, set)
	case reflect.Struct:
		if _, ok := value.Interface().(shared.Amount); ok {
			if !set[path] {
				value.Set(reflect.ValueOf(shared.NewAmount(7)))
			}
			return
		}
		for i := range value.NumField() {
			fillFields(value.Field(i), path+"."+value.Type().Field(i).Name, set)
		}
	case reflect.Slice:
		if value.Type().Elem().Kind() == reflect.Uint8 {
			if !set[path] {
				value.SetBytes(bytes.Repeat([]byte{7}, 32))
			}
			return
		}
		if value.Len() == 0 {
			value.Set(reflect.MakeSlice(value.Type(), 1, 1))
		}
		fillFields(value.Index(0), path+"[]", set)
	case reflect.String:
		value.SetString(who(90).String())
	case reflect.Bool:
		value.SetBool(true)
	case reflect.Uint32, reflect.Uint64:
		value.SetUint(7)
	case reflect.Int32:
		value.SetInt(1)
	default:
		panic(value.Kind())
	}
}

// TestExportHoldsTheWholeLedger starts a ledger from a genesis file in which every
// field of every row has a value. Its export has to be the same bytes, and so has the
// export of a ledger that starts from that one.
//
// The rows come from random days. The fields these leave empty are listed here, so a
// new field that no one writes fails the test until somebody has looked at it.
func TestExportHoldsTheWholeLedger(t *testing.T) {
	f := newLedger(t)
	randomStakes(f)
	params := types.DefaultParams()
	params.ClaimExpiryDays, params.MaxRewardRowsPerBlock = 5, 4
	params.OperatorDailyRewardBpsOfBond = 1
	params.ForfeitDelegatorRewards = true
	params.ConcentrationExemptBondBps, params.RewardFlowBpsOfBond = 100, 1_000
	params.OutlierMinSamples, params.OutlierPriceCapMultipleBps, params.OutlierQuantityMultipleBps = 5, 20_000, 20_000
	require.NoError(t, params.Validate())
	require.NoError(t, f.k.Params.Set(f.ctx, params))
	for day := testGenesisDay; day < testGenesisDay+20; day++ {
		for worker := byte(20); worker < 29; worker++ {
			require.NoError(t, f.k.WorkerBonds.Set(f.ctx, collections.Join(day, who(worker).String()), 1_000*to1))
		}
	}
	randomDays(f, rand.New(rand.NewSource(9)), testGenesisDay, 20)
	gs, err := f.k.ExportGenesis(f.last)
	require.NoError(t, err)

	all, set := map[string]bool{}, map[string]bool{}
	setFields(reflect.ValueOf(*gs), "", all, set)
	var empty []string
	for path := range all {
		if list, _, inRow := strings.Cut(path, "[]"); !set[path] && (!inRow || set[list]) {
			empty = append(empty, strings.TrimPrefix(path, "."))
		}
	}
	slices.Sort(empty)
	require.Equal(t, strings.Fields(fieldsWithoutADay), empty)

	next := gs.Params
	fillFields(reflect.ValueOf(gs).Elem(), "", set)
	// Refused until a version has the rule.
	gs.DayClawbacks, gs.Params.MintedDayClawbackFromDay = nil, 0
	for i := range gs.DayRecords {
		gs.DayRecords[i].Params.MintedDayClawbackFromDay = 0
	}
	gs.NextParams = &next
	gs.NextParamsMeta.ParamsVersion = gs.ParamsMeta.ParamsVersion + 1
	gs.VestingGrants = []types.VestingGrant{} // no part of the ledger, and it needs a bank with a vesting account
	require.NoError(t, gs.Validate())
	want, err := json.MarshalIndent(gs, "", " ")
	require.NoError(t, err)
	for range 2 {
		store := newStore(t)
		require.NoError(t, store.k.InitGenesis(store.ctx, *gs))
		gs, err = store.k.ExportGenesis(store.ctx)
		require.NoError(t, err)
		got, err := json.MarshalIndent(gs, "", " ")
		require.NoError(t, err)
		require.Equal(t, strings.Split(string(want), "\n"), strings.Split(string(got), "\n"))
	}
}

// fieldsWithoutADay are the fields that the days of TestExportHoldsTheWholeLedger
// leave empty. Other tests cover what writes them.
const fieldsWithoutADay = `
BuilderPayees[].PendingPayeeAddress
DayClawbacks
DayModelFlows[].CapMultiplierBps
DayModelFlows[].LowestEntityCount
DayModelFlows[].LowestPoolStake
DayModelFlows[].MinEntities
DayModelFlows[].MinPoolStake
DayModelFlows[].ModelCap
DayModelSamples
DayPayerSamples
DayRecords[].FailedAttempts
DayRecords[].LastFailureReason
DayRecords[].Overflow
DayRecords[].OverflowBuilderAmount
DayRecords[].Params.MaxOrderAmount
DayRecords[].Params.MintedDayClawbackFromDay
DayRecords[].SetAside
NextParams
NextParamsMeta
NextValidatorFloor
OverflowVault.SpendYear
OverflowVault.SpentInYear
OverflowVault.SpentTotal
Params.MaxOrderAmount
Params.MintedDayClawbackFromDay
ParamsMeta.EffectiveDay
ParamsMeta.UpdatedHeight
PendingWhitelist
RewardBalances[].CompoundedAmount
RewardBalances[].ConvertedAmount
RewardClaimCursors[].SkippedMintedDays
RewardDebts
SubsidyPayers
VestingGrants
Whitelist[].EffectiveDay
`
