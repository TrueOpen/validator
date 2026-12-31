package app

import (
	"encoding/json"
	"testing"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	"github.com/stretchr/testify/require"

	custodytypes "github.com/TrueOpen/node/x/custody/types"
	hubtypes "github.com/TrueOpen/node/x/hub/types"
	issuancetypes "github.com/TrueOpen/node/x/issuance/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	tasktypes "github.com/TrueOpen/node/x/task/types"
)

const (
	issuanceMintLimit  = uint64(1_000)
	issuanceDailyLimit = uint64(1_500)
	withdrawalUUID     = "6f1c2d7e-93b4-4a58-8e0f-2b7d5c9a1e34"
)

// issuanceChain is a chain that starts without any uusdc and charges fees. Its members
// have an account and no coins.
type issuanceChain struct {
	t       *testing.T
	app     *App
	valHash []byte
	now     time.Time
	members []feeExemptKey
	other   feeExemptKey
}

func newIssuanceChain(t *testing.T) *issuanceChain {
	t.Helper()
	c := &issuanceChain{t: t, app: newTestApp(t), now: time.Unix(1_800_000_000, 0).UTC(), other: newFeeExemptKey(0x69)}
	for i := range byte(5) {
		c.members = append(c.members, newFeeExemptKey(0x61+i))
	}
	state, valHash := minimalGenesisMap(t, c.app)
	c.valHash = valHash
	cdc := c.app.AppCodec()

	var hub hubtypes.GenesisState
	cdc.MustUnmarshalJSON(state[hubtypes.ModuleName], &hub)
	economics := proposedEconomics()
	hub.Params.SchemaVersion, hub.Params.Economics = hubtypes.HubParamsSchemaVersionV4, &economics
	hub.Params = hub.Params.WithCustodyFeeBypass()
	hub.TxPolicy = &hubtypes.TxPolicyState{Version: 1, Params: hubtypes.RecommendedTxPolicyParams()}
	state[hubtypes.ModuleName] = cdc.MustMarshalJSON(&hub)

	var auth authtypes.GenesisState
	cdc.MustUnmarshalJSON(state[authtypes.ModuleName], &auth)
	accounts, err := authtypes.UnpackAccounts(auth.Accounts)
	require.NoError(t, err)
	signers := custodyMembersOf(c.members)
	for _, key := range append(append([]feeExemptKey(nil), c.members...), c.other) {
		accounts = append(accounts, authtypes.NewBaseAccount(key.addr, nil, uint64(len(accounts)), 0))
	}
	auth.Accounts, err = authtypes.PackAccounts(accounts)
	require.NoError(t, err)
	state[authtypes.ModuleName] = cdc.MustMarshalJSON(&auth)

	custody, timelock, err := NewCustodyGenesis(map[uint64]CustodyMembers{1: signers, 2: signers, 3: signers})
	require.NoError(t, err)
	state[custodytypes.ModuleName] = cdc.MustMarshalJSON(custody)
	state["timelock"] = cdc.MustMarshalJSON(timelock)
	issuance := issuancetypes.DefaultGenesis()
	issuance.Params.MintLimit, issuance.Params.DailyMintLimit = shared.NewAmount(issuanceMintLimit), shared.NewAmount(issuanceDailyLimit)
	state[issuancetypes.ModuleName] = cdc.MustMarshalJSON(issuance)
	require.NoError(t, initChain(c.app, state))
	c.block()
	require.True(t, c.app.BankKeeper.GetSupply(c.ctx(), hubtypes.DefaultBusinessDenom).IsZero())
	return c
}

func custodyMembersOf(keys []feeExemptKey) CustodyMembers {
	members := CustodyMembers{Threshold: 3}
	for _, key := range keys {
		members.Members = append(members.Members, key.addr.String())
	}
	return members
}

func (c *issuanceChain) ctx() sdk.Context {
	return c.app.NewUncachedContext(false, cmtproto.Header{ChainID: SimAppChainID, Height: c.app.LastBlockHeight() + 1, Time: c.now})
}

// block commits one block with the transactions and returns their results.
func (c *issuanceChain) block(txs ...sdk.Tx) []*abci.ExecTxResult {
	c.t.Helper()
	c.now = c.now.Add(time.Second)
	raw := make([][]byte, len(txs))
	for i, tx := range txs {
		var err error
		raw[i], err = c.app.TxConfig().TxEncoder()(tx)
		require.NoError(c.t, err)
	}
	height := c.app.LastBlockHeight() + 1
	response, err := c.app.FinalizeBlock(&abci.RequestFinalizeBlock{
		Height: height, Hash: testFinalizeBlockHash(height), NextValidatorsHash: c.valHash, Time: c.now, Txs: raw,
	})
	require.NoError(c.t, err)
	_, err = c.app.Commit()
	require.NoError(c.t, err)
	return response.TxResults
}

// free signs a transaction without a fee.
func (c *issuanceChain) free(key feeExemptKey, msg sdk.Msg) sdk.Tx {
	c.t.Helper()
	return signFeeExemptTx(c.t, c.app, c.ctx(), key, nil, 1_000_000, msg)
}

// send puts one transaction without a fee in a block and requires it to succeed.
func (c *issuanceChain) send(key feeExemptKey, msg sdk.Msg) {
	c.t.Helper()
	result := c.block(c.free(key, msg))[0]
	require.Zero(c.t, result.Code, result.Log)
}

func (c *issuanceChain) mint(member feeExemptKey, amount uint64, deposit string) *custodytypes.MsgCustodyMint {
	return &custodytypes.MsgCustodyMint{
		MemberAddress: member.addr.String(), CustodyId: 1, RecipientAddress: c.other.addr.String(),
		Amount: shared.NewAmount(amount), DepositReference: deposit,
	}
}

func (c *issuanceChain) proposal(id uint64) custodytypes.CustodyProposal {
	c.t.Helper()
	proposal, err := c.app.CustodyKeeper.Proposals.Get(c.ctx(), id)
	require.NoError(c.t, err)
	return proposal
}

func (c *issuanceChain) approval(member feeExemptKey, id uint64) *custodytypes.MsgCustodyApprove {
	c.t.Helper()
	return &custodytypes.MsgCustodyApprove{MemberAddress: member.addr.String(), CustodyId: 1, ProposalId: id, ActionHash: c.proposal(id).ActionHash}
}

func (c *issuanceChain) balance(key feeExemptKey) int64 {
	return c.app.BankKeeper.GetBalance(c.ctx(), key.addr, hubtypes.DefaultBusinessDenom).Amount.Int64()
}

func (c *issuanceChain) supply() int64 {
	return c.app.BankKeeper.GetSupply(c.ctx(), hubtypes.DefaultBusinessDenom).Amount.Int64()
}

// TestTheFirstMintOfAChainWithoutCoins is the start of a mainnet: nobody can pay a fee.
func TestTheFirstMintOfAChainWithoutCoins(t *testing.T) {
	c := newIssuanceChain(t)
	refused := c.block(c.free(c.other, c.mint(c.other, 700, "IN-1")))[0]
	require.Equal(t, sdkerrors.ErrInsufficientFee.ABCICode(), refused.Code, refused.Log)
	require.Equal(t, sdkerrors.ErrInsufficientFee.Codespace(), refused.Codespace)

	c.send(c.members[0], c.mint(c.members[0], 700, "IN-1"))
	require.Zero(t, c.supply())
	for _, result := range c.block(c.free(c.members[1], c.approval(c.members[1], 1)), c.free(c.members[2], c.approval(c.members[2], 1))) {
		require.Zero(t, result.Code, result.Log)
	}
	require.Equal(t, custodytypes.CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_EXECUTED, c.proposal(1).Status)
	require.Equal(t, int64(700), c.supply())
	require.Equal(t, int64(700), c.balance(c.other))
	for _, member := range c.members {
		require.Zero(t, c.balance(member))
	}

	again := c.block(c.free(c.members[3], c.mint(c.members[3], 1, "IN-1")))[0]
	require.Equal(t, issuancetypes.ErrDepositMinted.ABCICode(), again.Code, again.Log)
	require.Equal(t, issuancetypes.ModuleName, again.Codespace)
}

// TestTheLimitOfTheDayRefusesAMint has two mints that fit when they are proposed and not
// together.
func TestTheLimitOfTheDayRefusesAMint(t *testing.T) {
	c := newIssuanceChain(t)
	c.send(c.members[0], c.mint(c.members[0], 1_000, "IN-1"))
	c.send(c.members[0], c.mint(c.members[0], 501, "IN-2"))
	for _, id := range []uint64{1, 2} {
		c.send(c.members[1], c.approval(c.members[1], id))
	}
	results := c.block(c.free(c.members[2], c.approval(c.members[2], 1)), c.free(c.members[3], c.approval(c.members[3], 2)))
	require.Zero(t, results[0].Code, results[0].Log)
	require.Equal(t, issuancetypes.ErrDailyLimit.ABCICode(), results[1].Code, results[1].Log)
	require.Equal(t, issuancetypes.ModuleName, results[1].Codespace)
	require.Equal(t, custodytypes.CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_OPEN, c.proposal(2).Status)
	require.Equal(t, int64(1_000), c.supply())
	refused := c.block(c.free(c.members[0], c.mint(c.members[0], 501, "IN-3")))[0]
	require.Equal(t, issuancetypes.ErrDailyLimit.ABCICode(), refused.Code, refused.Log)

	c.now = c.now.Add(24 * time.Hour)
	c.block()
	c.send(c.members[3], c.approval(c.members[3], 2))
	require.Equal(t, int64(1_501), c.supply(), "on the next day")
}

// TestAPauseCatchesARemintThatWaits stops the mints while a remint waits.
func TestAPauseCatchesARemintThatWaits(t *testing.T) {
	for _, paused := range []bool{false, true} {
		c := newIssuanceChain(t)
		approve := func(id uint64) {
			for _, member := range c.members[1:3] {
				c.send(member, c.approval(member, id))
			}
		}
		c.send(c.members[0], c.mint(c.members[0], 1_000, "IN-1"))
		approve(1)
		burn := &issuancetypes.MsgBurn{BurnerAddress: c.other.addr.String(), Amount: shared.NewAmount(501), WithdrawalReference: withdrawalUUID}
		_, err := c.app.MsgServiceRouter().Handler(burn)(c.ctx(), burn)
		require.NoError(t, err)
		c.send(c.members[0], &custodytypes.MsgCustodyRemint{MemberAddress: c.members[0].addr.String(), CustodyId: 1, BurnSequence: 1, Reason: "the bank returned it"})
		approve(2)
		require.Equal(t, custodytypes.CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_WAITING, c.proposal(2).Status)
		require.Equal(t, int64(499), c.supply())
		if paused {
			c.send(c.members[4], &custodytypes.MsgCustodyPauseIssuance{MemberAddress: c.members[4].addr.String(), CustodyId: 1, Reason: "a payment is in doubt"})
		}
		c.now = time.Unix(int64(c.proposal(2).ExecutableTime)-2, 0).UTC()
		c.block()
		require.Equal(t, int64(499), c.supply(), "not a second early")
		c.block()
		if paused {
			require.Equal(t, custodytypes.CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_FAILED, c.proposal(2).Status)
			require.Equal(t, int64(499), c.supply())
			continue
		}
		require.Equal(t, int64(1_000), c.supply())
	}
}

// TestIssuanceSurvivesExportAndImport moves a chain with records to a new genesis.
func TestIssuanceSurvivesExportAndImport(t *testing.T) {
	c := newIssuanceChain(t)
	c.send(c.members[0], c.mint(c.members[0], 700, "IN-1"))
	for _, member := range c.members[1:3] {
		c.send(member, c.approval(member, 1))
	}
	burn := &issuancetypes.MsgBurn{BurnerAddress: c.other.addr.String(), Amount: shared.NewAmount(200), WithdrawalReference: withdrawalUUID}
	ctx := c.ctx()
	_, err := c.app.MsgServiceRouter().Handler(burn)(ctx, burn)
	require.NoError(t, err)
	require.Equal(t, int64(500), c.supply())
	c.block()

	exported, err := c.app.ExportAppStateAndValidators(false, nil, nil)
	require.NoError(t, err)
	state := map[string]json.RawMessage{}
	require.NoError(t, json.Unmarshal(exported.AppState, &state))
	next := newTestApp(t)
	require.NoError(t, initChain(next, state))
	commitFirstBlocks(t, next, c.valHash, 1)
	nextCtx := next.NewUncachedContext(false, cmtproto.Header{ChainID: SimAppChainID, Height: 2, Time: c.now})
	want, err := c.app.IssuanceKeeper.ExportGenesis(c.ctx())
	require.NoError(t, err)
	got, err := next.IssuanceKeeper.ExportGenesis(nextCtx)
	require.NoError(t, err)
	require.Equal(t, want, got)
	require.Len(t, got.Mints, 1)
	require.Len(t, got.Burns, 1)
	require.NoError(t, next.IssuanceKeeper.CheckSupply(nextCtx))
	require.ErrorIs(t, next.IssuanceKeeper.CheckMint(nextCtx, c.other.addr.String(), 1, "IN-1"), issuancetypes.ErrDepositMinted)
}

// TestTheTreasuryOfAChainWithoutCoinsIsFunded mints to the treasury account with the
// approvals of any mint. The account and the books of it agree, also after an export.
func TestTheTreasuryOfAChainWithoutCoinsIsFunded(t *testing.T) {
	c := newIssuanceChain(t)
	treasury := authtypes.NewModuleAddress(hubtypes.TreasuryModuleName)
	agree := func(app *App, ctx sdk.Context, want uint64) {
		t.Helper()
		state, err := app.HubKeeper.Treasury.Get(ctx)
		require.NoError(t, err)
		require.Equal(t, shared.NewAmount(want), state.Balance)
		require.Equal(t, int64(want), app.BankKeeper.GetBalance(ctx, treasury, hubtypes.DefaultBusinessDenom).Amount.Int64())
		require.NoError(t, app.HubKeeper.EnsureTreasuryCustodyInvariant(ctx))
		require.NoError(t, app.IssuanceKeeper.CheckSupply(ctx))
	}
	mint := c.mint(c.members[0], 700, "IN-1")
	mint.RecipientAddress = treasury.String()
	c.send(c.members[0], mint)
	c.send(c.members[1], c.approval(c.members[1], 1))
	agree(c.app, c.ctx(), 0)
	c.send(c.members[2], c.approval(c.members[2], 1))
	agree(c.app, c.ctx(), 700)
	require.Equal(t, int64(700), c.supply())

	// No other account of a module takes a mint, and nobody can send to the treasury.
	for _, name := range []string{hubtypes.ServiceBondModuleName, hubtypes.SecurityFundModuleName, tasktypes.AuditPoolModuleName, issuancetypes.ModuleName, "gov", "mint"} {
		other := c.mint(c.members[0], 1, "IN-2")
		other.RecipientAddress = authtypes.NewModuleAddress(name).String()
		refused := c.block(c.free(c.members[0], other))[0]
		require.Equal(t, issuancetypes.ErrRecipient.ABCICode(), refused.Code, "%s: %s", name, refused.Log)
		require.Equal(t, issuancetypes.ModuleName, refused.Codespace)
	}
	require.True(t, c.app.BankKeeper.BlockedAddr(treasury))

	exported, err := c.app.ExportAppStateAndValidators(false, nil, nil)
	require.NoError(t, err)
	state := map[string]json.RawMessage{}
	require.NoError(t, json.Unmarshal(exported.AppState, &state))
	next := newTestApp(t)
	require.NoError(t, initChain(next, state))
	commitFirstBlocks(t, next, c.valHash, 1)
	agree(next, next.NewUncachedContext(false, cmtproto.Header{ChainID: SimAppChainID, Height: 2, Time: c.now}), 700)
}

// TestTheIssuanceBooksAreCheckedEveryBlock changes the books behind the module's back.
func TestTheIssuanceBooksAreCheckedEveryBlock(t *testing.T) {
	c := newIssuanceChain(t)
	c.block()
	ctx := c.ctx()
	totals, err := c.app.IssuanceKeeper.Totals.Get(ctx)
	require.NoError(t, err)
	totals.Minted = shared.NewAmount(1)
	require.NoError(t, c.app.IssuanceKeeper.Totals.Set(ctx, totals))
	height := c.app.LastBlockHeight() + 1
	_, err = c.app.FinalizeBlock(&abci.RequestFinalizeBlock{
		Height: height, Hash: testFinalizeBlockHash(height), NextValidatorsHash: c.valHash, Time: c.now.Add(time.Second),
	})
	require.ErrorContains(t, err, "issuance/supply")
}
