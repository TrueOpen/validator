package keeper

import (
	"testing"

	"cosmossdk.io/collections"
	"github.com/stretchr/testify/require"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// windowEnd is the last height of the Task Builders' window in these fixtures:
// the inference deadline is 100, and half of it stays with them.
const windowEnd = uint64(50)

func (f *v1Fixture) receiptWindow(t *testing.T) {
	t.Helper()
	params, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	params = params.WithRecommendedReceiptWindow()
	params.Verification.OutageExtensionMaxBlocks = 1 // no Task Builder is heard of in these tests
	require.NoError(t, f.keeper.Params.Set(f.ctx, params))
	f.v1Params = params
	assignment, err := f.keeper.ReadTaskAssignment(f.ctx, f.taskKey)
	require.NoError(t, err)
	require.Equal(t, windowEnd, params.Verification.BuilderReceiptWindowEnd(assignment.RecordHeight, assignment.InferDeadlineHeight))
}

func (f *v1Fixture) workerReceipt(t *testing.T, height uint64) (*types.MsgSubmitInferReceiptResponse, error) {
	t.Helper()
	msg := f.receiptMsg(t)
	msg.SubmitterAddress = f.worker
	return f.server.SubmitInferReceipt(f.at(int64(height)), msg)
}

// A receipt that names one delivered file comes from a Task Builder until its
// window ends, and from either one after that.
func TestFileReceiptFromTheWorkerAfterTheWindow(t *testing.T) {
	newFixture := func(t *testing.T) *v1Fixture {
		f := newV1FixtureOn(t, newAnchorOnlyFixtureWithSchema(t, 1_000_000, true, shared.WorkerAnchorCommitmentSchemaVersionV3))
		f.receiptWindow(t)
		f.dispatch(t, 5)
		return f
	}
	builderBatch := func(t *testing.T, f *v1Fixture, height uint64) shared.MutationStatusV1 {
		response, err := f.server.BatchSubmitInferReceipts(f.at(int64(height)), &types.MsgBatchSubmitInferReceipts{
			SubmitterAddress: f.builders[0], Entries: []types.BatchReceiptEntryV1{{
				Receipt: f.receiptMsg(t).Receipt, BillingStatus: types.BillingCheckStatusV1_BILLING_CHECK_STATUS_V1_VERIFIED,
				AttestedBillingUnits: f.receiptMsg(t).Receipt.GeneratedTokenCount,
			}},
		})
		require.NoError(t, err)
		return response.Results[0].Status
	}

	t.Run("inside the window only the Task Builder", func(t *testing.T) {
		f := newFixture(t)
		_, err := f.workerReceipt(t, windowEnd)
		require.ErrorContains(t, err, "not a selected Task Builder")
		require.Equal(t, applied, builderBatch(t, f, windowEnd))
		require.Zero(t, f.meta(t).GatewayShareRule)
	})
	t.Run("the Worker after the window", func(t *testing.T) {
		f := newFixture(t)
		response, err := f.workerReceipt(t, windowEnd+1)
		require.NoError(t, err)
		require.Equal(t, applied, response.Status)
		meta := f.meta(t)
		require.Equal(t, types.UnsubmittedGatewayShareSecurityFund, meta.GatewayShareRule)
		require.Equal(t, types.BillingCheckStatusV1_BILLING_CHECK_STATUS_V1_UNCHECKED_SLOW, meta.BillingStatus)

		// The Task Builder's check in the same block changes neither.
		require.Equal(t, applied, builderBatch(t, f, windowEnd+1))
		meta = f.meta(t)
		require.True(t, meta.HasBuilderAttestation)
		require.Equal(t, types.UnsubmittedGatewayShareSecurityFund, meta.GatewayShareRule)
	})
	t.Run("without a check it is always audited", func(t *testing.T) {
		f := newFixture(t)
		_, err := f.workerReceipt(t, windowEnd+1)
		require.NoError(t, err)
		for height := windowEnd + 2; height <= f.meta(t).SlowDueHeight; height++ {
			f.block(t, height)
		}
		meta := f.meta(t)
		require.Equal(t, types.BillingCheckStatusV1_BILLING_CHECK_STATUS_V1_PENDING, meta.BillingStatus)
		decision, err := f.keeper.v1DecideDraw(f.ctx, meta, types.DrawHeightSeedState{}, bytes32(1), f.v1Params)
		require.NoError(t, err)
		require.True(t, decision.sampled)
		require.Equal(t, types.AuditTriggerKindV1_AUDIT_TRIGGER_KIND_V1_BILLING_PENDING, decision.trigger)
	})
	t.Run("the Task Builder after the window, first in the block", func(t *testing.T) {
		f := newFixture(t)
		require.Equal(t, applied, builderBatch(t, f, windowEnd+1))
		response, err := f.workerReceipt(t, windowEnd+1)
		require.NoError(t, err)
		require.Equal(t, noop, response.Status)
		require.Zero(t, f.meta(t).GatewayShareRule)
	})
	t.Run("a Task Builder still uses the batch", func(t *testing.T) {
		f := newFixture(t)
		_, err := f.server.SubmitInferReceipt(f.at(int64(windowEnd+1)), f.receiptMsg(t))
		require.ErrorContains(t, err, "MsgBatchSubmitInferReceipts")
	})
	t.Run("nobody after the deadline", func(t *testing.T) {
		f := newFixture(t)
		_, err := f.workerReceipt(t, 101)
		require.Error(t, err)
	})
	t.Run("rule off", func(t *testing.T) {
		f := newV1FixtureOn(t, newAnchorOnlyFixtureWithSchema(t, 1_000_000, true, shared.WorkerAnchorCommitmentSchemaVersionV3))
		f.dispatch(t, 5)
		_, err := f.workerReceipt(t, 99)
		require.ErrorContains(t, err, "not a selected Task Builder")
	})
}

// The Worker submits a text receipt whenever it likes; the share moves only when
// the Task Builders' window had passed.
func TestTextReceiptMovesTheShareOnlyAfterTheWindow(t *testing.T) {
	for height, want := range map[uint64]uint32{
		windowEnd: types.UnsubmittedGatewayShareRecorder, windowEnd + 1: types.UnsubmittedGatewayShareSecurityFund,
	} {
		f := newV1Fixture(t, false)
		f.receiptWindow(t)
		f.slowReceipt(t, height)
		require.Equal(t, want, f.meta(t).GatewayShareRule, height)
	}
}

// Under the rule the seventeenth unchecked receipt is taken and always audited; a
// later check does not lift that.
func TestReceiptOverTheSlowQuotaIsAudited(t *testing.T) {
	f := newV1Fixture(t, false)
	f.receiptWindow(t)
	key := v1ActorPeriodKey(f.workerKey(t), 0)
	limit := types.RecommendedMaxUnattestedSlowReceiptsPerPeriod
	require.NoError(t, f.keeper.V1.WorkerSlowCnt.Set(f.ctx, key, limit))
	f.slowReceipt(t, 10)
	meta := f.meta(t)
	require.Equal(t, types.BillingCheckStatusV1_BILLING_CHECK_STATUS_V1_PENDING, meta.BillingStatus)
	require.Zero(t, meta.SlowDueHeight)
	queued, err := f.keeper.V1.PendingDraw.Has(f.ctx, types.NewDeadlineIndexKey(10, f.taskKey))
	require.NoError(t, err)
	require.True(t, queued)

	f.verifiedReceipt(t, 11)
	meta = f.meta(t)
	require.True(t, meta.HasBuilderAttestation)
	require.Equal(t, types.BillingCheckStatusV1_BILLING_CHECK_STATUS_V1_PENDING, meta.BillingStatus)
	count, err := f.keeper.V1.WorkerSlowCnt.Get(f.ctx, key)
	require.NoError(t, err)
	require.Equal(t, limit, count)
	rows := 0
	require.NoError(t, f.keeper.V1.PendingDraw.Walk(f.ctx, nil, func(collections.Pair[uint64, []byte]) (bool, error) {
		rows++
		return false, nil
	}))
	require.Equal(t, 1, rows)
}

// The day ledger refused such an order at first. The later report still says that the
// gateway got nothing, from the settlement: the audit rows of the task may be gone by then.
func TestALateReportStillSaysWhatTheGatewayLost(t *testing.T) {
	const unit = uint64(1_000_000)
	f, stub := newFeeRule5Fixture(t, 10*unit*unit, 0)
	f.receiptWindow(t)
	f.seedPriorReceipt(t, 0, types.RecommendedDefaultFloorTierAmount)
	f.dispatch(t, 5)
	f.slowReceipt(t, windowEnd+1)
	f.verifiedReceipt(t, windowEnd+2)
	stub.fail["OnOrderFinal"] = "error"
	events := f.drawWith(t, windowEnd+2, types.RecommendedTier3AuditRateBps, false)
	require.Equal(t, []string{"order_final"}, hookFailures(events))
	rows := unreportedRows(t, f)
	require.Len(t, rows, 1)

	delete(stub.fail, "OnOrderFinal")
	require.NoError(t, f.keeper.V1.AuditMeta.Remove(f.ctx, f.taskKey))
	require.NoError(t, f.keeper.processUnreported(f.ctx, rows[0].NextAttemptHeight))
	require.Len(t, stub.flows, 1)
	require.True(t, stub.flows[0].GatewayUnpaid)
}

// The gateway share of such an order goes to the security fund, and the order
// earns the gateway nothing in the day ledger.
func TestGatewayShareGoesToTheSecurityFund(t *testing.T) {
	const unit = uint64(1_000_000)
	f, stub := newFeeRule5Fixture(t, 10*unit*unit, 0)
	f.receiptWindow(t)
	f.seedPriorReceipt(t, 0, types.RecommendedDefaultFloorTierAmount)
	f.dispatch(t, 5)
	before := f.balances()
	f.slowReceipt(t, windowEnd+1)
	f.verifiedReceipt(t, windowEnd+2)
	events := f.drawWith(t, windowEnd+2, types.RecommendedTier3AuditRateBps, false)
	require.Empty(t, hookFailures(events))

	settlement, err := f.keeper.ReadTaskSettlement(f.ctx, f.taskKey)
	require.NoError(t, err)
	require.NoError(t, types.ValidateTaskSettlementFeeRule(settlement))
	require.True(t, settlement.GatewayFeeToSecurityFund)
	require.Equal(t, shared.NewAmount(250_000), settlement.GatewayFee)
	require.Equal(t, int64(250_000), f.securityFundBalance())
	require.Equal(t, uint64(250_000), f.st.c2.securityFund)
	require.Zero(t, f.balances().rewards-before.rewards)
	require.Zero(t, f.st.earnings[settlement.GatewayFeePayee])
	require.Equal(t, int64(98*unit), f.balances().held-before.held, "the Worker is paid as always")
	f.requireConserved(t)

	require.Len(t, stub.flows, 1)
	require.True(t, stub.flows[0].GatewayUnpaid)
	require.Equal(t, 100*unit, stub.flows[0].ComputeAmount)

	response, err := (&queryServer{k: f.keeper}).Settlement(f.ctx, &types.QuerySettlementRequest{TaskId: f.taskID})
	require.NoError(t, err, "the plan is rebuilt from the row and matches its hash")
	total, toFund := uint64(0), uint64(0)
	for _, item := range response.Items {
		total += mustAmount(item.Amount)
		require.NotEqual(t, types.SettlementItemKindV1_SETTLEMENT_ITEM_KIND_V1_GATEWAY_FEE, item.Kind)
		if item.Kind == types.SettlementItemKindV1_SETTLEMENT_ITEM_KIND_V1_SECURITY_FUND {
			toFund += mustAmount(item.Amount)
			require.Empty(t, item.Beneficiary)
		}
	}
	require.Equal(t, mustAmount(settlement.OriginalReservedAmount), total)
	require.Equal(t, uint64(250_000), toFund)

	// An exported row is imported as it was, and still gives the same plan.
	exported, err := f.keeper.exportTaskSettlements(f.ctx)
	require.NoError(t, err)
	require.Len(t, exported, 1)
	encoded, err := exported[0].Marshal()
	require.NoError(t, err)
	var imported types.TaskSettlementState
	require.NoError(t, imported.Unmarshal(encoded))
	require.NoError(t, f.keeper.TaskSettlement.Remove(f.ctx, f.taskKey))
	require.NoError(t, f.keeper.WriteTaskSettlement(f.ctx, f.taskKey, imported))
	again, err := (&queryServer{k: f.keeper}).Settlement(f.ctx, &types.QuerySettlementRequest{TaskId: f.taskID})
	require.NoError(t, err)
	require.Equal(t, response.Items, again.Items)

	// Taking the flow back names it as it was recorded.
	require.NoError(t, f.keeper.setBasisOverturned(f.ctx, f.taskKey))
	require.NoError(t, f.keeper.revokeRecordedFlow(f.ctx, f.taskKey))
	require.Len(t, stub.revoked, 1)
	require.True(t, stub.revoked[0].GatewayUnpaid)
}

// A confirmed cheat pays the recording gateway what the refund left unpaid, and
// nothing when it would not have been paid.
func TestCheatPaysNoGatewayThatLostItsShare(t *testing.T) {
	for _, rule := range []uint32{types.UnsubmittedGatewayShareRecorder, types.UnsubmittedGatewayShareSecurityFund} {
		f, _ := newFeeRule5Fixture(t, 10_000_000_000_000, 0)
		meta := f.dispatch(t, 5)
		meta.Conclusion, meta.ReceiptGrossAmount = types.AuditConclusionV1_AUDIT_CONCLUSION_V1_HARD_REJECT, shared.NewAmount(100_000_000)
		meta.GatewayShareRule = rule
		require.NoError(t, f.keeper.V1.AuditMeta.Set(f.ctx, f.taskKey, meta))
		fee, _, err := f.keeper.v1UnpaidRoutingFee(f.ctx, f.taskKey)
		require.NoError(t, err)
		require.Equal(t, map[uint32]uint64{0: 250_000, 1: 0}[rule], fee)
	}
}

// The Worker's receipt is a duty, and so free of fees, exactly in the blocks in
// which the chain takes it. A mempool check looks at the block after the state.
func TestReceiptDutyMatchesTheWindow(t *testing.T) {
	file := newV1FixtureOn(t, newAnchorOnlyFixtureWithSchema(t, 1_000_000, true, shared.WorkerAnchorCommitmentSchemaVersionV3))
	text := newV1FixtureUndispatched(t, false)
	due := func(f *v1Fixture, height uint64, check bool) bool {
		msg := f.receiptMsg(t)
		msg.SubmitterAddress = f.worker
		return f.keeper.inferReceiptDue(sdkContextFrom(f.at(int64(height))).WithIsCheckTx(check), msg, height)
	}
	require.False(t, due(file, 100, false), "without the rule never")
	for _, f := range []*v1Fixture{file, text} {
		f.receiptWindow(t)
	}
	require.False(t, due(file, windowEnd, false))
	require.True(t, due(file, windowEnd+1, false))
	require.False(t, due(file, windowEnd-1, true))
	require.True(t, due(file, windowEnd, true))
	require.True(t, due(text, 10, false))
	for _, f := range []*v1Fixture{file, text} {
		require.True(t, due(f, 100, false))
		require.False(t, due(f, 101, false))
		require.True(t, due(f, 99, true))
		require.False(t, due(f, 100, true))
	}
}
