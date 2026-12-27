package keeper

import (
	"math/rand"
	"testing"

	"github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/TrueOpen/node/x/custody/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

func TestADisabledChainWritesNothing(t *testing.T) {
	f := newFixture(t)
	p := f.transfer(0, 1)
	due := f.pass(f.transfer(0, dailyLimit+1))
	f.host.enabled = false
	before := dump(f.ctx, f.key)
	for name, tc := range actionCases(f) {
		_, err := f.send(tc.content)
		require.ErrorIs(t, err, types.ErrDisabled, name)
	}
	member := f.members[1]
	for name, call := range map[string]func() error{
		"transfer": func() error {
			_, err := f.msg.CustodyTransfer(f.ctx, &types.MsgCustodyTransfer{MemberAddress: member, CustodyId: 1})
			return err
		},
		"members": func() error {
			_, err := f.msg.CustodySetMembers(f.ctx, &types.MsgCustodySetMembers{MemberAddress: member, CustodyId: 1})
			return err
		},
		"limits": func() error {
			_, err := f.msg.CustodySetLimits(f.ctx, &types.MsgCustodySetLimits{MemberAddress: member, CustodyId: 1})
			return err
		},
		"approve": func() error { _, err := f.approve(member, p); return err },
		"cancel":  func() error { _, err := f.cancel(member, p.Id); return err },
		"hot": func() error {
			_, err := f.msg.CustodyHotWithdraw(f.ctx, &types.MsgCustodyHotWithdraw{HotOperatorAddress: f.hot, CustodyId: 1})
			return err
		},
	} {
		require.ErrorIs(t, call(), types.ErrDisabled, name)
	}
	f.at(delaySeconds)
	f.endBlock()
	require.Equal(t, waiting, f.get(due.Id).Status)
	// Another denom, as on a chain that settles in uusdc.
	gas := f.ctx.GasMeter().GasConsumed()
	_, err := f.k.BookTransfer(f.ctx, f.self, f.self, sdk.NewCoins(sdk.NewInt64Coin("uusdc", 5)))
	require.NoError(t, err)
	require.Equal(t, gas, f.ctx.GasMeter().GasConsumed(), "no gas, so old blocks keep their result")
	require.Equal(t, before, dump(f.ctx, f.key))
}

// TestExportAndImportKeepEveryRow compares the whole store, so the rebuilt
// indexes and queues are covered too, and then continues on the copy.
func TestExportAndImportKeepEveryRow(t *testing.T) {
	f := newFixture(t)
	collecting := f.transfer(0, 1)
	delayed := f.pass(f.transfer(1, dailyLimit+1))
	f.pass(f.transfer(2, 5))
	_, err := f.cancel(f.members[0], f.transfer(3, 5).Id)
	require.NoError(t, err)
	removal := f.setMembers(4, 2, f.members[:3]...)
	_, err = f.cancel(f.members[1], removal.Id)
	require.NoError(t, err)
	_, err = f.msg.CustodyHotWithdraw(f.ctx, &types.MsgCustodyHotWithdraw{HotOperatorAddress: f.hot, CustodyId: 1, RecipientAddress: f.to, Amount: shared.NewAmount(3)})
	require.NoError(t, err)

	cdc := codec.NewProtoCodec(codectypes.NewInterfaceRegistry())
	exported, err := f.k.ExportGenesis(f.ctx)
	require.NoError(t, err)
	raw := cdc.MustMarshalJSON(exported)
	var decoded types.GenesisState
	cdc.MustUnmarshalJSON(raw, &decoded)

	copied := emptyFixture(t)
	require.NoError(t, copied.k.InitGenesis(copied.ctx, decoded))
	require.Equal(t, dump(f.ctx, f.key), dump(copied.ctx, copied.key))
	again, err := copied.k.ExportGenesis(copied.ctx)
	require.NoError(t, err)
	require.Equal(t, raw, cdc.MustMarshalJSON(again))

	copied.host.set(copied.ctx, copied.self, startBalance)
	require.Equal(t, executed, copied.pass(collecting).Status)
	copied.at(delaySeconds)
	copied.endBlock()
	require.Equal(t, executed, copied.get(delayed.Id).Status)
	copied.at(lifetimeSeconds)
	copied.endBlock()
	require.Equal(t, expired, copied.get(removal.Id).Status)
}

func TestInitGenesisRefusesDuplicateRows(t *testing.T) {
	exported := func() types.GenesisState {
		f := newFixture(t)
		f.pass(f.transfer(0, 1))
		gs, err := f.k.ExportGenesis(f.ctx)
		require.NoError(t, err)
		return *gs
	}
	for name, mutate := range map[string]func(*types.GenesisState){
		"proposal": func(gs *types.GenesisState) { gs.Proposals = append(gs.Proposals, gs.Proposals[0]) },
		"usage":    func(gs *types.GenesisState) { gs.DayUsages = append(gs.DayUsages, gs.DayUsages[0]) },
		"totals":   func(gs *types.GenesisState) { gs.Totals = append(gs.Totals, gs.Totals[0]) },
	} {
		gs := exported()
		mutate(&gs)
		target := emptyFixture(t)
		require.ErrorContains(t, target.k.InitGenesis(target.ctx, gs), "duplicate key", name)
	}
}

// TestPlainTransfersAreBooked sends to and between custody accounts without any
// custody message.
func TestPlainTransfersAreBooked(t *testing.T) {
	f := newFixture(t)
	stranger := sdk.MustAccAddressFromBech32(addressOf(0x60))
	f.host.set(f.ctx, stranger, 500)
	coins := func(amount int64) sdk.Coins { return sdk.NewCoins(sdk.NewInt64Coin(shared.NativeDenom, amount)) }
	require.NoError(t, f.host.SendCoins(f.ctx, stranger, f.self, coins(200)))
	require.NoError(t, f.host.SendCoins(f.ctx, stranger, sdk.MustAccAddressFromBech32(f.to), coins(1)))
	totals, err := f.k.totals(f.ctx, 1)
	require.NoError(t, err)
	require.Equal(t, shared.NewAmount(startBalance+200), totals.Received)
	require.Equal(t, shared.NewAmount(0), totals.Paid)
	require.NoError(t, f.k.CheckTotals(f.ctx))

	// Coins that appear some other way are reported and block nothing.
	f.host.set(f.ctx, f.self, startBalance+200+7)
	require.ErrorContains(t, f.k.CheckTotals(f.ctx), "custody 1 holds 1000207 but its totals say 1000200")
	require.Equal(t, executed, f.pass(f.transfer(0, 9)).Status)
}

// TestRandomOperationsConserveFunds mixes every operation that moves coins with
// approvals, cancellations and time, and checks the rules after each step.
func TestRandomOperationsConserveFunds(t *testing.T) {
	for seed := range int64(20) {
		rng := rand.New(rand.NewSource(seed))
		f := newFixture(t)
		stranger := addressOf(0x60)
		f.host.set(f.ctx, sdk.MustAccAddressFromBech32(stranger), startBalance)
		now, hotToday, day := uint64(0), uint64(0), uint64(0)
		for range 300 {
			next, err := f.k.NextProposalID.Get(f.ctx)
			require.NoError(t, err)
			member := f.members[rng.Intn(5)]
			// Like baseapp, a failed message leaves nothing behind.
			parent := f.ctx
			cached, write := parent.CacheContext()
			f.ctx = cached
			err = nil
			switch action := rng.Intn(7); action {
			case 0:
				_, err = f.msg.CustodyTransfer(f.ctx, &types.MsgCustodyTransfer{MemberAddress: member, CustodyId: 1, RecipientAddress: f.to, Amount: shared.NewAmount(uint64(rng.Intn(2000)))})
			case 1, 2, 3:
				if next > 1 {
					_, err = f.approve(member, f.get(1+uint64(rng.Int63n(int64(next-1)))))
				}
			case 4:
				if next > 1 && rng.Intn(4) == 0 {
					_, err = f.cancel(member, 1+uint64(rng.Int63n(int64(next-1))))
				}
			case 5:
				amount := uint64(1 + rng.Intn(60))
				_, err = f.msg.CustodyHotWithdraw(f.ctx, &types.MsgCustodyHotWithdraw{HotOperatorAddress: f.hot, CustodyId: 1, RecipientAddress: f.to, Amount: shared.NewAmount(amount)})
				if err == nil {
					hotToday += amount
				}
			case 6:
				err = f.host.SendCoins(f.ctx, sdk.MustAccAddressFromBech32(stranger), f.self, sdk.NewCoins(sdk.NewInt64Coin(shared.NativeDenom, int64(1+rng.Intn(5000)))))
			}
			f.ctx = parent
			if err == nil {
				write()
			}
			now += uint64(rng.Intn(secondsPerDay / 4))
			f.endBlock()
			require.LessOrEqual(t, hotToday, hotLimit)
			f.at(now)
			if now/secondsPerDay != day {
				day, hotToday = now/secondsPerDay, 0
			}
			require.NoError(t, f.k.CheckTotals(f.ctx))
			require.Equal(t, 2*startBalance, f.balance(f.self.String())+f.balance(f.to)+f.balance(stranger))
		}
		paid := uint64(0)
		usages, err := f.k.ExportGenesis(f.ctx)
		require.NoError(t, err)
		require.NoError(t, usages.Validate())
		for _, usage := range usages.DayUsages {
			for _, amount := range []shared.Amount{usage.NormalUsed, usage.HotUsed} {
				value, err := shared.ParseAmount(amount)
				require.NoError(t, err)
				paid += value
			}
		}
		require.Equal(t, shared.NewAmount(paid), usages.Totals[0].Paid)
		require.Equal(t, paid, f.balance(f.to))
	}
}

func TestQueries(t *testing.T) {
	f := newFixture(t)
	f.pass(f.transfer(0, 9))
	view, err := f.query.Custody(f.ctx, &types.QueryCustodyRequest{CustodyId: 1})
	require.NoError(t, err)
	require.Equal(t, shared.NewAmount(startBalance-9), view.Custody.Balance)
	require.Equal(t, shared.NewAmount(9), view.Custody.DayUsage.NormalUsed)
	require.Equal(t, shared.NewAmount(9), view.Custody.Totals.Paid)
	f.at(secondsPerDay)
	all, err := f.query.Custodies(f.ctx, &types.QueryCustodiesRequest{})
	require.NoError(t, err)
	require.Len(t, all.Custodies, 1)
	require.Equal(t, shared.NewAmount(0), all.Custodies[0].DayUsage.NormalUsed, "today's row")
	_, err = f.query.Custody(f.ctx, &types.QueryCustodyRequest{CustodyId: 2})
	require.Equal(t, codes.NotFound, status.Code(err))
	_, err = f.query.CustodyProposal(f.ctx, &types.QueryCustodyProposalRequest{ProposalId: 2})
	require.Equal(t, codes.NotFound, status.Code(err))
	one, err := f.query.CustodyProposal(f.ctx, &types.QueryCustodyProposalRequest{ProposalId: 1})
	require.NoError(t, err)
	require.Equal(t, executed, one.Proposal.Status)

	for i := range 6 {
		f.transfer(i%5, 1) // ids 2-7
	}
	for _, custodyID := range []uint64{0, 1} {
		ids, start := []uint64{}, uint64(0)
		for {
			page, err := f.query.CustodyProposals(f.ctx, &types.QueryCustodyProposalsRequest{CustodyId: custodyID, StartBefore: start, Limit: 3})
			require.NoError(t, err)
			for _, p := range page.Proposals {
				ids = append(ids, p.Id)
			}
			if start = page.Next; start == 0 {
				break
			}
		}
		require.Equal(t, []uint64{7, 6, 5, 4, 3, 2, 1}, ids)
		full, err := f.query.CustodyProposals(f.ctx, &types.QueryCustodyProposalsRequest{CustodyId: custodyID, Limit: 7})
		require.NoError(t, err)
		require.Zero(t, full.Next, "nothing follows")
		done, err := f.query.CustodyProposals(f.ctx, &types.QueryCustodyProposalsRequest{CustodyId: custodyID, Status: executed})
		require.NoError(t, err)
		require.Len(t, done.Proposals, 1)
	}
	empty, err := f.query.CustodyProposals(f.ctx, &types.QueryCustodyProposalsRequest{CustodyId: 2})
	require.NoError(t, err)
	require.Empty(t, empty.Proposals)
	_, err = f.query.CustodyProposals(f.ctx, &types.QueryCustodyProposalsRequest{Limit: maxProposalPage + 1})
	require.Equal(t, codes.InvalidArgument, status.Code(err))
}

func TestASeatMayNeedAnAction(t *testing.T) {
	f := newFixture(t, func(c *types.Custody) { c.AllowedActions = []types.CustodyActionKind{1} })
	ctx := f.ctx.WithChainID("trueopen-1")
	custody, err := f.k.Custodies.Get(ctx, 1)
	require.NoError(t, err)
	custody.MemberAddresses, custody.Threshold = make([]string, 5), 3
	require.NoError(t, f.k.Custodies.Set(ctx, 1, custody))
	require.NoError(t, f.k.CheckSeat(ctx, custody.Address, 1))
	require.ErrorIs(t, f.k.CheckSeat(ctx, custody.Address, 1, 9), types.ErrActionNotAllowed)
	require.NoError(t, f.k.CheckSeat(f.ctx, "", 9), "another chain takes any address")
}
