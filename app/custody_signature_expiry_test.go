package app

import (
	"testing"
	"time"

	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	"github.com/stretchr/testify/require"

	custodytypes "github.com/TrueOpen/node/x/custody/types"
	issuancetypes "github.com/TrueOpen/node/x/issuance/types"
)

func TestACustodySignatureEndsWithItsMemo(t *testing.T) {
	c := newIssuanceChain(t)
	now := time.Date(2027, 1, 8, 8, 30, 0, 0, time.UTC)
	check := func(memo string, at time.Time, msgs ...sdk.Msg) error {
		builder := c.app.TxConfig().NewTxBuilder()
		require.NoError(t, builder.SetMsgs(msgs...))
		builder.SetMemo(memo)
		passed := false
		_, err := custodySignatureExpiryDecorator{}.AnteHandle(c.ctx().WithBlockTime(at), builder.GetTx(), false,
			func(ctx sdk.Context, _ sdk.Tx, _ bool) (sdk.Context, error) { passed = true; return ctx, nil })
		require.Equal(t, err == nil, passed)
		return err
	}
	approve := &custodytypes.MsgCustodyApprove{}
	burn := &issuancetypes.MsgBurn{}
	const until = "valid until 2027-01-08T08:30:00Z"

	require.NoError(t, check(until, now.Add(-time.Nanosecond), approve))
	for _, late := range []time.Duration{0, time.Second, 24 * time.Hour} {
		require.ErrorIs(t, check(until, now.Add(late), approve), sdkerrors.ErrTxTimeout)
		require.ErrorIs(t, check(until, now.Add(late), burn, approve), sdkerrors.ErrTxTimeout, "in any place")
	}
	for _, memo := range []string{
		"valid until ", "valid until tomorrow", until + " ", until + "x", "valid until 2027-01-08T08:30:00.5Z",
		"valid until 2027-01-08T08:30:00+08:00", "valid until 2027-1-8T08:30:00Z", "valid until 2027-02-30T08:30:00Z",
	} {
		require.ErrorIs(t, check(memo, now.Add(-time.Hour), approve), sdkerrors.ErrInvalidRequest, memo)
	}
	for _, memo := range []string{"", "a note", "Valid until 2027"} {
		require.NoError(t, check(memo, now.Add(time.Hour), approve), memo)
	}
	require.NoError(t, check(until, now.Add(time.Hour), burn), "only for the custody accounts")
}

// The chain refuses it before the message runs, and the sequence is not used.
func TestAnExpiredCustodyTransactionDoesNothing(t *testing.T) {
	c := newIssuanceChain(t)
	member := c.members[0]
	send := func(until time.Time) uint32 {
		builder := c.app.TxConfig().NewTxBuilder()
		require.NoError(t, builder.SetMsgs(c.mint(member, 700, "IN-1")))
		builder.SetMemo(signatureExpiryPrefix + until.UTC().Format(signatureExpiryLayout))
		return c.block(signFeeExemptBuilder(t, c.app, c.ctx(), member, nil, 1_000_000, builder))[0].Code
	}
	require.Equal(t, sdkerrors.ErrTxTimeout.ABCICode(), send(c.now.Add(-time.Minute)))
	_, err := c.app.CustodyKeeper.Proposals.Get(c.ctx(), 1)
	require.Error(t, err)
	require.Zero(t, send(c.now.Add(10*time.Minute)))
	require.Equal(t, uint64(1), c.proposal(1).Id)
}
