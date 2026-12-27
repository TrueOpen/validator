package app

import (
	"testing"
	"time"

	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"

	custodykeeper "github.com/TrueOpen/node/x/custody/keeper"
	custodytypes "github.com/TrueOpen/node/x/custody/types"
	emissionkeeper "github.com/TrueOpen/node/x/emission/keeper"
	emissiontypes "github.com/TrueOpen/node/x/emission/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// TestBankTransfersAreBookedForCustody runs the real bank: every way coins reach
// or leave a custody account must pass the restriction x/custody hands to it.
func TestBankTransfersAreBookedForCustody(t *testing.T) {
	app := newTestApp(t)
	state, valHash := nativeTokenGenesis(t, app)
	require.NoError(t, initChain(app, state))
	commitFirstBlocks(t, app, valHash, 1)
	ctx := app.NewContextLegacy(true, cmtproto.Header{Height: 2, ChainID: SimAppChainID, Time: time.Unix(1_800_000_000, 0)})

	custody, err := app.CustodyKeeper.Custodies.Get(ctx, 1)
	require.NoError(t, err)
	account := custodytypes.CustodyAddress(1)
	holder := make(sdk.AccAddress, 20)
	holder[0] = 1
	coins := func(amount int64) sdk.Coins { return sdk.NewCoins(sdk.NewInt64Coin(shared.NativeDenom, amount)) }
	totals := func() (string, string) {
		row, err := app.CustodyKeeper.Totals.Get(ctx, 1)
		require.NoError(t, err)
		return row.Received.AtomicUnits, row.Paid.AtomicUnits
	}

	isCustody, err := app.CustodyKeeper.IsCustodyAccount(ctx, account)
	require.NoError(t, err)
	require.True(t, isCustody)
	for _, other := range []sdk.AccAddress{holder, custodytypes.CustodyAddress(1_000), nil} {
		isCustody, err = app.CustodyKeeper.IsCustodyAccount(ctx, other)
		require.NoError(t, err)
		require.False(t, isCustody)
	}

	// The fixture says 7 were received at genesis.
	require.NoError(t, app.BankKeeper.SendCoins(ctx, holder, account, coins(100)))
	received, paid := totals()
	require.Equal(t, []string{"107", "0"}, []string{received, paid})
	require.NoError(t, app.BankKeeper.InputOutputCoins(ctx, banktypes.NewInput(holder, coins(30)),
		[]banktypes.Output{banktypes.NewOutput(account, coins(10)), banktypes.NewOutput(sdk.MustAccAddressFromBech32(custody.MemberAddresses[0]), coins(20))}))
	require.NoError(t, app.BankKeeper.SendCoinsFromAccountToModule(ctx, holder, "stakebook", coins(5)))
	require.NoError(t, app.BankKeeper.SendCoinsFromModuleToAccount(ctx, "stakebook", account, coins(5)))
	received, paid = totals()
	require.Equal(t, []string{"122", "0"}, []string{received, paid})

	// A payment by the members, within the daily limit of 7. The fixture allows
	// no action, so allow transfers here.
	custody.AllowedActions = []custodytypes.CustodyActionKind{custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_TRANSFER}
	require.NoError(t, app.CustodyKeeper.Custodies.Set(ctx, 1, custody))
	recipient := make(sdk.AccAddress, 20)
	recipient[0] = 99
	server := custodykeeper.NewMsgServerImpl(app.CustodyKeeper)
	proposed, err := server.CustodyTransfer(ctx, &custodytypes.MsgCustodyTransfer{
		MemberAddress: custody.MemberAddresses[0], CustodyId: 1, RecipientAddress: recipient.String(), Amount: shared.NewAmount(6),
	})
	require.NoError(t, err)
	proposal, err := app.CustodyKeeper.Proposals.Get(ctx, proposed.ProposalId)
	require.NoError(t, err)
	approved, err := server.CustodyApprove(ctx, &custodytypes.MsgCustodyApprove{
		MemberAddress: custody.MemberAddresses[1], ProposalId: proposal.Id, CustodyId: 1, ActionHash: proposal.ActionHash,
	})
	require.NoError(t, err)
	require.Equal(t, custodytypes.CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_EXECUTED, approved.Status)
	require.Equal(t, coins(6), sdk.NewCoins(app.BankKeeper.GetBalance(ctx, recipient, shared.NativeDenom)))
	received, paid = totals()
	require.Equal(t, []string{"122", "6"}, []string{received, paid})

	// Module accounts stay out of reach.
	_, err = server.CustodyTransfer(ctx, &custodytypes.MsgCustodyTransfer{
		MemberAddress: custody.MemberAddresses[0], CustodyId: 1, RecipientAddress: app.AuthKeeper.GetModuleAddress("stakebook").String(), Amount: shared.NewAmount(1),
	})
	require.ErrorIs(t, err, custodytypes.ErrRecipientForbidden)
}

// TestSupplySubtractsBothLiquidityAccounts: tokens in either account are not in
// circulation.
func TestSupplySubtractsBothLiquidityAccounts(t *testing.T) {
	app := newTestApp(t)
	state, valHash := nativeTokenGenesis(t, app)
	require.NoError(t, initChain(app, state))
	commitFirstBlocks(t, app, valHash, 1)
	ctx := app.NewContextLegacy(true, cmtproto.Header{Height: 2, ChainID: SimAppChainID, Time: time.Unix(1_800_000_000, 0)})
	read := func() (uint64, uint64) {
		supply, err := emissionkeeper.NewQueryServerImpl(app.EmissionKeeper).Supply(ctx, &emissiontypes.QuerySupplyRequest{})
		require.NoError(t, err)
		locked, err := shared.ParseAmount(supply.LiquidityCustodyLocked)
		require.NoError(t, err)
		circulating, err := shared.ParseAmount(supply.Circulating)
		require.NoError(t, err)
		return locked, circulating
	}
	holder := make(sdk.AccAddress, 20)
	holder[0] = 1
	locked, circulating := read()
	for id, amount := range map[uint64]int64{liquidityCustodyID: 100, exchangeCustodyID: 20, 3: 5} {
		require.NoError(t, app.BankKeeper.SendCoins(ctx, holder, custodytypes.CustodyAddress(id), sdk.NewCoins(sdk.NewInt64Coin(shared.NativeDenom, amount))))
	}
	lockedAfter, circulatingAfter := read()
	require.Equal(t, uint64(120), lockedAfter-locked)
	require.Equal(t, uint64(120), circulating-circulatingAfter)
}
