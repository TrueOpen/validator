package keeper

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/stakebook/types"
)

func (f *fixture) channelOn(payer string, day uint64) string {
	f.t.Helper()
	binding, _, err := f.k.payerBinding(f.ctx, payer)
	require.NoError(f.t, err)
	return channelInForce(binding, day)
}

func TestBindingTakesTwoSteps(t *testing.T) {
	f := newFixture(t)
	a, payer := f.account(1, 0), f.account(2, 0)
	_, err := f.accept(a, payer)
	require.ErrorIs(t, err, types.ErrNoPayerOffer)
	require.Equal(t, applied, f.propose(a, payer).Status)
	require.Equal(t, noop, f.propose(a, payer).Status)
	require.Empty(t, f.channelOn(payer, testDay), "an offer changes nothing")
	_, err = f.accept(payer, a)
	require.ErrorIs(t, err, types.ErrNoPayerOffer, "the channel cannot accept for the payer")

	response, err := f.accept(a, payer)
	require.NoError(t, err)
	require.Equal(t, testDay, response.EffectiveDay, "a payer without a channel starts at once")
	require.Equal(t, a, f.channelOn(payer, testDay))
	response, err = f.accept(a, payer)
	require.NoError(t, err)
	require.Equal(t, noop, response.Status)
	require.Equal(t, noop, f.propose(a, payer).Status, "already bound")
	require.Empty(t, f.slot(a).Proposals)
	require.Len(t, f.slot(a).Payers, 1)

	require.Equal(t, testDay, f.bind(a, a), "a channel may pay for itself")
	f.requireRoundTrip()
}

func TestChangingTheChannelWaitsForTheNextDay(t *testing.T) {
	f := newFixture(t)
	a, b, c, payer := f.account(1, 1_500), f.account(2, 3_000), f.account(3, 0), f.account(4, 0)
	for _, deposit := range []struct {
		owner  string
		amount uint64
	}{{a, 1_500}, {b, 3_000}} {
		_, err := f.deposit(deposit.owner, "", deposit.amount)
		require.NoError(t, err)
	}
	f.bind(a, payer)
	f.propose(c, payer)
	require.Equal(t, testDay+1, f.bind(b, payer))
	owner, reserved := f.reserve(payer, testDay, 1_000)
	require.Equal(t, a, owner)
	require.Equal(t, uint64(100), reserved)
	require.Len(t, f.slot(a).Payers, 1)
	require.Len(t, f.slot(b).Payers, 1)

	// Changing the mind on the same day keeps the channel in force.
	response, err := f.accept(c, payer)
	require.NoError(t, err)
	require.Equal(t, testDay+1, response.EffectiveDay)
	require.Equal(t, a, f.channelOn(payer, testDay))
	require.Equal(t, c, f.channelOn(payer, testDay+1))
	require.Empty(t, f.slot(b).Payers)
	require.Equal(t, testDay, f.bind(a, payer), "back to the channel in force")
	require.Equal(t, a, f.channelOn(payer, testDay+1))
	require.Equal(t, testDay+1, f.bind(b, payer))
	f.requireRoundTrip()

	f.at(testDay+1, 0)
	owner, reserved = f.reserve(payer, testDay+1, 1_000)
	require.Equal(t, b, owner, "the change does not wait for the block step")
	require.Equal(t, uint64(200), reserved)
	f.endBlock()
	binding, _, err := f.k.payerBinding(f.ctx, payer)
	require.NoError(t, err)
	require.Equal(t, types.PayerBinding{PayerAddress: payer, ChannelAddress: b, EffectiveDay: testDay + 1}, binding)
	require.Empty(t, f.slot(a).Payers)
	// The order admitted under the old channel still settles there.
	require.NoError(t, f.k.SettleQuota(f.ctx, a, testDay, 100, 50))
	f.requireRoundTrip()
}

func TestUnbinding(t *testing.T) {
	t.Run("only the two parties", func(t *testing.T) {
		f := newFixture(t)
		a, payer, other := f.account(1, 0), f.account(2, 0), f.account(3, 0)
		f.bind(a, payer)
		_, err := f.unbind(other, a, payer)
		require.ErrorIs(t, err, types.ErrPayerUnauthorized)
		_, err = f.unbind(other, other, payer)
		require.ErrorIs(t, err, types.ErrPayerNotBound)
		require.Equal(t, a, f.channelOn(payer, testDay+1))
	})
	t.Run("offers end one by one", func(t *testing.T) {
		f := newFixture(t)
		a, b, payer := f.account(1, 0), f.account(2, 0), f.account(3, 0)
		f.propose(a, payer)
		f.propose(b, payer)
		_, err := f.unbind(payer, a, payer)
		require.NoError(t, err)
		_, err = f.accept(a, payer)
		require.ErrorIs(t, err, types.ErrNoPayerOffer)
		_, err = f.accept(b, payer)
		require.NoError(t, err)
	})
	for _, byChannel := range []bool{false, true} {
		t.Run(fmt.Sprintf("a binding ends with the day, by channel %t", byChannel), func(t *testing.T) {
			f := newFixture(t)
			a, b, payer := f.account(1, 1_500), f.account(2, 0), f.account(3, 0)
			_, err := f.deposit(a, "", 1_500)
			require.NoError(t, err)
			f.bind(a, payer)
			f.propose(b, payer)
			sender := payer
			if byChannel {
				sender = a
			}
			response, err := f.unbind(sender, a, payer)
			require.NoError(t, err)
			require.Equal(t, applied, response.Status)
			response, err = f.unbind(sender, a, payer)
			require.NoError(t, err)
			require.Equal(t, noop, response.Status)
			owner, reserved := f.reserve(payer, testDay, 10)
			require.Equal(t, a, owner)
			require.Equal(t, uint64(10), reserved)
			require.Len(t, f.slot(a).Payers, 1)
			require.Len(t, f.slot(b).Proposals, 1, "other offers stay")
			f.requireRoundTrip()

			// Leaving first does not get a second quota on the same day.
			accepted, err := f.accept(b, payer)
			require.NoError(t, err)
			require.Equal(t, testDay+1, accepted.EffectiveDay)
			_, err = f.unbind(payer, b, payer)
			require.NoError(t, err)

			f.at(testDay+1, 0)
			owner, _ = f.reserve(payer, testDay+1, 10)
			require.Empty(t, owner)
			query, err := NewQueryServerImpl(f.k).PayerChannel(f.ctx, &types.QueryPayerChannelRequest{PayerAddress: payer})
			require.NoError(t, err)
			require.Nil(t, query.Binding)
			_, err = f.unbind(payer, a, payer)
			require.ErrorIs(t, err, types.ErrPayerNotBound)
			f.endBlock()
			_, found, err := f.k.payerBinding(f.ctx, payer)
			require.NoError(t, err)
			require.False(t, found)
			require.Equal(t, testDay+1, f.bind(b, payer), "a payer without a channel starts at once")
		})
	}
	t.Run("a cancelled change does not restore an ended binding", func(t *testing.T) {
		f := newFixture(t)
		a, b, payer := f.account(1, 0), f.account(2, 0), f.account(3, 0)
		f.bind(a, payer)
		_, err := f.unbind(a, a, payer)
		require.NoError(t, err)
		require.Equal(t, testDay+1, f.bind(b, payer))
		_, err = f.unbind(b, b, payer)
		require.NoError(t, err)
		require.Equal(t, a, f.channelOn(payer, testDay))
		require.Empty(t, f.channelOn(payer, testDay+1))
	})
	t.Run("returning before the day ends", func(t *testing.T) {
		f := newFixture(t)
		a, payer := f.account(1, 0), f.account(2, 0)
		f.bind(a, payer)
		_, err := f.unbind(payer, a, payer)
		require.NoError(t, err)
		require.Equal(t, testDay, f.bind(a, payer))
		require.Equal(t, a, f.channelOn(payer, testDay+1))
		f.requireRoundTrip()
	})
	t.Run("a binding that was never in force", func(t *testing.T) {
		f := newFixture(t)
		a, payer := f.account(1, 0), f.account(2, 0)
		require.NoError(t, f.k.setBinding(f.ctx, types.PayerBinding{PayerAddress: payer, ChannelAddress: a, EffectiveDay: testDay + 3}))
		_, err := f.unbind(a, a, payer)
		require.NoError(t, err)
		_, found, err := f.k.payerBinding(f.ctx, payer)
		require.NoError(t, err)
		require.False(t, found)
	})
}

func TestPayerMessagesCheckAddresses(t *testing.T) {
	f := newFixture(t)
	a := f.account(1, 0)
	_, err := f.msgs.ProposePayer(f.ctx, &types.MsgProposePayer{ChannelAddress: a, PayerAddress: "x"})
	require.ErrorIs(t, err, types.ErrInvalidAddress)
	_, err = f.accept("", a)
	require.ErrorIs(t, err, types.ErrInvalidAddress)
	_, err = f.unbind("", a, a)
	require.ErrorIs(t, err, types.ErrInvalidAddress)
}

func TestChannelListsAreBounded(t *testing.T) {
	f := newFixture(t)
	hub := f.account(0, 0)
	for i := 1; i <= maxChannelQueryRows+3; i++ {
		other := f.account(i, 0)
		f.bind(hub, other)
		f.propose(other, hub)
		f.propose(hub, f.account(1_000+i, 0))
	}
	slot := f.slot(hub)
	require.Len(t, slot.Payers, maxChannelQueryRows)
	require.Len(t, slot.Proposals, maxChannelQueryRows)
	response, err := NewQueryServerImpl(f.k).PayerChannel(f.ctx, &types.QueryPayerChannelRequest{PayerAddress: hub})
	require.NoError(t, err)
	require.Nil(t, response.Binding)
	require.Len(t, response.Proposals, maxChannelQueryRows)
}
