package keeper

import (
	"context"
	"errors"
	"testing"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/stakebook/types"
)

// breakChannelRow overwrites a stored value with bytes that no message decodes from.
func breakChannelRow[K, V any](f *fixture, rows collections.Map[K, V], key K) {
	f.t.Helper()
	raw, err := collections.EncodeKeyWithPrefix(rows.GetPrefix(), rows.KeyCodec(), key)
	require.NoError(f.t, err)
	store := f.ctx.KVStore(f.key)
	require.True(f.t, store.Has(raw))
	store.Set(raw, []byte{0xff})
	_, err = rows.Get(f.ctx, key)
	require.Error(f.t, err)
}

// skippedRows returns the rows reported since the last call.
func (f *fixture) skippedRows() []string {
	rows := []string{}
	for _, event := range f.ctx.EventManager().Events() {
		if event.Type == eventChannelRowSkipped {
			row, _ := event.GetAttribute("row")
			rows = append(rows, row.Value)
		}
	}
	f.ctx = f.ctx.WithEventManager(sdk.NewEventManager())
	return rows
}

// TestBadRowsLeaveThePruneQueue puts a full block of unreadable bindings ahead of
// one that is fine.
func TestBadRowsLeaveThePruneQueue(t *testing.T) {
	f := newFixture(t)
	first, second := f.account(0, 0), f.account(1, 0)
	payers := []string{}
	for i := 0; i <= maxChannelPrunePerBlock; i++ {
		payers = append(payers, f.account(10+i, 0))
		f.bind(first, payers[i])
		require.Equal(t, testDay+1, f.bind(second, payers[i]))
	}
	f.sortByBytes(payers)
	last := payers[maxChannelPrunePerBlock]
	for _, payer := range payers[:maxChannelPrunePerBlock] {
		breakChannelRow(f, f.k.PayerBindings, payer)
	}
	// An unreadable usage row is dropped like any other.
	require.NoError(t, f.k.storeUsage(f.ctx, dayUsage{channel: first, day: testDay - 2, highest: 1}))
	breakChannelRow(f, f.k.ChannelDayUsages, collections.Join(first, testDay-2))
	require.NoError(t, f.k.storeUsage(f.ctx, dayUsage{channel: second, day: testDay - 1, highest: 1}))
	f.skippedRows()

	f.at(testDay+1, 0)
	require.NoError(t, f.k.EndBlocker(f.ctx))
	require.Len(t, f.skippedRows(), maxChannelPrunePerBlock)
	for _, key := range []collections.Pair[string, uint64]{collections.Join(first, testDay-2), collections.Join(second, testDay-1)} {
		kept, err := f.k.ChannelDayUsages.Has(f.ctx, key)
		require.NoError(t, err)
		require.False(t, kept)
	}
	require.NoError(t, f.k.EndBlocker(f.ctx))
	require.Empty(t, f.skippedRows(), "a bad row is tried once")
	binding, found, err := f.k.payerBinding(f.ctx, last)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, second, binding.ChannelAddress)
	require.Empty(t, binding.PreviousChannelAddress)
	queued, err := firstKeys(f.ctx, f.k.PayerSwitches, testDay+1)
	require.NoError(t, err)
	require.Empty(t, queued)
	kept, err := f.k.PayerBindings.Has(f.ctx, payers[0])
	require.NoError(t, err)
	require.True(t, kept, "the bad row itself stays for repair")
}

// TestEachPruneRowIsUndoneOnItsOwn also covers a panic and what a failed row
// wrote.
func TestEachPruneRowIsUndoneOnItsOwn(t *testing.T) {
	f := newFixture(t)
	for i := 0; i < 3; i++ {
		require.NoError(t, f.k.storeUsage(f.ctx, dayUsage{channel: f.account(i, 0), day: testDay + uint64(i), highest: 1}))
	}
	calls := 0
	require.NoError(t, f.k.eachChannelRow(f.ctx, "test", f.k.ChannelUsageDays, testDay+2, func(ctx context.Context, key dayKey) error {
		calls++
		require.NoError(t, f.k.removeUsage(ctx, key.K2(), key.K1()))
		switch key.K1() {
		case testDay:
			return errors.New("bad row")
		case testDay + 1:
			panic("bad row")
		}
		return nil
	}))
	require.Equal(t, 3, calls)
	require.Len(t, f.skippedRows(), 2)
	for i, want := range []bool{true, true, false} {
		kept, err := f.k.ChannelDayUsages.Has(f.ctx, collections.Join(f.account(i, 0), testDay+uint64(i)))
		require.NoError(t, err)
		require.Equal(t, want, kept)
	}
	queued, err := firstKeys(f.ctx, f.k.ChannelUsageDays, testDay+2)
	require.NoError(t, err)
	require.Empty(t, queued)
}

func TestBadEntryDoesNotHoldBackTheOthers(t *testing.T) {
	f := newFixture(t)
	owner := f.account(1, 1_000)
	_, err := f.deposit(owner, "", 1_000)
	require.NoError(t, err)
	for _, amount := range []uint64{100, 200, 300} {
		_, err := f.unbond(owner, amount)
		require.NoError(t, err)
	}
	stake, err := f.k.ChannelStakes.Get(f.ctx, owner)
	require.NoError(t, err)
	stake.Unbonding[1].Amount = shared.Amount{AtomicUnits: "x"}
	stake.Real = shared.Amount{AtomicUnits: "x"} // matured money does not depend on it
	require.NoError(t, f.k.ChannelStakes.Set(f.ctx, owner, stake))
	f.at(testDay+14, 100)
	f.skippedRows()

	response := f.withdraw(owner)
	require.Equal(t, shared.NewAmount(400), response.Amount)
	require.Equal(t, uint32(2), response.Entries)
	require.Equal(t, uint64(400), f.balance(owner))
	require.Equal(t, []string{owner + "/2"}, f.skippedRows())
	stake, err = f.k.ChannelStakes.Get(f.ctx, owner)
	require.NoError(t, err)
	require.Len(t, stake.Unbonding, 1)
	require.Equal(t, uint64(2), stake.Unbonding[0].Id)

	_, err = f.msgs.WithdrawUnbonded(f.ctx, &types.MsgWithdrawUnbonded{OwnerAddress: owner})
	require.ErrorContains(t, err, "unbonding entry 2", "the owner learns why nothing is paid")
	require.Equal(t, uint64(400), f.balance(owner))
}

// TestUnbondedSourcesArePaidApart breaks one source at a time.
func TestUnbondedSourcesArePaidApart(t *testing.T) {
	bad := errors.New("bad row")
	for name, tc := range map[string]struct {
		channel, operator error
		short             bool // the operator's sum is more than the module holds
		paid              uint64
		skipped           int
	}{
		"both":                 {paid: 150},
		"channel fails":        {channel: bad, paid: 50, skipped: 1},
		"operator fails":       {operator: bad, paid: 100, skipped: 1},
		"operator not there":   {operator: types.ErrNotImplemented, paid: 100},
		"operator is not held": {short: true, paid: 100, skipped: 1},
		"both fail":            {channel: bad, operator: bad, skipped: 2},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			owner := f.account(1, 0)
			raw, err := f.k.addressCodec.StringToBytes(owner)
			require.NoError(t, err)
			f.host.balances[string(moduleAddress(types.ModuleName))] = 150
			before := f.store()
			source := func(id, amount uint64, err error) func(context.Context) (uint64, uint32, error) {
				return func(ctx context.Context) (uint64, uint32, error) {
					require.NoError(t, f.k.ChannelUnbondQueue.Set(ctx, collections.Join(uint64(1), id), owner))
					return amount, 1, err
				}
			}
			operatorAmount := uint64(50)
			if tc.short {
				operatorAmount = 51
			}
			total, entries, err := f.k.payUnbonded(f.ctx, raw, []unbondedSource{
				{"channel", source(1, 100, tc.channel)}, {"operator", source(2, operatorAmount, tc.operator)},
			})
			if tc.paid == 0 {
				require.ErrorIs(t, err, bad)
				require.Equal(t, before, f.store())
			} else {
				require.NoError(t, err)
				require.Equal(t, int(entries), len(f.store())-len(before), "a failed source writes nothing")
			}
			require.Equal(t, tc.paid, total)
			require.Equal(t, tc.paid, f.balance(owner))
			require.Len(t, f.skippedRows(), tc.skipped)
		})
	}
}
