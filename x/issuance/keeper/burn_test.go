package keeper

import (
	"fmt"
	"testing"

	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/TrueOpen/node/x/issuance/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

func TestABurnIsRecorded(t *testing.T) {
	f := newFixture(t)
	f.mustMint(f.alice, 100, "IN-1")
	f.at(day + 5)
	require.Equal(t, uint64(1), f.mustBurn(f.alice, 30, out(1)))
	require.Equal(t, uint64(70), f.balance(f.alice))
	require.Equal(t, uint64(70), f.host.read(f.ctx, supplyKey))
	require.Zero(t, f.host.read(f.ctx, moduleAcc))
	response, err := f.query.Burn(f.ctx, &types.QueryBurnRequest{Sequence: 1})
	require.NoError(t, err)
	require.Equal(t, types.BurnRecord{
		Sequence: 1, BurnerAddress: f.alice, Amount: shared.NewAmount(30), WithdrawalReference: out(1),
		Height: 11, Time: (startDay+1)*day + 5,
	}, response.Burn)
	require.Equal(t, 1, f.events("EventBurned"))
}

func TestABurnThatIsRefused(t *testing.T) {
	f := newFixture(t)
	f.mustMint(f.alice, 100, "IN-1")
	f.mustMint(f.bob, 100, "IN-2")
	f.mustBurn(f.alice, 10, out(1))
	for name, tc := range map[string]struct {
		amount    uint64
		reference string
		want      error
	}{
		"nothing":                 {0, out(2), types.ErrInvalidBurn},
		"below the least amount":  {minBurn - 1, out(2), types.ErrInvalidBurn},
		"more than the balance":   {91, out(2), sdkerrors.ErrInsufficientFunds},
		"no reference":            {10, "", types.ErrInvalidBurn},
		"a reference used before": {10, out(1), types.ErrWithdrawalUsed},
		"a hash":                  {10, fmt.Sprintf("%064d", 1), types.ErrInvalidBurn},
		"no UUID":                 {10, "OUT-2", types.ErrInvalidBurn},
	} {
		_, err := f.burn(f.alice, tc.amount, tc.reference)
		require.ErrorIs(t, err, tc.want, name)
	}
	require.Equal(t, uint64(1), f.totals().BurnCount)
	require.Equal(t, uint64(2), f.mustBurn(f.bob, 10, out(1)), "another holder cannot take a reference away")
	require.Equal(t, uint64(3), f.mustBurn(f.alice, minBurn, out(2)))

	params := testParams()
	params.MinBurnAmount = shared.NewAmount(0)
	require.NoError(t, f.k.SetParamsFor(f.ctx, 1, 1, params))
	_, err := f.burn(f.alice, 0, out(3))
	require.ErrorIs(t, err, types.ErrInvalidBurn, "0 is never an amount")
}

func TestTheQueriesOfTheBurns(t *testing.T) {
	f := newFixture(t)
	f.mustMint(f.alice, 100, "IN-1")
	f.mustMint(f.bob, 100, "IN-2")
	f.at(day - 1)
	f.mustBurn(f.alice, 5, out(1)) // 1
	f.mustBurn(f.bob, 5, out(2))   // 2
	f.at(day)
	f.mustBurn(f.alice, 5, out(3)) // 3
	f.mustBurn(f.alice, 5, out(4)) // 4

	sequences := func(burns []types.BurnRecord) []uint64 {
		var got []uint64
		for _, burn := range burns {
			got = append(got, burn.Sequence)
		}
		return got
	}
	all, err := f.query.Burns(f.ctx, &types.QueryBurnsRequest{Limit: 3})
	require.NoError(t, err)
	require.Equal(t, []uint64{1, 2, 3}, sequences(all.Burns))
	require.Equal(t, uint64(3), all.Next)
	all, err = f.query.Burns(f.ctx, &types.QueryBurnsRequest{StartAfter: all.Next, Limit: 1})
	require.NoError(t, err)
	require.Equal(t, []uint64{4}, sequences(all.Burns))
	require.Zero(t, all.Next, "a full page that is the last one")

	mine, err := f.query.BurnsByAddress(f.ctx, &types.QueryBurnsByAddressRequest{BurnerAddress: f.alice, StartAfter: 1, Limit: 1})
	require.NoError(t, err)
	require.Equal(t, []uint64{3}, sequences(mine.Burns))
	require.Equal(t, uint64(3), mine.Next)
	mine, err = f.query.BurnsByAddress(f.ctx, &types.QueryBurnsByAddressRequest{BurnerAddress: f.alice})
	require.NoError(t, err)
	require.Equal(t, []uint64{1, 3, 4}, sequences(mine.Burns))

	for number, want := range map[uint64][]uint64{startDay - 1: nil, startDay: {1, 2}, startDay + 1: {3, 4}, startDay + 2: nil} {
		byDay, err := f.query.BurnsByDay(f.ctx, &types.QueryBurnsByDayRequest{Day: number})
		require.NoError(t, err)
		require.Equal(t, want, sequences(byDay.Burns))
	}

	for _, sequence := range []uint64{1, 2} {
		who, reference := f.alice, out(1)
		if sequence == 2 {
			who, reference = f.bob, out(2)
		}
		found, err := f.query.BurnByReference(f.ctx, &types.QueryBurnByReferenceRequest{BurnerAddress: who, WithdrawalReference: reference})
		require.NoError(t, err)
		require.Equal(t, sequence, found.Burn.Sequence)
	}
	_, err = f.query.BurnByReference(f.ctx, &types.QueryBurnByReferenceRequest{BurnerAddress: f.bob, WithdrawalReference: out(1)})
	require.Equal(t, codes.NotFound, status.Code(err), "the reference of another address")

	mints, err := f.query.Mints(f.ctx, &types.QueryMintsRequest{Limit: 1})
	require.NoError(t, err)
	require.Len(t, mints.Mints, 1)
	require.Equal(t, uint64(1), mints.Next)
	mint, err := f.query.Mint(f.ctx, &types.QueryMintRequest{DepositReference: "IN-2"})
	require.NoError(t, err)
	require.Equal(t, f.bob, mint.Mint.RecipientAddress)

	_, err = f.query.Mint(f.ctx, &types.QueryMintRequest{DepositReference: "IN-3"})
	require.Equal(t, codes.NotFound, status.Code(err))
	_, err = f.query.Burn(f.ctx, &types.QueryBurnRequest{Sequence: 5})
	require.Equal(t, codes.NotFound, status.Code(err))
	_, err = f.query.Burns(f.ctx, &types.QueryBurnsRequest{Limit: maxPage + 1})
	require.Equal(t, codes.InvalidArgument, status.Code(err))
	_, err = f.query.BurnsByAddress(f.ctx, &types.QueryBurnsByAddressRequest{BurnerAddress: "x"})
	require.Equal(t, codes.InvalidArgument, status.Code(err))

	state, err := f.query.Status(f.ctx, nil)
	require.NoError(t, err)
	require.True(t, state.Balanced)
	require.Equal(t, shared.NewAmount(180), state.Supply)
	require.Equal(t, types.IssuanceDayUsage{Day: startDay + 1, Amount: shared.NewAmount(0)}, state.DayUsage)
}
