package keeper

import (
	"fmt"
	"math/rand"
	"testing"

	"github.com/stretchr/testify/require"
)

func (f *operatorFixture) slashOwnStakeOnly() {
	params, err := f.k.Params.Get(f.ctx)
	require.NoError(f, err)
	params.ValidatorSlashOwnStakeOnly = true
	require.NoError(f, params.Validate())
	require.NoError(f, f.k.Params.Set(f.ctx, params))
}

func TestOwnStakeSlashLeavesTheDelegators(t *testing.T) {
	f := newOperatorFixture(t)
	f.slashOwnStakeOnly()
	f.validator(1, 1_000)
	f.lend(1, 100)
	require.NoError(t, f.delegate(2, 1, 9_000))
	require.NoError(t, f.delegate(3, 1, 1_000))
	fault := f.now() - 1
	require.NoError(t, f.undelegate(3, 1, 400))
	_, _, err := f.k.requestOperatorUnbond(f.ctx, opAddr(1), opValidator, 400)
	require.NoError(t, err)

	// 20% of 600 + 400 + 100.
	require.Equal(t, uint64(220), f.slash(1, 2_000, fault))
	require.Equal(t, uint64(380), f.book(1).real)
	// All of the rest: 380 real, 400 unbonding, 100 bootstrap.
	require.Equal(t, uint64(880), f.slash(1, 10_000, fault))
	book := f.book(1)
	require.Zero(t, book.real+book.bootstrap)
	require.Empty(t, book.row.Unbonding)
	require.Equal(t, uint64(9_600), book.delegated)
	require.Equal(t, uint64(9_000), f.value(2, 1))
	require.Equal(t, uint64(600), f.value(3, 1))
	pending, err := f.k.anySlashJob(f.ctx)
	require.NoError(t, err)
	require.False(t, pending, "nobody who left is charged later")
	require.Equal(t, uint64(1_000), f.host.fund)
	require.Zero(t, f.slash(1, 10_000, fault), "nothing is left to take")
	f.check()
	f.pass(21 * opDay)
	f.endBlock()
	require.Equal(t, uint64(400), f.withdraw(3))
}

func TestOwnStakeSlashNeverReachesADelegator(t *testing.T) {
	for seed := range int64(300) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			r := rand.New(rand.NewSource(seed))
			f := newOperatorFixture(t)
			f.slashOwnStakeOnly()
			own := uint64(100 + r.Intn(2_000))
			f.validator(1, own)
			delegated := uint64(1 + r.Intn(9*int(own))) // up to ten times the own stake is allowed
			require.NoError(t, f.delegate(2, 1, delegated))
			for range 4 {
				bps := uint32(1 + r.Intn(10_000))
				require.Equal(t, own*uint64(bps)/10_000, f.slash(1, bps, f.now()))
				own -= own * uint64(bps) / 10_000
				require.Equal(t, delegated, f.value(2, 1))
			}
			f.check()
		})
	}
}
