package keeper

import (
	"testing"

	"github.com/stretchr/testify/require"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// recordRefusals sets max_refused_receipt_records_per_period.
func (f *v1Fixture) recordRefusals(t *testing.T, limit uint32) {
	t.Helper()
	params, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	params.Verification.MaxRefusedReceiptRecordsPerPeriod = limit
	require.NoError(t, params.Validate())
	require.NoError(t, f.keeper.Params.Set(f.ctx, params))
	f.v1Params = params
}

// overQuotaFixture is a task whose Worker holds the period's maximum of unchecked
// slow receipts, and may have one refused receipt recorded.
func overQuotaFixture(t *testing.T) *v1Fixture {
	t.Helper()
	f := newV1FixtureUndispatched(t, false)
	f.recordRefusals(t, 1)
	f.dispatch(t, 5)
	require.NoError(t, f.keeper.V1.WorkerSlowCnt.Set(f.ctx, v1ActorPeriodKey(f.workerKey(t), 0), types.RecommendedMaxUnattestedSlowReceiptsPerPeriod))
	return f
}

func (f *v1Fixture) refusals(t *testing.T) []types.WorkerRefusedReceiptCountState {
	t.Helper()
	response, err := (&queryServer{k: f.keeper}).WorkerRefusedReceipts(f.ctx, &types.QueryWorkerRefusedReceiptsRequest{Worker: f.worker})
	require.NoError(t, err)
	return response.Counts
}

func (f *v1Fixture) refusalCount(recorded, expired uint32) []types.WorkerRefusedReceiptCountState {
	return []types.WorkerRefusedReceiptCountState{{Worker: f.worker, Recorded: recorded, Expired: expired}}
}

func (f *v1Fixture) refusedReceipt(t *testing.T, height uint64) {
	t.Helper()
	response, err := f.server.SubmitInferReceipt(f.at(int64(height)), f.receiptMsg(t))
	require.NoError(t, err)
	require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_REJECTED, response.Status)
}

func (f *v1Fixture) refusalRecorded(t *testing.T) bool {
	t.Helper()
	recorded, err := f.keeper.TaskReceiptRefused.Has(f.ctx, f.taskKey)
	require.NoError(t, err)
	return recorded
}

func TestReceiptOverTheQuotaIsNotAnInferenceTimeout(t *testing.T) {
	f := overQuotaFixture(t)
	f.refusedReceipt(t, 10)
	require.True(t, f.refusalRecorded(t))
	require.Equal(t, types.TaskPhase_TASK_PHASE_INFER_PENDING, mustCore(t, f.anchorOnlyFixture).TaskPhase)
	count, err := f.keeper.V1.WorkerSlowCnt.Get(f.ctx, v1ActorPeriodKey(f.workerKey(t), 0))
	require.NoError(t, err)
	require.Equal(t, types.RecommendedMaxUnattestedSlowReceiptsPerPeriod, count, "a refused receipt is no slow receipt")
	require.Equal(t, f.refusalCount(1, 0), f.refusals(t))
	_, err = f.server.SubmitInferReceipt(f.at(11), f.receiptMsg(t))
	require.ErrorIs(t, err, types.ErrSlowChannelQuotaExceeded, "the refusal is recorded once")

	result := f.timeOutInference(t)
	require.Empty(t, *f.faults)
	require.Equal(t, shared.NewAmount(f.reserved), result.RefundAmount)
	require.Equal(t, []uint64{5}, f.st.revoked, "the dispatch of height 5 is not counted")
	require.False(t, f.refusalRecorded(t), "the record ends with the task")
	require.Equal(t, f.refusalCount(1, 1), f.refusals(t))
}

// Without a receipt the deadline is the Worker's fault, whatever its quota.
func TestNoReceiptOverTheQuotaIsAnInferenceTimeout(t *testing.T) {
	f := overQuotaFixture(t)
	other := f.receiptMsg(t)
	other.Receipt.GenerationParamsDigest = append([]byte(nil), other.Receipt.GenerationParamsDigest...)
	other.Receipt.GenerationParamsDigest[0] ^= 1
	_, err := f.server.SubmitInferReceipt(f.at(10), other)
	require.Error(t, err)
	require.False(t, f.refusalRecorded(t), "a receipt that is not of the order is no receipt")

	f.timeOutInference(t)
	require.Len(t, *f.faults, 1)
	require.Equal(t, hubtypes.FaultTypeWorkerInferTimeout, (*f.faults)[0].FaultType)
	require.Empty(t, f.st.revoked)
}

// The refusal closes nothing: until the deadline the receipt is accepted from a Task
// Builder, and from the Worker once its quota has room.
func TestReceiptIsAcceptedAfterTheRefusal(t *testing.T) {
	f := overQuotaFixture(t)
	f.refusedReceipt(t, 10)
	f.verifiedReceipt(t, 11)
	require.Equal(t, uint64(11), f.meta(t).ReceiptHeight)
	require.False(t, f.refusalRecorded(t))
	require.Equal(t, f.refusalCount(0, 0), f.refusals(t), "its place in the limit is given back")

	g := overQuotaFixture(t)
	g.refusedReceipt(t, 10)
	require.NoError(t, g.keeper.v1AddSlowCount(g.ctx, g.worker, 0, -1))
	g.slowReceipt(t, 11)
	require.Equal(t, uint64(11), g.meta(t).ReceiptHeight)
}

// Above the limit, and without one, a refusal is not recorded.
func TestReceiptOverTheRecordLimitIsAnInferenceTimeout(t *testing.T) {
	for _, limit := range []uint32{0, 1} {
		f := newV1FixtureUndispatched(t, false)
		f.recordRefusals(t, limit)
		f.dispatch(t, 5)
		key := v1ActorPeriodKey(f.workerKey(t), 0)
		require.NoError(t, f.keeper.V1.WorkerSlowCnt.Set(f.ctx, key, types.RecommendedMaxUnattestedSlowReceiptsPerPeriod))
		if limit != 0 {
			require.NoError(t, f.keeper.V1.WorkerRefused.Set(f.ctx, key, f.refusalCount(limit, 0)[0]))
		}
		_, err := f.server.SubmitInferReceipt(f.at(10), f.receiptMsg(t))
		require.ErrorIs(t, err, types.ErrSlowChannelQuotaExceeded)
		require.False(t, f.refusalRecorded(t))
		f.timeOutInference(t)
		require.Len(t, *f.faults, 1)
	}
}

func TestRefusedReceiptGenesis(t *testing.T) {
	f := overQuotaFixture(t)
	f.refusedReceipt(t, 10)
	genesis := f.requireSoundGenesis(t)
	require.Equal(t, f.refusalCount(1, 0), genesis.WorkerRefusedReceiptCounts)
	require.Equal(t, [][]byte{f.taskID}, genesis.RefusedReceiptTaskIds)

	target := newV1FixtureUndispatched(t, false)
	require.NoError(t, target.keeper.initV1Genesis(target.ctx, types.GenesisState{
		Params: f.v1Params, TaskAuditMetas: genesis.TaskAuditMetas, WorkerPeriodDispatchSeqs: genesis.WorkerPeriodDispatchSeqs,
		WorkerPeriodPruneDues:      genesis.WorkerPeriodPruneDues,
		WorkerRefusedReceiptCounts: genesis.WorkerRefusedReceiptCounts, RefusedReceiptTaskIds: genesis.RefusedReceiptTaskIds,
	}))
	again := target.requireSoundGenesis(t)
	require.Equal(t, genesis.WorkerRefusedReceiptCounts, again.WorkerRefusedReceiptCounts)
	require.Equal(t, genesis.RefusedReceiptTaskIds, again.RefusedReceiptTaskIds)

	for name, change := range map[string]func(*types.GenesisState){
		"more expired":   func(g *types.GenesisState) { g.WorkerRefusedReceiptCounts[0].Expired = 2 },
		"no Worker":      func(g *types.GenesisState) { g.WorkerRefusedReceiptCounts[0].Worker = "" },
		"duplicate task": func(g *types.GenesisState) { g.RefusedReceiptTaskIds = append(g.RefusedReceiptTaskIds, f.taskID) },
		"short task id":  func(g *types.GenesisState) { g.RefusedReceiptTaskIds[0] = f.taskID[:31] },
	} {
		bad := f.requireSoundGenesis(t)
		change(&bad)
		require.Error(t, types.ValidateV1Genesis(bad), name)
	}
}

func fileReceiptFixture(t *testing.T, limit uint32) *v1Fixture {
	t.Helper()
	f := newV1FixtureOn(t, newAnchorOnlyFixtureWithSchema(t, 1_000_000, true, shared.WorkerAnchorCommitmentSchemaVersionV3))
	f.recordRefusals(t, limit)
	f.dispatch(t, 5)
	return f
}

// The Worker of an image order may not have its receipt accepted, but having sent it
// in time it did not miss the deadline.
func TestRefusedReceiptOfAFileIsNotAnInferenceTimeout(t *testing.T) {
	f := fileReceiptFixture(t, 1)
	msg := &types.MsgSubmitInferReceipt{SubmitterAddress: f.worker, Receipt: types.InferReceiptV3{TaskId: f.taskID}}
	require.True(t, dutyOpen(f.at(8), f.keeper, msg))
	response, err := f.workerReceipt(t, 10)
	require.NoError(t, err)
	require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_REJECTED, response.Status)
	require.Zero(t, f.meta(t).ReceiptHeight)
	require.Equal(t, f.refusalCount(1, 0), f.refusals(t))
	require.False(t, dutyOpen(f.at(11), f.keeper, msg), "the refusal is recorded once")
	_, err = f.workerReceipt(t, 11)
	require.ErrorIs(t, err, types.ErrSlowChannelQuotaExceeded)

	result := f.timeOutInference(t)
	require.Empty(t, *f.faults)
	require.Equal(t, shared.NewAmount(f.reserved), result.RefundAmount)
	require.Equal(t, []uint64{5}, f.st.revoked)
	require.Equal(t, f.refusalCount(1, 1), f.refusals(t))
}

func TestRefusedReceiptOfAFileOverTheLimitIsAnInferenceTimeout(t *testing.T) {
	f := fileReceiptFixture(t, 1)
	require.NoError(t, f.keeper.V1.WorkerRefused.Set(f.ctx, v1ActorPeriodKey(f.workerKey(t), 0), f.refusalCount(1, 0)[0]))
	require.False(t, dutyOpen(f.at(8), f.keeper, &types.MsgSubmitInferReceipt{SubmitterAddress: f.worker, Receipt: types.InferReceiptV3{TaskId: f.taskID}}))
	_, err := f.workerReceipt(t, 10)
	require.ErrorIs(t, err, types.ErrSlowChannelQuotaExceeded)
	require.False(t, f.refusalRecorded(t))
	f.timeOutInference(t)
	require.Len(t, *f.faults, 1)
}

func TestRefusedReceiptOfAFileIsAcceptedFromATaskBuilder(t *testing.T) {
	f := fileReceiptFixture(t, 1)
	_, err := f.workerReceipt(t, 10)
	require.NoError(t, err)
	receipt := f.receiptMsg(t).Receipt
	response, err := f.server.BatchSubmitInferReceipts(f.at(11), &types.MsgBatchSubmitInferReceipts{
		SubmitterAddress: f.builders[0], Entries: []types.BatchReceiptEntryV1{{
			Receipt: receipt, BillingStatus: types.BillingCheckStatusV1_BILLING_CHECK_STATUS_V1_VERIFIED,
			AttestedBillingUnits: receipt.GeneratedTokenCount,
		}},
	})
	require.NoError(t, err)
	require.Equal(t, applied, response.Results[0].Status)
	require.Equal(t, uint64(11), f.meta(t).ReceiptHeight)
	require.Equal(t, f.refusalCount(0, 0), f.refusals(t))
}
