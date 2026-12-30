package keeper_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/hub/keeper"
	"github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// exitViewStub blocks what x/task says cannot leave.
type exitViewStub struct {
	settlementViewStub
	fault, unpaid string
	asked         *[]bool
}

func (s exitViewStub) WorkerExitBlocked(_ context.Context, _ string, leaves bool) (string, error) {
	*s.asked = append(*s.asked, leaves)
	if s.fault != "" || !leaves {
		return s.fault, nil
	}
	return s.unpaid, nil
}

// A request to take out bond is refused with the reason when it is made, and changes
// nothing. All of it needs more than a part.
func TestUnstakeAsksWhatIsStillOpen(t *testing.T) {
	f, operator := quotaFixture(t, nil)
	bond, err := f.keeper.GetServiceBondState(f.ctx, operator)
	require.NoError(t, err)
	var asked []bool
	unstake := func(fault, unpaid string, amount uint64) error {
		view := exitViewStub{fault: fault, unpaid: unpaid, asked: &asked}
		_, err := keeper.NewMsgServerImpl(f.keeper, types.MsgServerDependencies{WorkerSettlementView: view}).BeginServiceUnstake(
			heightCtx(f, quotaTestHeight), &types.MsgBeginServiceUnstake{OperatorAddress: operator, Amount: shared.NewAmount(amount)})
		return err
	}
	for _, amount := range []uint64{testServiceBondMinInitial, bond.ActiveBond} {
		err := unstake("its pay is frozen", "", amount)
		require.ErrorIs(t, err, types.ErrPendingResponsibility)
		require.ErrorContains(t, err, "its pay is frozen")
	}
	require.ErrorContains(t, unstake("", "it has orders that are not paid", bond.ActiveBond), "it has orders that are not paid")
	after, err := f.keeper.GetServiceBondState(f.ctx, operator)
	require.NoError(t, err)
	require.Equal(t, bond, after)
	require.NoError(t, unstake("", "it has orders that are not paid", testServiceBondMinInitial))
	require.NoError(t, unstake("", "", bond.ActiveBond-testServiceBondMinInitial))
	require.Equal(t, []bool{false, true, true, false, true}, asked)
}
