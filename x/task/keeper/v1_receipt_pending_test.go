package keeper

import (
	"context"
	"encoding/hex"
	"testing"

	"cosmossdk.io/collections"
	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/wire/dispatch"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

const (
	outputHeld        = types.ReceiptDeliveryCheckV1_RECEIPT_DELIVERY_CHECK_V1_OUTPUT_HELD
	outputNotReceived = types.ReceiptDeliveryCheckV1_RECEIPT_DELIVERY_CHECK_V1_OUTPUT_NOT_RECEIVED
	refundedReceipt   = types.AuditConclusionV1_AUDIT_CONCLUSION_V1_RECEIPT_UNCONFIRMED
	// waitStart is the height of the Worker's receipt in these tests.
	waitStart = windowEnd + 1
)

// recordedBy names builders[0] as the gateway that recorded the order.
func (f *v1Fixture) recordedBy(t *testing.T, gateway string) {
	t.Helper()
	budget, err := f.keeper.TaskBudget.Get(f.ctx, f.taskKey)
	require.NoError(t, err)
	budget.RoutingFeePayee = gateway
	require.NoError(t, f.keeper.TaskBudget.Set(f.ctx, f.taskKey, budget))
}

// waitingFile is an image order whose receipt the Worker submitted, waitingText
// a text order whose receipt was one too many.
func waitingFile(t *testing.T) *v1Fixture {
	f := newV1FixtureOn(t, newAnchorOnlyFixtureWithSchema(t, 1_000_000, true, shared.WorkerAnchorCommitmentSchemaVersionV3))
	return f.waiting(t)
}

func waitingText(t *testing.T) *v1Fixture {
	f := newV1FixtureUndispatched(t, false)
	require.NoError(t, f.keeper.V1.WorkerSlowCnt.Set(f.ctx, v1ActorPeriodKey(f.workerKey(t), 0), types.RecommendedMaxUnattestedSlowReceiptsPerPeriod))
	return f.waiting(t)
}

func (f *v1Fixture) waiting(t *testing.T) *v1Fixture {
	t.Helper()
	f.receiptWindow(t)
	f.recordedBy(t, f.builders[0])
	f.seedPriorReceipt(t, 0, types.RecommendedDefaultFloorTierAmount)
	f.dispatch(t, 5)
	response, err := f.workerReceipt(t, waitStart)
	require.NoError(t, err)
	require.Equal(t, applied, response.Status)
	return f
}

func (f *v1Fixture) check(t *testing.T, height uint64, builder string, delivery types.ReceiptDeliveryCheckV1) shared.MutationStatusV1 {
	t.Helper()
	item := types.SlowReceiptAttestationV1{TaskId: f.taskID, DeliveryCheck: delivery}
	if delivery != outputNotReceived {
		item.BillingStatus = types.BillingCheckStatusV1_BILLING_CHECK_STATUS_V1_VERIFIED
		item.AttestedBillingUnits = f.receiptMsg(t).Receipt.GeneratedTokenCount
	}
	return f.checkItem(t, height, builder, item)
}

func (f *v1Fixture) checkItem(t *testing.T, height uint64, builder string, item types.SlowReceiptAttestationV1) shared.MutationStatusV1 {
	t.Helper()
	response, err := f.server.AttestSlowReceipts(f.at(int64(height)), &types.MsgAttestSlowReceipts{
		SubmitterAddress: builder, Items: []types.SlowReceiptAttestationV1{item},
	})
	require.NoError(t, err)
	return response.Results[0].Status
}

func (f *v1Fixture) gatewayCounts(t *testing.T) []types.GatewayReceiptCountState {
	t.Helper()
	response, err := (&queryServer{k: f.keeper}).GatewayReceiptCounts(f.ctx, &types.QueryGatewayReceiptCountsRequest{BuilderAddress: f.builders[0]})
	require.NoError(t, err)
	return response.Counts
}

func (f *v1Fixture) requireCounts(t *testing.T, confirmed, notReceived, lapsed uint64) {
	t.Helper()
	require.Equal(t, []types.GatewayReceiptCountState{{
		BuilderAddress: f.builders[0], Receipts: 1, WorkerSubmitted: 1, Confirmed: confirmed, NotReceived: notReceived, Lapsed: lapsed,
	}}, f.gatewayCounts(t))
}

// requireSoundGenesis exports the V1 rows and checks them.
func (f *v1Fixture) requireSoundGenesis(t *testing.T) types.GenesisState {
	t.Helper()
	var genesis types.GenesisState
	require.NoError(t, f.keeper.exportV1Genesis(f.ctx, &genesis))
	require.NoError(t, types.ValidateV1Genesis(genesis))
	return genesis
}

func (f *v1Fixture) requireRefunded(t *testing.T, how types.ReceiptConfirmationV1) {
	t.Helper()
	meta := f.meta(t)
	require.Equal(t, how, meta.ReceiptConfirmation)
	require.Equal(t, refundedReceipt, meta.Conclusion)
	require.Zero(t, meta.SlowDueHeight)
	require.Zero(t, meta.DrawHeight)
	balance, frozen := f.sessionBalance(t)
	require.Equal(t, v1Reserved, balance, "the user has everything back")
	require.Zero(t, frozen)
	settlement, err := f.keeper.ReadTaskSettlement(f.ctx, f.taskKey)
	require.NoError(t, err)
	require.Equal(t, settlement.OriginalReservedAmount, settlement.RefundAmount)
	require.Empty(t, f.st.earnings)
	require.Zero(t, f.balances().held)
	require.Equal(t, []uint64{5}, f.st.revoked, "the dispatch no longer counts")
	require.Empty(t, f.hooks.sampled)
	batch := f.batchOf(t, 0)
	require.Zero(t, batch.OpenTaskCount)
	require.Zero(t, mustAmount(batch.WorkerDue))
	queued, err := v1AnyDue(f.ctx, f.keeper.V1.SlowReceiptDue)
	require.NoError(t, err)
	require.False(t, queued)
	f.requireConserved(t)
	f.requireSoundGenesis(t)
}

// ---- waiting ---------------------------------------------------------------------

func TestReceiptWaitsForTheRecordingGateway(t *testing.T) {
	for name, start := range map[string]func(*testing.T) *v1Fixture{"file": waitingFile, "text over the quota": waitingText} {
		t.Run(name, func(t *testing.T) {
			f := start(t)
			meta := f.meta(t)
			require.Equal(t, receiptPending, meta.ReceiptConfirmation)
			require.Equal(t, types.BillingCheckStatusV1_BILLING_CHECK_STATUS_V1_UNCHECKED_SLOW, meta.BillingStatus)
			require.Equal(t, waitStart+150, meta.SlowDueHeight)
			require.Zero(t, meta.AnchorHeight, "it is not queued for the draw")
			require.False(t, meta.OutputConfirmedByGateway)
			require.Zero(t, f.batchOf(t, 0).OpenTaskCount, "the rest of the batch does not wait for it")
			f.requireCounts(t, 0, 0, 0)
			f.requireSoundGenesis(t)

			slow, err := f.keeper.V1.WorkerSlowCnt.Get(f.ctx, v1ActorPeriodKey(f.workerKey(t), 0))
			if name == "file" {
				require.True(t, errIsNotFound(err), "it takes no place of the quota")
			} else {
				require.NoError(t, err)
				require.Equal(t, types.RecommendedMaxUnattestedSlowReceiptsPerPeriod, slow)
			}
			count, _, err := f.keeper.v1FenwickPrefix(f.ctx, f.workerKey(t), 0, meta.DispatchSeq)
			require.NoError(t, err)
			require.Equal(t, uint64(1), count, "only the prior receipt is in the tree")

			response, err := (&queryServer{k: f.keeper}).TaskBillingAttestation(f.ctx, &types.QueryTaskBillingAttestationRequest{TaskId: f.taskID})
			require.NoError(t, err)
			require.Equal(t, receiptPending, response.ReceiptConfirmation)
			require.Equal(t, meta.SlowDueHeight, response.CheckDueHeight)
		})
	}
}

// A wait never ends before the inference deadline (100 here).
func TestReceiptWaitLastsToTheDeadline(t *testing.T) {
	f := newV1FixtureOn(t, newAnchorOnlyFixtureWithSchema(t, 1_000_000, true, shared.WorkerAnchorCommitmentSchemaVersionV3))
	f.receiptWindow(t)
	f.v1Params.Verification.ReceiptPendingBlocks = 10
	require.NoError(t, f.keeper.Params.Set(f.ctx, f.v1Params))
	f.dispatch(t, 5)
	_, err := f.workerReceipt(t, waitStart)
	require.NoError(t, err)
	require.Equal(t, uint64(100), f.meta(t).SlowDueHeight)
}

// ---- the check -------------------------------------------------------------------

func TestConfirmedReceiptIsDrawnAndPaid(t *testing.T) {
	for name, start := range map[string]func(*testing.T) *v1Fixture{"file": waitingFile, "text over the quota": waitingText} {
		t.Run(name, func(t *testing.T) {
			f := start(t)
			require.Equal(t, applied, f.check(t, 60, f.builders[0], outputHeld))
			meta := f.meta(t)
			require.Equal(t, receiptConfirmed, meta.ReceiptConfirmation)
			require.True(t, meta.HasBuilderAttestation)
			require.Zero(t, meta.OutageExtUsed)
			require.Equal(t, uint64(60), meta.AnchorHeight)
			count, _, err := f.keeper.v1FenwickPrefix(f.ctx, f.workerKey(t), 0, meta.DispatchSeq)
			require.NoError(t, err)
			require.Equal(t, uint64(2), count)
			f.requireCounts(t, 1, 0, 0)
			f.requireSoundGenesis(t)

			f.drawWith(t, 60, types.RecommendedTier3AuditRateBps, false)
			require.Equal(t, types.AuditConclusionV1_AUDIT_CONCLUSION_V1_UNSELECTED_PASS, f.meta(t).Conclusion)
			batch := f.batchOf(t, 0)
			require.Zero(t, batch.OpenTaskCount)
			require.NotZero(t, mustAmount(batch.WorkerDue))
			require.Equal(t, int64(mustAmount(batch.WorkerDue)), f.balances().held)
			require.Empty(t, f.st.revoked)
			require.Equal(t, noop, f.check(t, 70, f.builders[0], outputNotReceived), "what was paid stays paid")
			f.requireConserved(t)
			f.requireSoundGenesis(t)
		})
	}
}

func TestReceiptIsRefundedWhenNoOutputArrived(t *testing.T) {
	for name, start := range map[string]func(*testing.T) *v1Fixture{"file": waitingFile, "text over the quota": waitingText} {
		t.Run(name, func(t *testing.T) {
			f := start(t)
			require.Equal(t, applied, f.check(t, 60, f.builders[0], outputNotReceived))
			f.requireRefunded(t, receiptNotReceived)
			f.requireCounts(t, 0, 1, 0)
			require.Equal(t, noop, f.check(t, 61, f.builders[0], outputHeld), "a refunded order stays refunded")
			f.requireRefunded(t, receiptNotReceived)
		})
	}
}

func TestReceiptIsRefundedWithoutACheck(t *testing.T) {
	for name, start := range map[string]func(*testing.T) *v1Fixture{"file": waitingFile, "text over the quota": waitingText} {
		t.Run(name, func(t *testing.T) {
			f := start(t)
			for height := waitStart + 1; f.meta(t).ReceiptConfirmation == receiptPending; height++ {
				require.Less(t, height, waitStart+200)
				f.block(t, height)
			}
			f.requireRefunded(t, receiptLapsed)
			f.requireCounts(t, 0, 0, 1)
			require.Equal(t, noop, f.check(t, 400, f.builders[0], outputHeld))
			f.requireRefunded(t, receiptLapsed)
		})
	}
}

// An outage moves the end of the wait by the blocks it lasted, up to
// outage_extension_max_blocks; then the order is refunded all the same.
func TestReceiptWaitIsExtendedByAnOutage(t *testing.T) {
	for name, c := range map[string]struct{ outage, want uint64 }{
		"within the allowance": {outage: 40, want: 39},
		"past the allowance":   {outage: 100, want: 60},
	} {
		t.Run(name, func(t *testing.T) {
			f := newV1FixtureOn(t, newAnchorOnlyFixtureWithSchema(t, 1_000_000, true, shared.WorkerAnchorCommitmentSchemaVersionV3))
			f.receiptWindow(t)
			f.recordedBy(t, f.builders[0])
			f.v1Params.Verification.OutageExtensionMaxBlocks = 60
			require.NoError(t, f.keeper.Params.Set(f.ctx, f.v1Params))
			f.dispatch(t, 5)
			f.quietBlocks(t, 6, waitStart-1)
			_, err := f.workerReceipt(t, waitStart)
			require.NoError(t, err)
			due := f.meta(t).SlowDueHeight
			require.Equal(t, waitStart+150, due)

			for height := waitStart + 1; height < due+c.want; height++ {
				ctx := f.at(int64(height))
				require.NoError(t, f.keeper.v1BeginBlock(ctx))
				if start := waitStart + 10; height == start || (c.outage > 60 && height == start+50) {
					_, err := f.setOutage(height, types.MsgSetInfraOutage{Active: true, MaxDurationBlocks: min(c.outage, 50), SubmitterAddress: f.builders[0]})
					require.NoError(t, err)
				}
				if height%15 == 0 {
					require.NoError(t, f.heartbeat(height, height, f.builders[1]))
				}
				require.NoError(t, f.keeper.v1EndBlock(ctx))
				require.Equal(t, receiptPending, f.meta(t).ReceiptConfirmation, "at %d", height)
			}
			require.Equal(t, due+c.want, f.meta(t).SlowDueHeight)
			require.Equal(t, c.want, f.meta(t).OutageExtUsed)
			f.block(t, due+c.want)
			f.requireRefunded(t, receiptLapsed)
		})
	}
}

// Only the recording gateway decides, and only by saying which case it is.
func TestCheckOfAWaitingReceiptThatDecidesNothing(t *testing.T) {
	f := waitingFile(t)
	want := f.meta(t)
	units := f.receiptMsg(t).Receipt.GeneratedTokenCount
	verified := types.BillingCheckStatusV1_BILLING_CHECK_STATUS_V1_VERIFIED
	for name, tc := range map[string]struct {
		builder string
		item    types.SlowReceiptAttestationV1
		status  shared.MutationStatusV1
	}{
		"another Task Builder holds it": {f.builders[1], types.SlowReceiptAttestationV1{BillingStatus: verified, AttestedBillingUnits: units, DeliveryCheck: outputHeld}, noop},
		"another Task Builder does not": {f.builders[1], types.SlowReceiptAttestationV1{DeliveryCheck: outputNotReceived}, noop},
		"no statement":                  {f.builders[0], types.SlowReceiptAttestationV1{BillingStatus: verified, AttestedBillingUnits: units}, rejected},
		"unknown statement":             {f.builders[0], types.SlowReceiptAttestationV1{BillingStatus: verified, AttestedBillingUnits: units, DeliveryCheck: 3}, rejected},
		"held without a billing check":  {f.builders[0], types.SlowReceiptAttestationV1{DeliveryCheck: outputHeld}, rejected},
		"not received with units":       {f.builders[0], types.SlowReceiptAttestationV1{AttestedBillingUnits: units, DeliveryCheck: outputNotReceived}, rejected},
	} {
		tc.item.TaskId = f.taskID
		require.Equal(t, tc.status, f.checkItem(t, 60, tc.builder, tc.item), name)
		require.Equal(t, want, f.meta(t), name)
	}
	f.requireCounts(t, 0, 0, 0)
}

// The batch message checks a waiting receipt as well; it cannot submit one with
// the statement that nothing arrived.
func TestReceiptBatchChecksAWaitingReceipt(t *testing.T) {
	entry := func(t *testing.T, f *v1Fixture) shared.MutationStatusV1 {
		response, err := f.server.BatchSubmitInferReceipts(f.at(60), &types.MsgBatchSubmitInferReceipts{
			SubmitterAddress: f.builders[0], Entries: []types.BatchReceiptEntryV1{{Receipt: f.receiptMsg(t).Receipt, DeliveryCheck: outputNotReceived}},
		})
		require.NoError(t, err)
		return response.Results[0].Status
	}
	f := waitingFile(t)
	require.Equal(t, applied, entry(t, f))
	f.requireRefunded(t, receiptNotReceived)

	fresh := newV1FixtureOn(t, newAnchorOnlyFixtureWithSchema(t, 1_000_000, true, shared.WorkerAnchorCommitmentSchemaVersionV3))
	fresh.receiptWindow(t)
	fresh.recordedBy(t, fresh.builders[0])
	fresh.dispatch(t, 5)
	require.Equal(t, rejected, entry(t, fresh))
	require.Zero(t, fresh.meta(t).ReceiptHeight)
}

// OUTPUT_NOT_RECEIVED is no way out for a receipt that does not wait.
func TestOrdinarySlowReceiptIgnoresTheStatement(t *testing.T) {
	f := newV1Fixture(t, false)
	f.receiptWindow(t)
	f.recordedBy(t, f.builders[0])
	f.slowReceipt(t, 10)
	require.Equal(t, types.ReceiptConfirmationV1_RECEIPT_CONFIRMATION_V1_UNSPECIFIED, f.meta(t).ReceiptConfirmation)
	require.Equal(t, rejected, f.check(t, 11, f.builders[0], outputNotReceived))
	require.Equal(t, applied, f.check(t, 12, f.builders[1], types.ReceiptDeliveryCheckV1_RECEIPT_DELIVERY_CHECK_V1_UNSPECIFIED))
	require.True(t, f.meta(t).HasBuilderAttestation)
	require.Equal(t, uint64(0), f.gatewayCounts(t)[0].WorkerSubmitted)
}

// ---- the storage confirmation ----------------------------------------------------

// pendingHub serves the recording gateway's service key.
type pendingHub struct {
	v1HubStub
	key hubtypes.CurrentServiceKeySnapshot
}

func (h pendingHub) GetDispatchServiceProofKey(ctx context.Context, role shared.ParticipantType, operator string) (hubtypes.CurrentServiceKeySnapshot, error) {
	if role == shared.ParticipantType_PARTICIPANT_TYPE_BUILDER && operator == h.key.OperatorAddress {
		return h.key, nil
	}
	return h.v1HubStub.GetDispatchServiceProofKey(ctx, role, operator)
}

func TestStorageConfirmationHoldsTheGatewayToIt(t *testing.T) {
	key := c4PrivateKey("storage confirmation service key")
	for name, tc := range map[string]struct {
		change  func(*types.OutputStorageConfirmationV1)
		hub     func(*hubtypes.CurrentServiceKeySnapshot)
		counted bool
	}{
		"valid":           {counted: true},
		"other retention": {change: func(c *types.OutputStorageConfirmationV1) { c.RetentionUntilHeight++ }},
		"other nonce":     {change: func(c *types.OutputStorageConfirmationV1) { c.ServiceAuthorizationNonce++ }},
		"no signature":    {change: func(c *types.OutputStorageConfirmationV1) { c.ServiceSignature = nil }},
		"revoked key": {hub: func(s *hubtypes.CurrentServiceKeySnapshot) {
			s.Status, s.RevokedHeight = hubtypes.ServiceKeyStatusRevoked, 40
		}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newV1FixtureOn(t, newAnchorOnlyFixtureWithSchema(t, 1_000_000, true, shared.WorkerAnchorCommitmentSchemaVersionV3))
			f.receiptWindow(t)
			f.recordedBy(t, f.builders[0])
			f.dispatch(t, 5)
			snapshot := hubtypes.CurrentServiceKeySnapshot{
				ParticipantType: shared.ParticipantTypeBuilder, OperatorAddress: f.builders[0],
				ServicePubkey: hex.EncodeToString(key.PubKey().SerializeCompressed()), AuthorizationNonce: c4Nonce,
				Status: hubtypes.ServiceKeyStatusActive,
			}
			if tc.hub != nil {
				tc.hub(&snapshot)
			}
			f.keeper.hubKeeper = pendingHub{v1HubStub: f.keeper.hubKeeper.(v1HubStub), key: snapshot}
			f.server = msgServer{k: f.keeper}

			core, err := f.keeper.TaskCore.Get(f.ctx, f.taskKey)
			require.NoError(t, err)
			msg := f.receiptMsg(t)
			msg.SubmitterAddress = f.worker
			confirmation := types.OutputStorageConfirmationV1{ServiceAuthorizationNonce: c4Nonce, RetentionUntilHeight: 50_000}
			digest, err := types.OutputStorageConfirmationDigest(sdkChainID(f.ctx), f.builders[0], core.SessionId, msg.Receipt, confirmation)
			require.NoError(t, err)
			confirmation.ServiceSignature = dispatch.SignDigest(key, digest)
			if tc.change != nil {
				tc.change(&confirmation)
			}
			msg.OutputConfirmation = &confirmation
			response, err := f.server.SubmitInferReceipt(f.at(int64(waitStart)), msg)
			require.NoError(t, err, "a bad confirmation never costs the receipt")
			require.Equal(t, applied, response.Status)
			require.Equal(t, tc.counted, f.meta(t).OutputConfirmedByGateway)
			f.requireSoundGenesis(t)

			if tc.counted {
				require.Equal(t, rejected, f.check(t, 60, f.builders[0], outputNotReceived), "it said that it stored the output")
				require.Equal(t, receiptPending, f.meta(t).ReceiptConfirmation)
				require.Equal(t, applied, f.check(t, 61, f.builders[0], outputHeld))
			} else {
				require.Equal(t, applied, f.check(t, 60, f.builders[0], outputNotReceived))
			}
		})
	}
}

// ---- the Worker batch --------------------------------------------------------------

// The batch of the period goes on without the waiting task. What the task earns
// later follows the batch: held with it, paid at once after it, or forfeited.
func TestConfirmedReceiptRejoinsItsBatch(t *testing.T) {
	const before = uint64(700)
	for name, status := range map[string]types.WorkerBatchStatusV1{
		"queued": batchQueued, "paid": batchSettled, "forfeited": batchForfeitedCheat,
	} {
		t.Run(name, func(t *testing.T) {
			f := waitingText(t)
			key := collections.Join(f.workerKey(t), uint64(0))
			batch := f.batchOf(t, 0)
			batch.Status, batch.WorkerDue = status, shared.NewAmount(before)
			if status == batchSettled {
				paid := shared.NewAmount(before)
				batch.PaidAmount = &paid
			}
			if status == batchForfeitedCheat {
				batch.WorkerDue = shared.NewAmount(0)
			}
			require.NoError(t, f.keeper.WriteWorkerBatch(f.ctx, key, batch))

			require.Equal(t, applied, f.check(t, 60, f.builders[0], outputHeld))
			f.drawWith(t, 60, types.RecommendedTier3AuditRateBps, false)
			member, err := f.keeper.WorkerBatchTask.Get(f.ctx, f.taskKey)
			require.NoError(t, err)
			require.True(t, member.Final)
			net := mustAmount(member.WorkerNet)
			require.NotZero(t, net)
			batch = f.batchOf(t, 0)
			require.Zero(t, batch.OpenTaskCount)
			require.Equal(t, status, batch.Status)
			switch status {
			case batchQueued:
				require.Equal(t, before+net, mustAmount(batch.WorkerDue))
				require.Equal(t, int64(net), f.balances().held)
				require.Zero(t, f.st.earnings[f.worker])
			case batchSettled:
				require.Equal(t, before+net, mustAmount(batch.WorkerDue))
				require.Equal(t, before+net, mustAmount(*batch.PaidAmount), "a later cheat takes all of it back")
				require.Zero(t, f.balances().held)
				require.Equal(t, net, f.st.earnings[f.worker])
			case batchForfeitedCheat:
				require.Zero(t, mustAmount(batch.WorkerDue))
				require.Equal(t, net, mustAmount(batch.ForfeitedAmount))
				require.Equal(t, int64(net), f.securityFundBalance())
				require.Zero(t, f.st.earnings[f.worker])
			}
			f.requireConserved(t)
		})
	}
}

// Confirmed and paid first, the task is taken back with the batch.
func TestRejoinedEarningsAreTakenBackWithTheBatch(t *testing.T) {
	const before = uint64(700)
	f := waitingText(t)
	key := collections.Join(f.workerKey(t), uint64(0))
	batch, paid := f.batchOf(t, 0), shared.NewAmount(before)
	batch.Status, batch.WorkerDue, batch.PaidAmount = batchSettled, shared.NewAmount(before), &paid
	require.NoError(t, f.keeper.WriteWorkerBatch(f.ctx, key, batch))
	require.Equal(t, applied, f.check(t, 60, f.builders[0], outputHeld))
	f.drawWith(t, 60, types.RecommendedTier3AuditRateBps, false)
	want := before + f.st.earnings[f.worker]
	require.Greater(t, want, before)

	f.bond(f.worker, 1_000_000)
	hub, ok := f.keeper.hubKeeper.(V1ConsequenceHubKeeper)
	require.True(t, ok)
	forfeited, clawed, err := f.keeper.v1ForfeitTriggerBatch(f.at(70), hub, types.PendingCheatEffectState{
		EffectId: 1, Worker: f.worker, TriggerPeriod: 0, EffectKind: types.PendingCheatEffectKindV1_PENDING_CHEAT_EFFECT_KIND_V1_CHEAT,
	}, f.workerKey(t), bytes32(0x55), 70)
	require.NoError(t, err)
	require.Zero(t, forfeited)
	require.Equal(t, want, clawed)
}

func TestReceiptWaitEnd(t *testing.T) {
	const limit = types.ReceiptPendingMaximum
	for name, c := range map[string]struct{ wait, deadline, want uint64 }{
		"the wait ends last":                {9_000, 100 + 8_999, 9_100},
		"both at once":                      {9_000, 9_100, 9_100},
		"the deadline comes last":           {9_000, 9_101, 9_101},
		"the longest wait":                  {limit, 200, 100 + limit},
		"a deadline at the limit":           {150, 100 + limit, 100 + limit},
		"a deadline one block past it":      {150, 101 + limit, 100 + limit},
		"both at the limit and further out": {limit, 1 << 40, 100 + limit},
	} {
		got, err := receiptWaitEnd(100, c.wait, c.deadline)
		require.NoError(t, err, name)
		require.Equal(t, c.want, got, name)
	}
	_, err := receiptWaitEnd(100, 0, 200)
	require.Error(t, err)
	_, err = receiptWaitEnd(1<<64-1-150, 150, 0)
	require.Error(t, err)
}

// The Worker's bond stays while a receipt waits, also once its batch is paid.
func TestWaitingReceiptIsAnOpenObligation(t *testing.T) {
	f := waitingFile(t)
	f.keeper = f.keeper.WithV1AuditHooks(v1C2CompleteHooks{NewV1ConsequenceHooks(f.keeper, nil)}) // they close the audit
	f.server = msgServer{k: f.keeper}
	require.NoError(t, f.keeper.AddWorkerActiveTaskIndex(f.ctx, f.worker, f.taskID)) // the record does so
	batch := f.batchOf(t, 0)
	batch.Status = batchSettled
	require.NoError(t, f.keeper.WriteWorkerBatch(f.ctx, collections.Join(f.workerKey(t), uint64(0)), batch))
	open, err := f.keeper.WorkerHasOpenObligations(f.ctx, f.worker)
	require.NoError(t, err)
	require.True(t, open)
	require.Equal(t, applied, f.check(t, 60, f.builders[0], outputNotReceived))
	open, err = f.keeper.WorkerHasOpenObligations(f.ctx, f.worker)
	require.NoError(t, err)
	require.False(t, open)
}

// Exported while the task is out of its batch, it still rejoins it afterwards. A
// batch that is gone, which its member rows rule out, leaves the Worker paid
// with the task.
func TestRejoinAfterImportAndWithoutABatch(t *testing.T) {
	for _, gone := range []bool{false, true} {
		f := waitingFile(t)
		genesis := f.requireSoundGenesis(t)
		var err error
		genesis.Params = f.v1Params
		genesis.WorkerBatches, err = collectMapValues(f.ctx, f.keeper.WorkerBatch)
		require.NoError(t, err)
		genesis.WorkerBatchTasks, err = collectMapValues(f.ctx, f.keeper.WorkerBatchTask)
		require.NoError(t, err)
		require.True(t, genesis.WorkerBatchTasks[0].Final)
		require.NoError(t, f.keeper.WorkerBatch.Clear(f.ctx, nil))
		require.NoError(t, f.keeper.WorkerBatchTask.Clear(f.ctx, nil))
		require.NoError(t, f.keeper.WorkerBatchTaskIndex.Clear(f.ctx, nil))
		require.NoError(t, f.keeper.V1.AuditMeta.Clear(f.ctx, nil))
		require.NoError(t, f.keeper.V1.SlowReceiptDue.Clear(f.ctx, nil))
		require.NoError(t, f.keeper.initV1Genesis(f.ctx, genesis))
		require.NoError(t, f.keeper.rebuildWorkerBatchIndexes(f.ctx, genesis))
		if gone {
			require.NoError(t, f.keeper.WorkerBatch.Clear(f.ctx, nil))
		}

		require.Equal(t, applied, f.check(t, 60, f.builders[0], outputHeld))
		f.drawWith(t, 60, types.RecommendedTier3AuditRateBps, false)
		require.Equal(t, types.AuditConclusionV1_AUDIT_CONCLUSION_V1_UNSELECTED_PASS, f.meta(t).Conclusion)
		if gone {
			require.NotZero(t, f.st.earnings[f.worker])
			require.Zero(t, f.balances().held)
		} else {
			require.Equal(t, int64(mustAmount(f.batchOf(t, 0).WorkerDue)), f.balances().held)
			require.NotZero(t, f.balances().held)
		}
		f.requireConserved(t)
	}
}

// ---- the rest of the chain -------------------------------------------------------

// Closed in quarantine a waiting receipt is refunded and counted as lapsed.
func TestWaitingReceiptClosedInQuarantine(t *testing.T) {
	f := waitingFile(t)
	meta := f.meta(t)
	due := types.NewDeadlineIndexKey(meta.SlowDueHeight, f.taskKey)
	meta.QueueFailures = types.V1QueueFailureQuarantineThreshold - 1
	require.NoError(t, f.keeper.V1.AuditMeta.Set(f.ctx, f.taskKey, meta))
	queue := types.V1QueueKindV1_V1_QUEUE_KIND_V1_SLOW_RECEIPT
	require.NoError(t, f.keeper.v1NoteTaskQueueFailure(f.at(int64(meta.SlowDueHeight)), queue, due, meta.SlowDueHeight))
	require.True(t, f.quarantined(t, queue))
	f.requireSoundGenesis(t)

	height := meta.SlowDueHeight + 1
	require.NoError(t, f.keeper.v1CloseQuarantinedTask(f.at(int64(height)), f.taskKey, f.meta(t), height))
	meta = f.meta(t)
	require.Equal(t, receiptLapsed, meta.ReceiptConfirmation)
	require.Equal(t, height, meta.ForceClosedHeight)
	balance, frozen := f.sessionBalance(t)
	require.Equal(t, v1Reserved, balance)
	require.Zero(t, frozen)
	f.requireCounts(t, 0, 0, 1)
	require.Equal(t, noop, f.check(t, height+1, f.builders[0], outputHeld))
	f.requireSoundGenesis(t)
}

func TestWaitingReceiptGenesis(t *testing.T) {
	f := waitingFile(t)
	genesis := f.requireSoundGenesis(t)
	require.Len(t, genesis.GatewayReceiptCounts, 1)

	target := newV1FixtureUndispatched(t, false)
	require.NoError(t, target.keeper.initV1Genesis(target.ctx, types.GenesisState{
		Params: f.v1Params, TaskAuditMetas: genesis.TaskAuditMetas, GatewayReceiptCounts: genesis.GatewayReceiptCounts,
		WorkerPeriodPruneDues: genesis.WorkerPeriodPruneDues,
	}))
	again := target.requireSoundGenesis(t)
	require.Equal(t, genesis.TaskAuditMetas, again.TaskAuditMetas)
	require.Equal(t, genesis.GatewayReceiptCounts, again.GatewayReceiptCounts)
	queued, err := target.keeper.V1.SlowReceiptDue.Has(target.ctx, types.NewDeadlineIndexKey(f.meta(t).SlowDueHeight, f.taskKey))
	require.NoError(t, err)
	require.True(t, queued)

	for name, change := range map[string]func(*types.GenesisState){
		"wait without an end":    func(g *types.GenesisState) { g.TaskAuditMetas[0].SlowDueHeight = 0 },
		"wait that is concluded": func(g *types.GenesisState) { g.TaskAuditMetas[0].Conclusion = refundedReceipt },
		"confirmed unchecked":    func(g *types.GenesisState) { g.TaskAuditMetas[0].ReceiptConfirmation = receiptConfirmed },
		"lapsed but open":        func(g *types.GenesisState) { g.TaskAuditMetas[0].ReceiptConfirmation = receiptLapsed },
		"refund without a wait": func(g *types.GenesisState) {
			g.TaskAuditMetas[0].ReceiptConfirmation, g.TaskAuditMetas[0].Conclusion = 0, refundedReceipt
		},
		"unknown":    func(g *types.GenesisState) { g.TaskAuditMetas[0].ReceiptConfirmation = 9 },
		"more ends":  func(g *types.GenesisState) { g.GatewayReceiptCounts[0].Lapsed = 2 },
		"more waits": func(g *types.GenesisState) { g.GatewayReceiptCounts[0].WorkerSubmitted = 2 },
		"no gateway": func(g *types.GenesisState) { g.GatewayReceiptCounts[0].BuilderAddress = "" },
		"duplicate counters": func(g *types.GenesisState) {
			g.GatewayReceiptCounts = append(g.GatewayReceiptCounts, g.GatewayReceiptCounts[0])
		},
	} {
		bad := f.requireSoundGenesis(t)
		change(&bad)
		require.Error(t, types.ValidateV1Genesis(bad), name)
	}
}

// Nothing outside the wait can conclude a task that way.
func TestReceiptUnconfirmedIsNoAuditConclusion(t *testing.T) {
	f := newV1Fixture(t, false)
	f.verifiedReceipt(t, 10)
	f.drawWith(t, 10, types.BasisPointsMaximum, true)
	require.ErrorIs(t, f.conclude(t, 20, V1AuditOutcome{Conclusion: refundedReceipt}), types.ErrInvalidAuditConclusion)
	require.False(t, v1ConclusionPaysWorker(refundedReceipt))
}

// The counters go with the period, and there are none while the rule is off.
func TestGatewayReceiptCountersArePruned(t *testing.T) {
	f := waitingFile(t)
	raw, err := f.keeper.sessionAddressToStore("builder", f.builders[0])
	require.NoError(t, err)
	key := v1ActorPeriodKey(raw, 0)
	due := waitStart + 2*v1PeriodBlocks + 150
	scheduled, err := f.keeper.V1.PruneDue.Has(f.ctx, collections.Join3(due, v1BuilderPruneActor(key.K1()), uint64(0)))
	require.NoError(t, err)
	require.True(t, scheduled)
	require.NoError(t, f.keeper.v1PruneWorkerPeriods(f.at(int64(due)), due, 100, v1PeriodBlocks))
	require.Empty(t, f.gatewayCounts(t))
	// A check that comes later counts for nothing and still confirms.
	require.Equal(t, applied, f.check(t, due, f.builders[0], outputHeld))
	require.Empty(t, f.gatewayCounts(t))

	off := newV1Fixture(t, false)
	off.recordedBy(t, off.builders[0])
	off.slowReceipt(t, 10)
	require.Empty(t, off.gatewayCounts(t))
	require.Zero(t, off.meta(t).ReceiptConfirmation)
}
