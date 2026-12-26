package keeper

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/emission/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

func TestRevokedFlowOfAnOpenDayLeavesNoTrace(t *testing.T) {
	f := newLedger(t)
	f.block(testGenesisDay)
	kept, revoked := f.order(1, 10, 20, 1_000*to1), f.order(1, 10, 20, 70*to1)
	f.send(kept)
	want := exported(t, f)
	f.send(revoked)
	require.NoError(t, f.k.Whitelist.Remove(f.last, modelKey(testModel(1), 1)))
	require.NoError(t, f.k.RevokeOrderFlow(f.last, revoked))
	require.NoError(t, f.k.Whitelist.Set(f.last, modelKey(testModel(1), 1), ledgerGenesis().Whitelist[0]))
	require.Equal(t, want, exported(t, f))

	// More than was recorded writes nothing.
	require.ErrorIs(t, f.k.RevokeOrderFlow(f.last, f.order(1, 10, 20, 1_001*to1)), types.ErrInvalidRequest)
	withChecker := kept
	withChecker.CheckerFees = []types.CheckerFee{{Checker: who(30), Amount: 1}}
	require.ErrorIs(t, f.k.RevokeOrderFlow(f.last, withChecker), types.ErrInvalidRequest)
	unknown := kept
	unknown.Day--
	require.ErrorIs(t, f.k.RevokeOrderFlow(f.last, unknown), types.ErrDayNotFound)
	require.Equal(t, want, exported(t, f))
	f.bank.disabled = true
	require.ErrorIs(t, f.k.RevokeOrderFlow(f.last, kept), types.ErrDisabled)
}

// TestRevokedFlowOfAClosedDayIsCollected revokes one order before the day
// matures and one after it was paid.
func TestRevokedFlowOfAClosedDayIsCollected(t *testing.T) {
	f := newLedger(t)
	f.block(testGenesisDay)
	first, second := f.order(1, 10, 20, 100*to1), f.order(1, 10, 20, 300*to1)
	f.send(first)
	f.send(second)
	f.send(f.order(1, 11, 21, 400*to1))
	f.block(testGenesisDay + 1)
	f.send(f.order(1, 10, 20, 100*to1))
	require.NoError(t, f.k.RevokeOrderFlow(f.last, first))
	f.run(testGenesisDay+2, testGenesisDay+7)
	f.checkBooks()

	// 800 of flow: the GPU pool is 232, the gateway pool 16.
	require.Equal(t, uint64(116*to1), units(t, f.claim(who(21), 1).Amount), "the others get what they had")
	require.Equal(t, uint64((116-29)*to1), units(t, f.claim(who(20), 1).Amount))
	require.Equal(t, uint64((8-2)*to1), units(t, f.claim(who(10), 1).Amount))
	require.NoError(t, f.k.RevokeOrderFlow(f.last, second))
	debt, err := f.k.rewardDebt(f.last, who(20).String())
	require.NoError(t, err)
	require.Equal(t, uint64(87*to1), debt)

	f.block(testGenesisDay + 8)
	f.checkBooks()
	require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_NOOP, f.claim(who(20), 9).Status)
	debt, err = f.k.rewardDebt(f.last, who(20).String())
	require.NoError(t, err)
	require.Equal(t, uint64((87-29)*to1), debt, "what the next reward did not cover stays owed")
	vault, err := f.k.OverflowVault.Get(f.last)
	require.NoError(t, err)
	// Revoked: 29+2 at once, 29+2 of the next day; without validators their part
	// of 48 and 6 is unowned.
	require.Equal(t, uint64((31+31+16+2)*to1), units(t, vault.Balance))
}
