package keeper

import (
	"context"
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/stakebook/types"
)

type mixBank struct{ *bootstrapFakeBase }

func (b mixBank) SendCoinsFromAccountToModule(_ context.Context, _ sdk.AccAddress, to string, coins sdk.Coins) error {
	b.modules[to] += coins.AmountOf(shared.NativeDenom).Uint64()
	return nil
}

// A deposit onto bootstrap funds, through the message server, in each role.
func TestMixDepositOntoBootstrap(t *testing.T) {
	for _, role := range []uint32{roleChannel, roleGateway, roleValidator} {
		f := newBootstrapFixture(t)
		f.k.bankKeeper = mixBank{f.hub.bootstrapFakeBase}
		f.k.SetVotingReaders(&fakeHost{}, &fakeHost{})
		holder := bootstrapHolder(1)
		f.lend(t, holder, role, 100, bootstrapStart+30)
		for _, step := range []struct{ amount, real, left, replaced uint64 }{{40, 40, 60, 40}, {100, 140, 0, 60}, {5, 145, 0, 0}} {
			res, err := NewMsgServerImpl(f.k).DepositRealStake(f.ctx, &types.MsgDepositRealStake{
				DepositorAddress: f.address(t, holder), Role: types.StakeRole(role), Amount: shared.NewAmount(step.amount),
			})
			require.NoError(t, err, "role %d", role)
			require.Equal(t, shared.NewAmount(step.real), res.Real)
			require.Equal(t, shared.NewAmount(step.left), res.Bootstrap)
			require.Equal(t, shared.NewAmount(step.replaced), res.BootstrapReplaced)
			require.Equal(t, step.left, f.held(t, holder, role))
			require.NoError(t, f.k.EnsureBootstrapInvariant(f.ctx))
		}
		require.Equal(t, uint64(145), f.hub.modules[types.ModuleName])
	}
}
