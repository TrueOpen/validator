package app

import (
	"context"
	"testing"
	"time"

	storetypes "cosmossdk.io/store/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"
	"github.com/stretchr/testify/require"

	custodykeeper "github.com/TrueOpen/node/x/custody/keeper"
	custodytypes "github.com/TrueOpen/node/x/custody/types"
	emissionkeeper "github.com/TrueOpen/node/x/emission/keeper"
	emissiontypes "github.com/TrueOpen/node/x/emission/types"
	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	stakebookkeeper "github.com/TrueOpen/node/x/stakebook/keeper"
	stakebooktypes "github.com/TrueOpen/node/x/stakebook/types"
	taskkeeper "github.com/TrueOpen/node/x/task/keeper"
	tasktypes "github.com/TrueOpen/node/x/task/types"
	timelockkeeper "github.com/TrueOpen/node/x/timelock/keeper"
	timelocktypes "github.com/TrueOpen/node/x/timelock/types"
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

// TestCustodyMembersReviewPenalties: two members of the account that is the cheat
// review authority hold a penalty of each kind, in the block of the last approval.
func TestCustodyMembersReviewPenalties(t *testing.T) {
	app := newTestApp(t)
	state, valHash := nativeTokenGenesis(t, app)
	require.NoError(t, initChain(app, state))
	commitFirstBlocks(t, app, valHash, 1)
	ctx := app.NewContextLegacy(true, cmtproto.Header{Height: 2, ChainID: SimAppChainID, Time: time.Unix(1_800_000_000, 0)})
	custody, err := app.CustodyKeeper.Custodies.Get(ctx, 1)
	require.NoError(t, err)
	custody.AllowedActions = []custodytypes.CustodyActionKind{custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_REVIEW_PENALTIES}
	require.NoError(t, app.CustodyKeeper.Custodies.Set(ctx, 1, custody))
	require.NoError(t, app.TaskKeeper.V1C2.PendingEffect.Set(ctx, 5, tasktypes.PendingCheatEffectState{EffectId: 5, Worker: custody.MemberAddresses[0]}))
	require.NoError(t, app.TaskKeeper.V1C3.Penalty.Set(ctx, 5, tasktypes.V1VerifierPendingPenaltyState{PenaltyId: 5, Verifier: custody.MemberAddresses[0]}))

	server := custodykeeper.NewMsgServerImpl(app.CustodyKeeper)
	hold := func(kind custodytypes.CustodyPenaltyKind) custodytypes.CustodyProposalStatus {
		proposed, err := server.CustodyReviewPenalties(ctx, &custodytypes.MsgCustodyReviewPenalties{
			MemberAddress: custody.MemberAddresses[0], CustodyId: 1, PenaltyKind: kind,
			Decision: custodytypes.CustodyPenaltyDecision_CUSTODY_PENALTY_DECISION_HOLD, PenaltyIds: []uint64{5}, Reason: "checker release",
		})
		require.NoError(t, err)
		proposal, err := app.CustodyKeeper.Proposals.Get(ctx, proposed.ProposalId)
		require.NoError(t, err)
		approved, err := server.CustodyApprove(ctx, &custodytypes.MsgCustodyApprove{
			MemberAddress: custody.MemberAddresses[1], ProposalId: proposal.Id, CustodyId: 1, ActionHash: proposal.ActionHash,
		})
		require.NoError(t, err)
		return approved.Status
	}
	const (
		cheat    = custodytypes.CustodyPenaltyKind_CUSTODY_PENALTY_KIND_CHEAT_EFFECT
		verifier = custodytypes.CustodyPenaltyKind_CUSTODY_PENALTY_KIND_VERIFIER
	)
	require.Equal(t, custodytypes.CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_FAILED, hold(cheat), "the account is not the review authority")

	params, err := app.TaskKeeper.Params.Get(ctx)
	require.NoError(t, err)
	params.Verification.CheatReviewAuthority = custody.Address
	require.NoError(t, app.TaskKeeper.Params.Set(ctx, params))
	for _, kind := range []custodytypes.CustodyPenaltyKind{cheat, verifier} {
		require.Equal(t, custodytypes.CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_EXECUTED, hold(kind))
	}
	effect, err := app.TaskKeeper.V1C2.PendingEffect.Get(ctx, 5)
	require.NoError(t, err)
	require.True(t, effect.ManualHold)
	penalty, err := app.TaskKeeper.V1C3.Penalty.Get(ctx, 5)
	require.NoError(t, err)
	require.True(t, penalty.ManualHold)
}

// recordingTask records what a reviewed penalty becomes in x/task.
type recordingTask struct {
	tasktypes.MsgServer
	cheat    *tasktypes.MsgResolvePendingCheatEffect
	verifier *tasktypes.MsgResolveVerifierPenalty
}

func (r *recordingTask) ResolvePendingCheatEffect(_ context.Context, m *tasktypes.MsgResolvePendingCheatEffect) (*tasktypes.MsgResolvePendingCheatEffectResponse, error) {
	r.cheat = m
	return nil, nil
}

func (r *recordingTask) ResolveVerifierPenalty(_ context.Context, m *tasktypes.MsgResolveVerifierPenalty) (*tasktypes.MsgResolveVerifierPenaltyResponse, error) {
	r.verifier = m
	return nil, nil
}

func TestPenaltyReviewerNeverApplies(t *testing.T) {
	for decision, action := range map[custodytypes.CustodyPenaltyDecision]tasktypes.PendingCheatResolutionActionV1{
		custodytypes.CustodyPenaltyDecision_CUSTODY_PENALTY_DECISION_CANCEL: tasktypes.PendingCheatResolutionActionV1_PENDING_CHEAT_RESOLUTION_ACTION_V1_CANCEL,
		custodytypes.CustodyPenaltyDecision_CUSTODY_PENALTY_DECISION_HOLD:   tasktypes.PendingCheatResolutionActionV1_PENDING_CHEAT_RESOLUTION_ACTION_V1_HOLD,
	} {
		task := &recordingTask{}
		for kind := range custodytypes.CustodyPenaltyKind_name {
			err := penaltyReviewer{task}.ReviewPenaltiesFor(t.Context(), "a", custodytypes.CustodyReviewPenalties{
				PenaltyKind: custodytypes.CustodyPenaltyKind(kind), Decision: decision, PenaltyIds: []uint64{3, 4}, Reason: "r",
			})
			require.Equal(t, kind == 0, err != nil)
		}
		require.Equal(t, &tasktypes.MsgResolvePendingCheatEffect{Authority: "a", EffectIds: []uint64{3, 4}, Action: action, Reason: "r"}, task.cheat)
		require.Equal(t, &tasktypes.MsgResolveVerifierPenalty{Authority: "a", PenaltyIds: []uint64{3, 4}, Action: action, Reason: "r"}, task.verifier)
	}
	task := &recordingTask{}
	require.Error(t, penaltyReviewer{task}.ReviewPenaltiesFor(t.Context(), "a", custodytypes.CustodyReviewPenalties{PenaltyKind: 1}))
	require.Nil(t, task.cheat)
}

// The members have no tokens for a fee, so the largest review must fit into the gas
// an exempt transaction may ask for, with room for what the ante handler uses.
func TestTheLargestReviewFitsTheExemptGas(t *testing.T) {
	app := newTestApp(t)
	state, valHash := nativeTokenGenesis(t, app)
	require.NoError(t, initChain(app, state))
	commitFirstBlocks(t, app, valHash, 1)
	ctx := app.NewContextLegacy(true, cmtproto.Header{Height: 2, ChainID: SimAppChainID, Time: time.Unix(1_800_000_000, 0)})
	custody, err := app.CustodyKeeper.Custodies.Get(ctx, 1)
	require.NoError(t, err)
	custody.AllowedActions = []custodytypes.CustodyActionKind{custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_REVIEW_PENALTIES}
	require.NoError(t, app.CustodyKeeper.Custodies.Set(ctx, 1, custody))
	params, err := app.TaskKeeper.Params.Get(ctx)
	require.NoError(t, err)
	params.Verification.CheatReviewAuthority = custody.Address
	require.NoError(t, app.TaskKeeper.Params.Set(ctx, params))
	// All of them are against one node, whose history rows are as long as they get.
	// Each penalty rewrites them.
	var ids []uint64
	operator := sdk.AccAddress(append(make([]byte, 19), 1))
	worker := operator.String()
	history, standing := tasktypes.MinerCheatHistoryState{Worker: worker}, tasktypes.V1VerifierStandingState{Verifier: worker}
	for id := uint64(1); id <= 64; id++ {
		ids = append(ids, id)
		history.Entries = append(history.Entries, tasktypes.CheatHistoryEntryV1{EffectId: id, Height: 60_000_000, Tier: 3})
		standing.MissedPeriods_30D = append(standing.MissedPeriods_30D, tasktypes.V1MissedPeriodEntryV1{Period: 20_600, Height: 60_000_000, SlashedBps: 100, TrueMiss: true, PenaltyId: id})
		standing.WrongVotes_90D = append(standing.WrongVotes_90D, tasktypes.V1WrongVoteEntryV1{Period: 20_600, JudgedHeight: 60_000_000, PenaltyId: id, Tombstone: true})
		require.NoError(t, app.TaskKeeper.V1C2.PendingEffect.Set(ctx, id, tasktypes.PendingCheatEffectState{EffectId: id, Worker: worker}))
		require.NoError(t, app.TaskKeeper.V1C3.Penalty.Set(ctx, id, tasktypes.V1VerifierPendingPenaltyState{PenaltyId: id, Verifier: worker}))
	}
	require.NoError(t, app.TaskKeeper.V1C2.CheatHistory.Set(ctx, operator, history))
	require.NoError(t, app.TaskKeeper.V1C3.Standing.Set(ctx, operator, standing))
	server := custodykeeper.NewMsgServerImpl(app.CustodyKeeper)
	for _, decision := range []custodytypes.CustodyPenaltyDecision{
		custodytypes.CustodyPenaltyDecision_CUSTODY_PENALTY_DECISION_HOLD, custodytypes.CustodyPenaltyDecision_CUSTODY_PENALTY_DECISION_CANCEL,
	} {
		for _, kind := range []custodytypes.CustodyPenaltyKind{
			custodytypes.CustodyPenaltyKind_CUSTODY_PENALTY_KIND_CHEAT_EFFECT, custodytypes.CustodyPenaltyKind_CUSTODY_PENALTY_KIND_VERIFIER,
		} {
			proposed, err := server.CustodyReviewPenalties(ctx, &custodytypes.MsgCustodyReviewPenalties{
				MemberAddress: custody.MemberAddresses[0], CustodyId: 1, PenaltyKind: kind, Decision: decision, PenaltyIds: ids, Reason: "checker release",
			})
			require.NoError(t, err)
			proposal, err := app.CustodyKeeper.Proposals.Get(ctx, proposed.ProposalId)
			require.NoError(t, err)
			metered := ctx.WithGasMeter(storetypes.NewInfiniteGasMeter())
			approved, err := server.CustodyApprove(metered, &custodytypes.MsgCustodyApprove{
				MemberAddress: custody.MemberAddresses[1], ProposalId: proposal.Id, CustodyId: 1, ActionHash: proposal.ActionHash,
			})
			require.NoError(t, err)
			require.Equal(t, custodytypes.CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_EXECUTED, approved.Status)
			used := metered.GasMeter().GasConsumed()
			t.Logf("%s of 64 %s: %d gas", decision, kind, used)
			require.Less(t, used, hubtypes.RecommendedV1FeeBypassMaxGasPerCustodyTx-200_000)
		}
	}
}

// Governance may move the review of penalties, but on a chain with real value never
// to an address that one person, or two of the members, can sign for.
func TestGovernanceKeepsTheReviewOfPenaltiesWithSeveralPeople(t *testing.T) {
	app := newTestApp(t)
	state, valHash := nativeTokenGenesis(t, app)
	require.NoError(t, initChain(app, state))
	commitFirstBlocks(t, app, valHash, 1)
	custody, err := app.CustodyKeeper.Custodies.Get(app.NewContext(true), 1)
	require.NoError(t, err)
	account := custody.Address
	member := func(i byte) string { return sdk.AccAddress(append(make([]byte, 19), i)).String() }
	update := func(chainID string, members int, threshold uint32, change func(*tasktypes.TaskParamsV1)) error {
		ctx, _ := app.NewContextLegacy(true, cmtproto.Header{Height: 2, ChainID: chainID, Time: time.Unix(1_800_000_000, 0)}).CacheContext()
		custody.MemberAddresses, custody.Threshold = nil, threshold
		for i := range members {
			custody.MemberAddresses = append(custody.MemberAddresses, member(byte(i+1)))
		}
		require.NoError(t, app.CustodyKeeper.Custodies.Set(ctx, 1, custody))
		params, err := app.TaskKeeper.Params.Get(ctx)
		require.NoError(t, err)
		meta, err := app.TaskKeeper.GetTaskParamsMeta(ctx)
		require.NoError(t, err)
		params = params.WithV1Recommended(1)
		params.Verification.V1ProtocolEnabled = false
		params.Verification.CheatReviewAuthority = member(9)
		require.NoError(t, app.TaskKeeper.Params.Set(ctx, params))
		change(&params)
		_, err = taskkeeper.NewMsgServerImpl(app.TaskKeeper).UpdateTaskParams(ctx, &tasktypes.MsgUpdateTaskParams{
			Authority: authtypes.NewModuleAddress(govtypes.ModuleName).String(), ExpectedVersion: meta.ParamsVersion, Params: params,
		})
		return err
	}
	to := func(address string) func(*tasktypes.TaskParamsV1) {
		return func(p *tasktypes.TaskParamsV1) { p.Verification.CheatReviewAuthority = address }
	}
	require.ErrorContains(t, update("trueopen-1", 5, 3, to(account)), "custody 1 may not CUSTODY_ACTION_KIND_REVIEW_PENALTIES")
	custody.AllowedActions = []custodytypes.CustodyActionKind{custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_REVIEW_PENALTIES}
	require.NoError(t, update("trueopen-1", 3, 2, to(account)))
	require.ErrorContains(t, update("trueopen-1", 5, 3, to(member(1))), "is not a custody account")
	require.ErrorContains(t, update("trueopen-1", 5, 3, to("")), "is not a custody account")
	require.ErrorContains(t, update("trueopen-1", 3, 1, to(account)), "threshold must be at least 2")
	require.ErrorContains(t, update("trueopen-1", 2, 2, to(account)), "at least 3 members")
	require.NoError(t, update("trueopen-1", 2, 2, func(*tasktypes.TaskParamsV1) {}), "an update that leaves the holder alone")
	require.NoError(t, update(SimAppChainID, 1, 1, to(member(1))), "a chain without real value may do as it likes")
}

// On a chain with real value governance can neither turn off the canceller and the
// bootstrap operator nor give one of the two to a single key.
func TestGovernanceKeepsTheOtherSeatsWithSeveralPeople(t *testing.T) {
	app := newTestApp(t)
	state, valHash := nativeTokenGenesis(t, app)
	require.NoError(t, initChain(app, state))
	commitFirstBlocks(t, app, valHash, 1)
	custody, err := app.CustodyKeeper.Custodies.Get(app.NewContext(true), 1)
	require.NoError(t, err)
	gov := authtypes.NewModuleAddress(govtypes.ModuleName).String()
	member := func(i byte) string { return sdk.AccAddress(append(make([]byte, 19), i)).String() }

	for name, seat := range map[string]struct {
		needs  []custodytypes.CustodyActionKind
		update func(ctx sdk.Context, to *string) error
	}{
		"canceller_address": {
			[]custodytypes.CustodyActionKind{custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_CANCEL_TIMELOCKED, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_EXPEDITE_UPGRADE, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_ACCEPT_CANCELLER},
			func(ctx sdk.Context, to *string) error {
				params, err := app.TimelockKeeper.Params.Get(ctx)
				require.NoError(t, err)
				meta, err := app.TimelockKeeper.ParamsMeta.Get(ctx)
				require.NoError(t, err)
				params.DelaySeconds = timelocktypes.DefaultParams().DelaySeconds
				params.CancellerAddress = member(9)
				require.NoError(t, app.TimelockKeeper.Params.Set(ctx, params))
				if to != nil {
					params.CancellerAddress = *to
				}
				_, err = timelockkeeper.NewMsgServerImpl(app.TimelockKeeper).UpdateTimelockParams(ctx,
					&timelocktypes.MsgUpdateTimelockParams{Authority: gov, ExpectedVersion: meta.ParamsVersion, Params: params})
				return err
			},
		},
		"bootstrap_operator_address": {
			[]custodytypes.CustodyActionKind{
				custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_ALLOCATE_BOOTSTRAP, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_RECALL_BOOTSTRAP,
			},
			func(ctx sdk.Context, to *string) error {
				params, err := app.StakebookKeeper.Params.Get(ctx)
				require.NoError(t, err)
				meta, err := app.StakebookKeeper.ParamsMeta.Get(ctx)
				require.NoError(t, err)
				params.BootstrapOperatorAddress = member(9)
				require.NoError(t, app.StakebookKeeper.Params.Set(ctx, params))
				if to != nil {
					params.BootstrapOperatorAddress = *to
				}
				_, err = stakebookkeeper.NewMsgServerImpl(app.StakebookKeeper).UpdateStakebookParams(ctx,
					&stakebooktypes.MsgUpdateStakebookParams{Authority: gov, ExpectedVersion: meta.ParamsVersion, Params: params})
				return err
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			update := func(chainID string, members int, threshold uint32, needs []custodytypes.CustodyActionKind, to *string) error {
				ctx, _ := app.NewContextLegacy(true, cmtproto.Header{Height: 2, ChainID: chainID, Time: time.Unix(1_800_000_000, 0)}).CacheContext()
				account := custody
				account.MemberAddresses, account.Threshold, account.AllowedActions = nil, threshold, needs
				for i := range members {
					account.MemberAddresses = append(account.MemberAddresses, member(byte(i+1)))
				}
				require.NoError(t, app.CustodyKeeper.Custodies.Set(ctx, 1, account))
				return seat.update(ctx, to)
			}
			several, oneKey, nobody := custody.Address, member(1), ""
			require.NoError(t, update("trueopen-1", 3, 2, seat.needs, &several))
			for _, to := range []*string{&oneKey, &nobody} {
				require.ErrorContains(t, update("trueopen-1", 5, 3, seat.needs, to), name+": \""+*to+"\" is not a custody account")
				require.NoError(t, update(SimAppChainID, 1, 1, nil, to), "a chain without real value may do as it likes")
			}
			for i, action := range seat.needs {
				without := append(append([]custodytypes.CustodyActionKind{}, seat.needs[:i]...), seat.needs[i+1:]...)
				require.ErrorContains(t, update("trueopen-1", 5, 3, without, &several), "custody 1 may not "+action.String())
			}
			require.ErrorContains(t, update("trueopen-1", 3, 1, seat.needs, &several), "threshold must be at least 2")
			require.ErrorContains(t, update("trueopen-1", 2, 2, seat.needs, &several), "at least 3 members")
			require.NoError(t, update("trueopen-1", 2, 2, nil, nil), "an update that leaves the holder alone")
		})
	}
}
