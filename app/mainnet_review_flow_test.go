package app

import (
	"bytes"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"cosmossdk.io/collections"
	"cosmossdk.io/log"
	sdkmath "cosmossdk.io/math"
	abci "github.com/cometbft/cometbft/abci/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	dbm "github.com/cosmos/cosmos-db"
	"github.com/cosmos/cosmos-sdk/baseapp"
	simtestutil "github.com/cosmos/cosmos-sdk/testutil/sims"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"

	custodytypes "github.com/TrueOpen/node/x/custody/types"
	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	tasktypes "github.com/TrueOpen/node/x/task/types"
)

const mainnetTestChainID = "trueopen-1"

// newMainnetTestApp starts an app from the complete genesis of a chain with real
// value whose custody accounts belong to members. It is in the state right after
// InitChain: a block of such a chain needs a VRF proof.
func newMainnetTestApp(t *testing.T, members []feeExemptKey) *App {
	t.Helper()
	db := dbm.NewMemDB()
	t.Cleanup(func() { _ = db.Close() })
	app := New(log.NewNopLogger(), db, nil, true, smokeAppOptions(), baseapp.SetChainID(mainnetTestChainID))
	state, _ := minimalGenesisMap(t, app)
	cdc := app.AppCodec()

	genesis := newMainnetGenesis()
	reviewer, period := genesis.task.Params.Verification.CheatReviewAuthority, genesis.task.Params.Verification.BatchSettlementPeriodBlocks
	genesis.task.Params = genesis.task.Params.WithV1Recommended(1).WithRecommendedMaterialLock().WithTimeoutFaultsRecorded()
	genesis.task.Params.Verification.CheatRollingWindowBlocks = 6_480_000
	genesis.task.Params.Dispatch.DispatchCompensationClaimWindowBlocks = 7_200
	genesis.task.Params.Dispatch.DispatchCompensationRebuttalBlocks = 1_800
	genesis.task.Params.Verification.CheatReviewAuthority, genesis.task.Params.Verification.BatchSettlementPeriodBlocks = reviewer, period
	var staking stakingtypes.GenesisState
	cdc.MustUnmarshalJSON(state[stakingtypes.ModuleName], &staking)
	for _, validator := range staking.Validators {
		operator, err := sdk.ValAddressFromBech32(validator.OperatorAddress)
		require.NoError(t, err)
		genesis.hub.VrfKeys = append(genesis.hub.VrfKeys, hubtypes.VrfKeyState{
			ParticipantType: shared.ParticipantType_PARTICIPANT_TYPE_VALIDATOR, OperatorAddress: sdk.AccAddress(operator).String(),
			ActiveVrfPubkey: bytes.Repeat([]byte{0x41}, hubtypes.VrfPubkeyLen), VrfAuthorizationNonce: 1,
		})
	}
	addresses, accounts := []string{}, authtypes.GenesisAccounts{}
	for _, member := range members {
		addresses = append(addresses, member.addr.String())
		accounts = append(accounts, authtypes.NewBaseAccount(member.addr, nil, 0, 0))
	}
	slices.Sort(addresses)
	for i := range genesis.custody.Custodies {
		account := &genesis.custody.Custodies[i]
		account.Name, account.MemberAddresses, account.MemberVersion = "account", addresses, 1
		account.Limits.DelaySeconds, account.Limits.ProposalLifetimeSeconds = 172_800, 604_800
		account.Limits.DailyLimit, account.Limits.HotDailyLimit = shared.NewAmount(0), shared.NewAmount(0)
	}
	var auth authtypes.GenesisState
	cdc.MustUnmarshalJSON(state[authtypes.ModuleName], &auth)
	existing, err := authtypes.UnpackAccounts(auth.Accounts)
	require.NoError(t, err)
	auth.Accounts, err = authtypes.PackAccounts(append(existing, accounts...))
	require.NoError(t, err)
	*genesis.auth = auth

	balances := genesis.bank.Balances
	cdc.MustUnmarshalJSON(state[banktypes.ModuleName], genesis.bank)
	for name, section := range genesis.sections(cdc) {
		state[name] = section
	}
	for _, balance := range balances {
		addBankSupply(t, app, state, balance.Coins[0], balance.Address)
	}
	consensus := *simtestutil.DefaultConsensusParams
	evidence := *consensus.Evidence
	evidence.MaxAgeDuration, evidence.MaxAgeNumBlocks = 24*time.Hour, 86_400
	consensus.Evidence = &evidence
	consensus.Block = &cmtproto.BlockParams{MaxBytes: mainnetMinBlockBytes, MaxGas: 200_000_000}
	raw, err := json.Marshal(state)
	require.NoError(t, err)
	_, err = app.InitChain(&abci.RequestInitChain{
		ChainId: mainnetTestChainID, InitialHeight: 1, Time: time.Unix(1_800_000_000, 0),
		ConsensusParams: &consensus, AppStateBytes: raw,
	})
	require.NoError(t, err)
	return app
}

// On a chain with real value, whose nodes ask for a fee, three of the five members
// of the review authority hold a penalty of each kind, and withdraw another. None of them
// owns a token.
func TestThreeOfFiveReviewPenaltiesOnAMainnet(t *testing.T) {
	var members []feeExemptKey
	for seed := range byte(5) {
		members = append(members, newFeeExemptKey(0x61+seed))
	}
	app := newMainnetTestApp(t, members)
	at := func(height int64) sdk.Context {
		return app.NewContextLegacy(false, cmtproto.Header{Height: height, ChainID: mainnetTestChainID, Time: time.Unix(1_800_000_000+height, 0)}).
			WithMinGasPrices(sdk.NewDecCoins(sdk.NewDecCoinFromDec(hubtypes.DefaultBusinessDenom, sdkmath.LegacyMustNewDecFromStr("0.005"))))
	}
	ctx := at(1)
	params, err := app.TaskKeeper.Params.Get(ctx)
	require.NoError(t, err)
	authority := sdk.MustAccAddressFromBech32(params.Verification.CheatReviewAuthority)
	id, err := app.CustodyKeeper.CustodyByAddress.Get(ctx, authority)
	require.NoError(t, err)
	worker := members[0].addr.String()
	for _, id := range []uint64{5, 6} {
		require.NoError(t, app.TaskKeeper.V1C2.PendingEffect.Set(ctx, id, tasktypes.PendingCheatEffectState{EffectId: id, Worker: worker}))
		require.NoError(t, app.TaskKeeper.V1C3.Penalty.Set(ctx, id, tasktypes.V1VerifierPendingPenaltyState{PenaltyId: id, Verifier: worker}))
	}

	send := func(ctx sdk.Context, member feeExemptKey, msg sdk.Msg) {
		t.Helper()
		require.True(t, app.BankKeeper.GetAllBalances(ctx, member.addr).IsZero())
		check := ctx.WithIsCheckTx(true)
		_, err := app.AnteHandler()(check, signFeeExemptTx(t, app, check, member, nil, hubtypes.RecommendedV1FeeBypassMaxGasPerCustodyTx, msg), false)
		require.NoError(t, err)
		_, err = app.MsgServiceRouter().Handler(msg)(ctx, msg)
		require.NoError(t, err)
	}
	const (
		effects, penalties = custodytypes.CustodyPenaltyKind_CUSTODY_PENALTY_KIND_CHEAT_EFFECT, custodytypes.CustodyPenaltyKind_CUSTODY_PENALTY_KIND_VERIFIER
		hold, withdraw     = custodytypes.CustodyPenaltyDecision_CUSTODY_PENALTY_DECISION_HOLD, custodytypes.CustodyPenaltyDecision_CUSTODY_PENALTY_DECISION_CANCEL
	)
	for i, review := range []struct {
		kind     custodytypes.CustodyPenaltyKind
		decision custodytypes.CustodyPenaltyDecision
		id       uint64
	}{{effects, hold, 5}, {penalties, hold, 5}, {effects, withdraw, 6}, {penalties, withdraw, 6}} {
		ctx, proposalID := at(int64(i+2)), uint64(i+1)
		send(ctx, members[0], &custodytypes.MsgCustodyReviewPenalties{
			MemberAddress: members[0].addr.String(), CustodyId: id, PenaltyKind: review.kind,
			Decision: review.decision, PenaltyIds: []uint64{review.id}, Reason: "checker release",
		})
		for approvals, member := range members[1:3] {
			proposal, err := app.CustodyKeeper.Proposals.Get(ctx, proposalID)
			require.NoError(t, err)
			require.Equal(t, custodytypes.CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_OPEN, proposal.Status, "%d approvals", approvals+1)
			send(ctx, member, &custodytypes.MsgCustodyApprove{
				MemberAddress: member.addr.String(), ProposalId: proposalID, CustodyId: id, ActionHash: proposal.ActionHash,
			})
		}
		proposal, err := app.CustodyKeeper.Proposals.Get(ctx, proposalID)
		require.NoError(t, err)
		require.Equal(t, custodytypes.CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_EXECUTED, proposal.Status, proposal.FailureReason)
	}
	withdrawn, err := app.TaskKeeper.V1C2.PendingEffect.Has(ctx, 6)
	require.NoError(t, err)
	require.False(t, withdrawn)
	withdrawn, err = app.TaskKeeper.V1C3.Penalty.Has(ctx, 6)
	require.NoError(t, err)
	require.False(t, withdrawn)
	effect, err := app.TaskKeeper.V1C2.PendingEffect.Get(ctx, 5)
	require.NoError(t, err)
	require.True(t, effect.ManualHold)
	penalty, err := app.TaskKeeper.V1C3.Penalty.Get(ctx, 5)
	require.NoError(t, err)
	require.True(t, penalty.ManualHold)
}

// The approval that stops a hot key passes every check of a transaction within the
// gas that is free, with as many members and open proposals as an account can have.
func TestStoppingAHotKeyFitsTheExemptGas(t *testing.T) {
	var members []feeExemptKey
	for seed := range byte(5) {
		members = append(members, newFeeExemptKey(0x61+seed))
	}
	app := newMainnetTestApp(t, members)
	ctx := app.NewContextLegacy(false, cmtproto.Header{Height: 2, ChainID: mainnetTestChainID, Time: time.Unix(1_800_000_000, 0)}).
		WithMinGasPrices(sdk.NewDecCoins(sdk.NewDecCoinFromDec(hubtypes.DefaultBusinessDenom, sdkmath.LegacyMustNewDecFromStr("0.005"))))

	const id = uint64(2)
	custody, err := app.CustodyKeeper.Custodies.Get(ctx, id)
	require.NoError(t, err)
	custody.Threshold = custodytypes.MaxMembers/2 + 1
	other := func(b byte) string { return sdk.AccAddress(bytes.Repeat([]byte{b}, 20)).String() }
	for b := byte(1); len(custody.MemberAddresses) < custodytypes.MaxMembers; b++ {
		custody.MemberAddresses = append(custody.MemberAddresses, other(b))
	}
	slices.Sort(custody.MemberAddresses)
	custody.Limits.HotOperatorAddress, custody.Limits.HotDailyLimit = other(0xf0), shared.NewAmount(1)
	require.NoError(t, app.CustodyKeeper.Custodies.Set(ctx, id, custody))

	deliver := func(ctx sdk.Context, msg sdk.Msg) {
		t.Helper()
		_, err := app.MsgServiceRouter().Handler(msg)(ctx, msg)
		require.NoError(t, err)
	}
	limits := func(member, operator string, daily shared.Amount) *custodytypes.MsgCustodySetLimits {
		return &custodytypes.MsgCustodySetLimits{
			MemberAddress: member, CustodyId: id, DailyLimit: daily, DelaySeconds: custody.Limits.DelaySeconds,
			ProposalLifetimeSeconds: custody.Limits.ProposalLifetimeSeconds, HotOperatorAddress: operator, HotDailyLimit: custody.Limits.HotDailyLimit,
		}
	}
	last := members[0].addr.String()
	open := 0
	for _, member := range custody.MemberAddresses {
		for range custodytypes.MaxOpenProposalsPerMember {
			if open++; open < custodytypes.MaxMembers*custodytypes.MaxOpenProposalsPerMember {
				deliver(ctx, limits(member, "", shared.NewAmount(1)))
			}
		}
	}
	stop, err := app.CustodyKeeper.NextProposalID.Get(ctx)
	require.NoError(t, err)
	require.Equal(t, uint64(320), stop, "319 are open")
	deliver(ctx, limits(custody.MemberAddresses[custodytypes.MaxMembers-1], "", custody.Limits.DailyLimit))
	proposal, err := app.CustodyKeeper.Proposals.Get(ctx, stop)
	require.NoError(t, err)
	approve := func(member string) *custodytypes.MsgCustodyApprove {
		return &custodytypes.MsgCustodyApprove{MemberAddress: member, ProposalId: stop, CustodyId: id, ActionHash: proposal.ActionHash}
	}
	approvals := uint32(1)
	for _, member := range custody.MemberAddresses[:custodytypes.MaxMembers-1] {
		if member != last && approvals < custody.Threshold-1 {
			deliver(ctx, approve(member))
			approvals++
		}
	}

	ctx = ctx.WithIsCheckTx(true)
	tx := signFeeExemptTx(t, app, ctx, members[0], nil, hubtypes.RecommendedV1FeeBypassMaxGasPerCustodyTx, approve(last))
	raw, err := app.TxConfig().TxEncoder()(tx)
	require.NoError(t, err)
	after, err := app.AnteHandler()(ctx.WithTxBytes(raw), tx, false)
	require.NoError(t, err)
	require.Equal(t, hubtypes.RecommendedV1FeeBypassMaxGasPerCustodyTx, urgentGasUsed(t, app, after, last), "not from the allowance of what can wait")
	deliver(after, approve(last))
	proposal, err = app.CustodyKeeper.Proposals.Get(ctx, stop)
	require.NoError(t, err)
	require.Equal(t, custodytypes.CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_EXECUTED, proposal.Status)
	used := after.GasMeter().GasConsumed()
	t.Logf("%d gas in all", used)
	require.Less(t, used, hubtypes.RecommendedV1FeeBypassMaxGasPerCustodyTx/4)
}

// urgentGasUsed is what a member of a custody account used of the allowance for its
// urgent operations.
func urgentGasUsed(t *testing.T, app *App, ctx sdk.Context, member string) uint64 {
	t.Helper()
	holder, ok := app.txPolicy.urgentHolder(member)
	require.True(t, ok)
	row, err := app.HubKeeper.ProtocolQuota.Get(ctx, collections.Join(uint32(custodyQuota), holder))
	require.NoError(t, err)
	return row.UsedGas
}
