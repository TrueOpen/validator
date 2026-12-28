package keeper

import (
	"testing"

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
	params.Verification.ReceiptPendingBlocks = 150
	require.NoError(t, f.keeper.Params.Set(f.ctx, params))
	f.v1Params = params
	assignment, err := f.keeper.ReadTaskAssignment(f.ctx, f.taskKey)
	require.NoError(t, err)
	require.Equal(t, windowEnd, params.Verification.BuilderReceiptWindowEnd(assignment.RecordHeight, assignment.InferDeadlineHeight))
}

// gatewayShareRule sets field 231, which the parameters do not accept yet.
func (f *v1Fixture) gatewayShareRule(t *testing.T) {
	t.Helper()
	f.v1Params.Verification.UnsubmittedGatewayShareRule = types.UnsubmittedGatewayShareSecurityFund
	require.NoError(t, f.keeper.Params.Set(f.ctx, f.v1Params))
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
		f.gatewayShareRule(t)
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
		f.gatewayShareRule(t)
		f.slowReceipt(t, height)
		require.Equal(t, want, f.meta(t).GatewayShareRule, height)
	}
}

// The day ledger refused such an order at first. The later report still says that the
// gateway got nothing, from the settlement: the audit rows of the task may be gone by then.
func TestALateReportStillSaysWhatTheGatewayLost(t *testing.T) {
	const unit = uint64(1_000_000)
	f, stub := newFeeRule5Fixture(t, 10*unit*unit, 0)
	f.receiptWindow(t)
	f.gatewayShareRule(t)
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
	f.gatewayShareRule(t)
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

// openWindow is the parameter change that opens the window. The time a session
// takes to close must outlast the evidence of its orders.
func (f *v1Fixture) openWindow() types.TaskParamsV1 {
	next := f.v1Params.WithRecommendedReceiptWindow()
	next.Session.SessionCloseTtlBlocks = 600_000
	return next
}

// Governance can neither open the window over a short evidence retention nor
// shorten the retention under an open window.
func TestReceiptWindowKeepsTheEvidenceRetentionUp(t *testing.T) {
	const minimum = types.ReceiptWindowEvidenceRetentionMinimum
	f := newV1Fixture(t, false)
	open := f.openWindow()
	short := open
	short.Evidence.MaxEvidenceRetentionBlocks = minimum - 1
	require.ErrorContains(t, f.updateParams(short), "max_evidence_retention_blocks")
	require.NoError(t, f.updateParams(open))
	require.ErrorContains(t, f.updateParams(short), "max_evidence_retention_blocks")
	stored, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	require.Equal(t, minimum, stored.Evidence.MaxEvidenceRetentionBlocks)
	require.True(t, stored.Verification.ReceiptWindowOn())
}

// One change of the parameters may open the window and raise the retention: an
// order recorded before it keeps both of its own values and settles as before.
func TestReceiptWindowLeavesRecordedOrdersAlone(t *testing.T) {
	f := newV1FixtureOn(t, newAnchorOnlyFixtureWithSchema(t, 1_000_000, true, shared.WorkerAnchorCommitmentSchemaVersionV3))
	f.seedPriorReceipt(t, 0, types.RecommendedDefaultFloorTierAmount)
	f.dispatch(t, 5)
	require.NoError(t, f.keeper.PinTaskParams(f.ctx, f.taskKey))
	core, err := f.keeper.TaskCore.Get(f.ctx, f.taskKey)
	require.NoError(t, err)
	core.EvidenceRetentionBlocksSnapshot = f.v1Params.Evidence.MaxEvidenceRetentionBlocks
	require.NoError(t, f.keeper.TaskCore.Set(f.ctx, f.taskKey, core))
	require.NoError(t, f.updateParams(f.openWindow()))
	now, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	require.True(t, now.Verification.ReceiptWindowOn())

	_, err = f.workerReceipt(t, windowEnd+1)
	require.ErrorContains(t, err, "not a selected Task Builder", "the order has no window")
	response, err := f.server.BatchSubmitInferReceipts(f.at(int64(windowEnd+1)), &types.MsgBatchSubmitInferReceipts{
		SubmitterAddress: f.builders[0], Entries: []types.BatchReceiptEntryV1{{
			Receipt: f.receiptMsg(t).Receipt, BillingStatus: types.BillingCheckStatusV1_BILLING_CHECK_STATUS_V1_VERIFIED,
			AttestedBillingUnits: f.receiptMsg(t).Receipt.GeneratedTokenCount,
		}},
	})
	require.NoError(t, err)
	require.Equal(t, applied, response.Results[0].Status)
	require.Equal(t, types.ReceiptConfirmationV1_RECEIPT_CONFIRMATION_V1_UNSPECIFIED, f.meta(t).ReceiptConfirmation)
	f.drawWith(t, windowEnd+1, types.RecommendedTier3AuditRateBps, false)
	require.Equal(t, types.AuditConclusionV1_AUDIT_CONCLUSION_V1_UNSELECTED_PASS, f.meta(t).Conclusion)
	require.NotZero(t, mustAmount(f.batchOf(t, 0).WorkerDue))
	core, err = f.keeper.TaskCore.Get(f.ctx, f.taskKey)
	require.NoError(t, err)
	due, err := f.keeper.EvidenceCleanupIndex.Has(f.ctx, types.NewDeadlineIndexKey(core.GetTaskFinalityHeight()+f.v1Params.Evidence.MaxEvidenceRetentionBlocks, f.taskKey))
	require.NoError(t, err)
	require.True(t, due, "its evidence is kept for its own retention")
	f.requireConserved(t)
}
