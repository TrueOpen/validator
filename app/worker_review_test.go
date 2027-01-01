package app

import (
	"context"
	"fmt"
	"testing"
	"time"

	"cosmossdk.io/collections"
	storetypes "cosmossdk.io/store/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"
	"github.com/stretchr/testify/require"

	custodykeeper "github.com/TrueOpen/node/x/custody/keeper"
	custodytypes "github.com/TrueOpen/node/x/custody/types"
	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	taskkeeper "github.com/TrueOpen/node/x/task/keeper"
	tasktypes "github.com/TrueOpen/node/x/task/types"
)

const (
	reviewExecuted = custodytypes.CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_EXECUTED
	reviewFailed   = custodytypes.CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_FAILED
)

// reviewChain is a chain with the freeze rule on, whose custody account 1 holds both
// review authorities. Two of its members decide.
func reviewChain(t *testing.T) (*App, sdk.Context, custodytypes.Custody) {
	t.Helper()
	app, ctx := custodyChain(t)
	custody, err := app.CustodyKeeper.Custodies.Get(ctx, 1)
	require.NoError(t, err)
	custody.AllowedActions = append(append([]custodytypes.CustodyActionKind{}, penaltyReviewActions...), settlementReviewActions...)
	require.NoError(t, app.CustodyKeeper.Custodies.Set(ctx, 1, custody))
	params, err := app.TaskKeeper.Params.Get(ctx)
	require.NoError(t, err)
	params = MainnetTaskParams(params).WithTimeoutFaultsRecorded()
	params.Verification.CheatReviewAuthority = custody.Address
	require.NoError(t, app.TaskKeeper.Params.Set(ctx, MainnetFreezeParams(params)))
	return app, ctx, custody
}

// decide has the first member propose with propose and the second approve, and returns
// the proposal and the gas of the approval.
func decide(t *testing.T, app *App, ctx sdk.Context, custody custodytypes.Custody, propose func(custodytypes.MsgServer, string) (uint64, error)) (custodytypes.CustodyProposal, uint64) {
	t.Helper()
	server := custodykeeper.NewMsgServerImpl(app.CustodyKeeper)
	id, err := propose(server, custody.MemberAddresses[0])
	require.NoError(t, err)
	proposal, err := app.CustodyKeeper.Proposals.Get(ctx, id)
	require.NoError(t, err)
	metered := ctx.WithGasMeter(storetypes.NewInfiniteGasMeter())
	_, err = server.CustodyApprove(metered, &custodytypes.MsgCustodyApprove{
		MemberAddress: custody.MemberAddresses[1], ProposalId: id, CustodyId: 1, ActionHash: proposal.ActionHash,
	})
	require.NoError(t, err)
	proposal, err = app.CustodyKeeper.Proposals.Get(ctx, id)
	require.NoError(t, err)
	return proposal, metered.GasMeter().GasConsumed()
}

// Members decide the most orders one message can name, with the gas that is free.
func TestCustodyMembersDecideASettlementReview(t *testing.T) {
	app, ctx, custody := reviewChain(t)
	worker := testAccount(0x51)
	store := app.TaskKeeper.Freeze
	review := tasktypes.SettlementReviewCaseState{
		CaseId: 3, Kind: tasktypes.SettlementReviewKindV1_SETTLEMENT_REVIEW_KIND_V1_SETTLEMENT, Worker: worker.String(),
		Status: tasktypes.SettlementReviewStatusV1_SETTLEMENT_REVIEW_STATUS_V1_OPEN, ReviewSeconds: 1_000,
		OpenReserved: tasktypes.OrderTotalV1{Amount: shared.NewAmount(0)}, OpenUnproven: tasktypes.OrderTotalV1{Amount: shared.NewAmount(0)},
		OpenSettled: tasktypes.OrderTotalV1{Orders: 65, Amount: shared.NewAmount(65)},
	}
	require.NoError(t, store.Review.Set(ctx, 3, review))
	var ids []string
	for i := range 65 {
		id := fmt.Sprintf("%064x", i+1)
		raw, err := custodytypes.ParseTaskID(id)
		require.NoError(t, err)
		require.NoError(t, store.ReviewOrder.Set(ctx, collections.Join(uint64(3), tasktypes.Hash32Key(raw)), tasktypes.SettlementReviewOrderState{
			CaseId: 3, TaskId: raw, Settled: true, Amount: shared.NewAmount(1),
		}))
		ids = append(ids, id)
	}
	settle := func(orders ...string) (custodytypes.CustodyProposal, uint64) {
		return decide(t, app, ctx, custody, func(server custodytypes.MsgServer, member string) (uint64, error) {
			response, err := server.CustodyResolveSettlementReview(ctx, &custodytypes.MsgCustodyResolveSettlementReview{
				MemberAddress: member, CustodyId: 1, CaseId: 3, TaskIds: orders, Reason: "outputs verified",
				Decision: custodytypes.CustodySettlementDecision_CUSTODY_SETTLEMENT_DECISION_PAY,
			})
			if err != nil {
				return 0, err
			}
			return response.ProposalId, nil
		})
	}
	proposal, gas := settle(ids[:64]...)
	require.Equal(t, reviewExecuted, proposal.Status, proposal.FailureReason)
	t.Logf("64 orders: %d gas", gas)
	require.Less(t, gas, hubtypes.RecommendedV1FeeBypassMaxGasPerCustodyTx-200_000)
	for i, id := range ids {
		order, err := store.ReviewOrder.Get(ctx, collections.Join(uint64(3), tasktypes.Hash32Key(mustTaskID(t, id))))
		require.NoError(t, err)
		require.Equal(t, i < 64, order.Decision == tasktypes.SettlementReviewDecisionV1_SETTLEMENT_REVIEW_DECISION_V1_PAY, id)
	}

	proposal, _ = settle(ids[63:]...)
	require.Equal(t, reviewFailed, proposal.Status, "one of them is decided")
	require.Equal(t, "refused: FailedPrecondition", proposal.FailureReason)
	proposal, _ = settle()
	require.Equal(t, reviewExecuted, proposal.Status, proposal.FailureReason)
	after, err := store.Review.Get(ctx, 3)
	require.NoError(t, err)
	require.Equal(t, tasktypes.SettlementReviewDecisionV1_SETTLEMENT_REVIEW_DECISION_V1_PAY, after.RestDecision)
}

func mustTaskID(t *testing.T, value string) []byte {
	t.Helper()
	raw, err := custodytypes.ParseTaskID(value)
	require.NoError(t, err)
	return raw
}

func TestCustodyMembersDismissAConviction(t *testing.T) {
	app, ctx, custody := reviewChain(t)
	require.NoError(t, app.TaskKeeper.Freeze.Review.Set(ctx, 4, tasktypes.SettlementReviewCaseState{
		CaseId: 4, Kind: tasktypes.SettlementReviewKindV1_SETTLEMENT_REVIEW_KIND_V1_CONVICTION, Worker: testAccount(0x51).String(),
		Status: tasktypes.SettlementReviewStatusV1_SETTLEMENT_REVIEW_STATUS_V1_OPEN, ReviewSeconds: 1_000,
	}))
	dismiss := func() custodytypes.CustodyProposal {
		proposal, _ := decide(t, app, ctx, custody, func(server custodytypes.MsgServer, member string) (uint64, error) {
			response, err := server.CustodyResolveConvictionReview(ctx, &custodytypes.MsgCustodyResolveConvictionReview{
				MemberAddress: member, CustodyId: 1, CaseId: 4, Reason: "faulty checker",
				Decision: custodytypes.CustodyConvictionDecision_CUSTODY_CONVICTION_DECISION_DISMISS,
			})
			if err != nil {
				return 0, err
			}
			return response.ProposalId, nil
		})
		return proposal
	}
	require.Equal(t, reviewExecuted, dismiss().Status)
	review, err := app.TaskKeeper.Freeze.Review.Get(ctx, 4)
	require.NoError(t, err)
	require.Equal(t, tasktypes.ConvictionReviewDecisionV1_CONVICTION_REVIEW_DECISION_V1_DISMISS, review.Conviction)
	require.Equal(t, reviewFailed, dismiss().Status, "it is decided")
}

// A review case is found by its kind, and a Worker by both addresses.
func TestWorkerReviewerFindsTheWorker(t *testing.T) {
	app, ctx, _ := reviewChain(t)
	reviewer := workerReviewer{task: app.TaskKeeper, hub: app.HubKeeper}
	worker, service, other := testAccount(0x51).String(), testAccount(0x52).String(), testAccount(0x53).String()
	require.NoError(t, app.TaskKeeper.Freeze.Review.Set(ctx, 3, tasktypes.SettlementReviewCaseState{
		CaseId: 3, Kind: tasktypes.SettlementReviewKindV1_SETTLEMENT_REVIEW_KIND_V1_SETTLEMENT, Worker: worker,
	}))
	found, err := reviewer.SettlementCaseWorker(ctx, 3)
	require.NoError(t, err)
	require.Equal(t, worker, found)
	_, err = reviewer.ConvictionCaseWorker(ctx, 3)
	require.ErrorIs(t, err, custodytypes.ErrNotFound)
	_, err = reviewer.SettlementCaseWorker(ctx, 4)
	require.ErrorIs(t, err, custodytypes.ErrNotFound)

	for address, operator := range map[string]string{service: worker, other: other} {
		require.NoError(t, app.HubKeeper.StoreCurrentServiceAddressIndex(ctx,
			hubtypes.NewCurrentServiceAddressIndexKey(shared.ParticipantType_PARTICIPANT_TYPE_CORTEX, address),
			hubtypes.CurrentServiceAddressIndexState{
				OperatorAddress: operator, ServiceAuthorizationNonce: 1,
			}))
	}
	for address, want := range map[string]bool{worker: true, service: true, other: false, testAccount(0x54).String(): false} {
		own, err := reviewer.IsWorkerSigner(ctx, worker, address)
		require.NoError(t, err)
		require.Equal(t, want, own, address)
	}
}

// recordingReviews records what a decision becomes in x/task.
type recordingReviews struct {
	tasktypes.MsgServer
	settlement *tasktypes.MsgResolveSettlementReview
	conviction *tasktypes.MsgResolveConvictionReview
	cause      *tasktypes.MsgDismissFreezeCause
}

func (r *recordingReviews) ResolveSettlementReview(_ context.Context, m *tasktypes.MsgResolveSettlementReview) (*tasktypes.MsgResolveSettlementReviewResponse, error) {
	r.settlement = m
	return nil, nil
}

func (r *recordingReviews) ResolveConvictionReview(_ context.Context, m *tasktypes.MsgResolveConvictionReview) (*tasktypes.MsgResolveConvictionReviewResponse, error) {
	r.conviction = m
	return nil, nil
}

func (r *recordingReviews) DismissFreezeCause(_ context.Context, m *tasktypes.MsgDismissFreezeCause) (*tasktypes.MsgDismissFreezeCauseResponse, error) {
	r.cause = m
	return nil, nil
}

// The values of custody.v1 are those of task.v1, and one that is not known decides nothing.
func TestWorkerReviewerSendsTheSameDecision(t *testing.T) {
	id := fmt.Sprintf("%064x", 7)
	raw := mustTaskID(t, id)
	for value := range custodytypes.CustodySettlementDecision_name {
		msgs := &recordingReviews{}
		err := workerReviewer{msgs: msgs}.ResolveSettlementReviewFor(t.Context(), "a", custodytypes.CustodyResolveSettlementReview{
			CaseId: 3, Decision: custodytypes.CustodySettlementDecision(value), TaskIds: []string{id}, Reason: "r",
		})
		require.Equal(t, value == 0, err != nil)
		if value != 0 {
			require.Equal(t, &tasktypes.MsgResolveSettlementReview{
				Authority: "a", CaseId: 3, Decision: tasktypes.SettlementReviewDecisionV1(value), TaskIds: [][]byte{raw}, Reason: "r",
			}, msgs.settlement)
		}
	}
	for value := range custodytypes.CustodyConvictionDecision_name {
		msgs := &recordingReviews{}
		err := workerReviewer{msgs: msgs}.ResolveConvictionReviewFor(t.Context(), "a", custodytypes.CustodyResolveConvictionReview{
			CaseId: 4, Decision: custodytypes.CustodyConvictionDecision(value), Reason: "r",
		})
		require.Equal(t, value == 0, err != nil)
		if value != 0 {
			require.Equal(t, &tasktypes.MsgResolveConvictionReview{
				Authority: "a", CaseId: 4, Decision: tasktypes.ConvictionReviewDecisionV1(value), Reason: "r",
			}, msgs.conviction)
		}
	}
	for value := range custodytypes.CustodyFreezeCause_name {
		msgs := &recordingReviews{}
		err := workerReviewer{msgs: msgs}.DismissFreezeCauseFor(t.Context(), "a", custodytypes.CustodyDismissFreezeCause{
			WorkerAddress: "w", FreezeId: 6, Cause: custodytypes.CustodyFreezeCause(value), TaskId: id, Reason: "r",
		})
		require.Equal(t, value == 0, err != nil)
		if value != 0 {
			require.Equal(t, &tasktypes.MsgDismissFreezeCause{
				Authority: "a", Worker: "w", FreezeId: 6, Kind: tasktypes.FreezeCauseKindV1(value), TaskId: raw, Reason: "r",
			}, msgs.cause)
		}
	}
}

// On a chain with real value governance cannot give the settlement reviews to one key.
func TestGovernanceKeepsTheSettlementReviewWithSeveralPeople(t *testing.T) {
	app, simulated, custody := reviewChain(t)
	hub, err := app.HubKeeper.Params.Get(simulated)
	require.NoError(t, err)
	hub = MainnetHubParams(hub) // the V1 protocol and the periods of the parameters need it
	require.NoError(t, app.HubKeeper.Params.Set(simulated, hub))
	key := testAccount(0x51).String()
	update := func(chainID, to string, change func(*custodytypes.Custody)) error {
		ctx, _ := simulated.WithBlockHeader(cmtproto.Header{Height: 3, ChainID: chainID, Time: time.Unix(1_800_000_000, 0)}).WithChainID(chainID).CacheContext()
		account := custody
		account.Threshold, account.MemberAddresses = 3, nil
		for i := range byte(5) {
			account.MemberAddresses = append(account.MemberAddresses, testAccount(0x61+i).String())
		}
		change(&account)
		require.NoError(t, app.CustodyKeeper.Custodies.Set(ctx, 1, account))
		params, err := app.TaskKeeper.Params.Get(ctx)
		require.NoError(t, err)
		params.Session.SessionCloseTtlBlocks = 600_000
		params.Verification.SettlementReviewAuthority = testAccount(0x59).String()
		require.NoError(t, app.TaskKeeper.Params.Set(ctx, params))
		params.Verification.SettlementReviewAuthority = to
		meta, err := app.TaskKeeper.GetTaskParamsMeta(ctx)
		require.NoError(t, err)
		_, err = taskkeeper.NewMsgServerImpl(app.TaskKeeper).UpdateTaskParams(ctx, &tasktypes.MsgUpdateTaskParams{
			Authority: authtypes.NewModuleAddress(govtypes.ModuleName).String(), ExpectedVersion: meta.ParamsVersion, Params: params,
		})
		return err
	}
	same := func(*custodytypes.Custody) {}
	refused := "verification.settlement_review_authority"
	require.NoError(t, update("trueopen-1", custody.Address, same))
	require.ErrorContains(t, update("trueopen-1", key, same), refused)
	require.ErrorContains(t, update("trueopen-1", custody.Address, func(c *custodytypes.Custody) { c.Threshold = 2 }), refused)
	require.ErrorContains(t, update("trueopen-1", custody.Address, func(c *custodytypes.Custody) { c.AllowedActions = penaltyReviewActions }),
		"custody 1 may not CUSTODY_ACTION_KIND_RESOLVE_SETTLEMENT_REVIEW")
}
