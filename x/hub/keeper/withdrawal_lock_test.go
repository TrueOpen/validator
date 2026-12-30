package keeper_test

import (
	"context"
	"math/rand"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/hub/keeper"
	"github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

type lockViewStub struct {
	settlementViewStub
	locked  uint64
	blocked bool
}

func (s lockViewStub) WorkerWithdrawalLock(context.Context, string) (uint64, bool, error) {
	return s.locked, s.blocked, nil
}

// A pending penalty that keeps only its amount lets the rest of the bond go, also out
// of the middle of an unbonding row, and what stays can still be slashed or withdrawn.
func TestWithdrawalKeepsTheAmountOfAPendingPenalty(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for i := 0; i < 40; i++ {
		f, operator := quotaFixture(t, func(p *types.ServiceParamsV1) { p.UnbondRequiresNoOpenTasks = true })
		bond, err := f.keeper.GetServiceBondState(f.ctx, operator)
		require.NoError(t, err)
		own := bond.ActiveBond
		unstakeForTest(t, f, operator, 2*testServiceBondMinInitial, quotaTestHeight)
		second := unstakeForTest(t, f, operator, own-2*testServiceBondMinInitial, quotaTestHeight+1)
		locked := uint64(r.Int63n(int64(own + own/4)))
		at := second.MatureHeight
		withdraw := func(view types.WorkerSettlementView) (*types.MsgWithdrawServiceUnbondedResponse, error) {
			return keeper.NewMsgServerImpl(f.keeper, types.MsgServerDependencies{WorkerSettlementView: view}).WithdrawServiceUnbonded(heightCtx(f, at), &types.MsgWithdrawServiceUnbonded{
				OperatorAddress: operator,
				Locator:         types.UnbondingLocatorV1{Locator: &types.UnbondingLocatorV1_Batch{Batch: &shared.BatchV1{MaxItems: 10}}},
			})
		}
		// Nothing leaves before the unbonding time, whatever the penalties let go.
		at = quotaTestHeight + 2
		untouched := f.bank.accountBalance(operator)
		early, err := withdraw(lockViewStub{})
		require.NoError(t, err)
		require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_NOOP, early.Status)
		require.Equal(t, untouched, f.bank.accountBalance(operator))
		at = second.MatureHeight

		_, err = withdraw(lockViewStub{blocked: true})
		require.ErrorIs(t, err, types.ErrPendingResponsibility)

		before := f.bank.accountBalance(operator)
		response, err := withdraw(lockViewStub{locked: locked})
		free := own - min(own, locked)
		if free == 0 {
			require.ErrorIs(t, err, types.ErrPendingResponsibility)
		} else {
			require.NoError(t, err)
			require.Equal(t, shared.NewAmount(free), response.WithdrawnAmount)
		}
		require.Equal(t, free, f.bank.accountBalance(operator)-before)
		bond, err = f.keeper.GetServiceBondState(f.ctx, operator)
		require.NoError(t, err)
		require.Equal(t, own-free, bond.ActiveBond+bond.PendingUnbondingTotal)
		if own != free {
			_, err = withdraw(lockViewStub{locked: locked})
			require.ErrorIs(t, err, types.ErrPendingResponsibility, "nothing more")
			exported, err := f.keeper.ExportGenesis(f.ctx)
			require.NoError(t, err)
			require.NoError(t, exported.Validate())
			// Decided, the rest leaves as well.
			_, err = withdraw(lockViewStub{})
			require.NoError(t, err)
		}
		require.Equal(t, own, f.bank.accountBalance(operator)-before)
	}
}
