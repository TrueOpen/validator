package keeper

import (
	"testing"

	"cosmossdk.io/collections"
	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/emission/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

func (f *ledgerFixture) unpaid(model, gateway, worker byte, amount uint64) types.OrderFlow {
	flow := f.order(model, gateway, worker, amount)
	flow.GatewayUnpaid = true
	return flow
}

func (f *ledgerFixture) dispatchRow(day uint64, gateway, worker byte) types.DayDispatchFlow {
	f.t.Helper()
	row, err := f.k.DayDispatchFlows.Get(f.last, dispatchRowKey(day, gateway, worker))
	require.NoError(f.t, err)
	return row
}

func dispatchRowKey(day uint64, gateway, worker byte) dispatchFlowKey {
	return collections.Join4(day, who(gateway).String(), modelKey(testModel(1), 1), who(worker).String())
}

// An order whose gateway share went to the security fund counts for the node and
// the model, and not for the gateway; a normal order of the same pair does.
func TestUnpaidGatewayEarnsNoWeight(t *testing.T) {
	f := newLedger(t)
	f.block(testGenesisDay)
	f.send(f.order(1, 20, 10, 600*to1))
	f.send(f.unpaid(1, 20, 10, 400*to1))
	f.send(f.unpaid(1, 21, 10, 100*to1))

	model := f.model(testGenesisDay)
	require.Equal(t, 1_100*to1, units(t, model.Amount))
	require.Equal(t, 600*to1, model.GatewayTotalWeight)
	require.Equal(t, 600*to1, f.weight(testGenesisDay, 20, gatewayRole).Weight)
	require.Equal(t, (1_100-22)*to1, f.weight(testGenesisDay, 10, inferenceRole).Weight)
	require.Equal(t, shared.NewAmount(600*to1), f.dispatchRow(testGenesisDay, 20, 10).GatewayAmount)
	require.Equal(t, shared.NewAmount(0), f.dispatchRow(testGenesisDay, 21, 10).GatewayAmount)
	f.checkExclusions(testGenesisDay)
}

// The limit takes from the gateway only what counted for it, a revoked order
// leaves the day as if it had never been there, and a row from before the field
// counts in full.
func TestUnpaidGatewayUnderTheLimit(t *testing.T) {
	limit := func(f *ledgerFixture) {
		for done := false; !done; {
			var err error
			done, err = f.k.limitConcentration(f.last, f.record(testGenesisDay))
			require.NoError(t, err)
		}
		f.checkExclusions(testGenesisDay)
	}
	run := func(old bool, extra func(*ledgerFixture) types.OrderFlow) *ledgerFixture {
		f := newUnreadLedger(t)
		f.block(testGenesisDay)
		f.weigh(map[byte]uint64{10: 1, 11: 999_999})
		f.send(f.order(1, 20, 10, 500_000*to1))
		if old {
			row := f.dispatchRow(testGenesisDay, 20, 10)
			row.GatewayAmount = shared.Amount{}
			require.NoError(t, f.k.DayDispatchFlows.Set(f.last, dispatchRowKey(testGenesisDay, 20, 10), row))
		}
		f.send(f.unpaid(1, 20, 10, 400_000*to1))
		f.send(f.order(1, 20, 11, 100_000*to1))
		var added types.OrderFlow
		if extra != nil {
			added = extra(f)
			f.send(added)
		}
		f.last = f.at(testGenesisDay+1, 5)
		limit(f)
		if extra != nil {
			require.NoError(t, f.k.RevokeOrderFlow(f.last, added, who(20)))
			f.checkExclusions(testGenesisDay)
			limit(f)
		}
		return f
	}
	want := run(false, nil)
	excluded := want.excluded(testGenesisDay, 20, 10)
	require.NotZero(t, excluded)
	taken, err := types.ExcludedInference(excluded, 500_000*to1, 900_000*to1)
	require.NoError(t, err)
	gateway := want.weight(testGenesisDay, 20, gatewayRole)
	require.Equal(t, 600_000*to1, gateway.Weight)
	require.Equal(t, taken, gateway.ExcludedWeight)
	require.Equal(t, excluded, units(t, want.model(testGenesisDay).ConcentrationExcludedAmount), "the model loses the whole of it")

	for name, extra := range map[string]func(*ledgerFixture) types.OrderFlow{
		"paid":    func(f *ledgerFixture) types.OrderFlow { return f.order(1, 20, 10, 50_000*to1) },
		"unpaid":  func(f *ledgerFixture) types.OrderFlow { return f.unpaid(1, 20, 10, 50_000*to1) },
		"old row": nil,
	} {
		got := run(name == "old row", extra)
		require.Equal(t, want.model(testGenesisDay), got.model(testGenesisDay), name)
		require.Equal(t, gateway, got.weight(testGenesisDay, 20, gatewayRole), name)
		require.Equal(t, want.dispatchRow(testGenesisDay, 20, 10), got.dispatchRow(testGenesisDay, 20, 10), name)
	}
}

// Once the day is closed, revoking such an order takes nothing from the gateway's
// other rewards, before the mint and after it, and the books stay balanced.
func TestUnpaidGatewayOwesNothing(t *testing.T) {
	for _, days := range []uint64{2, 7} {
		f := newLedger(t)
		f.block(testGenesisDay)
		f.send(f.order(1, 10, 20, 600*to1))
		bad := f.unpaid(1, 10, 20, 400*to1)
		f.send(bad)
		f.run(testGenesisDay+1, testGenesisDay+days)
		before, err := f.k.earnedReward(f.last, testGenesisDay, who(10).String(), gatewayRole)
		require.NoError(t, err)
		require.Equal(t, units(t, f.model(testGenesisDay).GatewayAmount), before.amount, "the only gateway has the whole pool")
		require.NoError(t, f.k.RevokeOrderFlow(f.last, bad, who(10)))
		revoked, err := f.k.revokedPart(f.last, testGenesisDay, who(10).String(), gatewayRole)
		require.NoError(t, err)
		require.Zero(t, revoked)
		debt, err := f.k.rewardDebt(f.last, who(10).String())
		require.NoError(t, err)
		require.Zero(t, debt)
		f.run(testGenesisDay+days+1, testGenesisDay+9)
		f.checkBooks()
		require.Equal(t, before.amount, units(t, f.claim(who(10), 9).Amount))
	}
}
