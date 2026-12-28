package keeper

import (
	"testing"
	"time"

	storetypes "cosmossdk.io/store/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

const (
	drawnKind   = types.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_DRAWN
	renewalKind = types.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_RENEWAL
)

// renewalFixture calls the two hooks for orders of one group.
type renewalFixture struct {
	*dispatchFixture
	t      *testing.T
	anchor []byte
	last   byte
}

// newRenewalFixture records a drawn order through the message server.
func newRenewalFixture(t *testing.T) *renewalFixture {
	t.Helper()
	f, _ := newFeeRule5DispatchFixture(t)
	entry := f.entry(t, f.feeRule5Order(t, 0, 0), f.hub.builders[0])
	result, err := f.recordEntry(entry)
	require.NoError(t, err)
	require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, result.Status)
	return &renewalFixture{dispatchFixture: f, t: t, anchor: entry.Record.TaskId}
}

func (f *renewalFixture) group() types.RenewalGroupState {
	f.t.Helper()
	group, err := f.keeper.Econ.RenewalGroups.Get(f.ctx, types.NewTaskKey(f.anchor))
	require.NoError(f.t, err)
	return group
}

func (f *renewalFixture) used() uint64 { return mustAmount(f.group().Used) }

// setAnchor makes the anchor an order of another size.
func (f *renewalFixture) setAnchor(largest uint64) types.TaskDispatchBasisState {
	f.t.Helper()
	key := types.NewTaskKey(f.anchor)
	core, err := f.keeper.TaskCore.Get(f.ctx, key)
	require.NoError(f.t, err)
	core.OrderValue = shared.NewAmount(largest)
	require.NoError(f.t, f.keeper.TaskCore.Set(f.ctx, key, core))
	group := f.group()
	group.Used, group.RenewalCount = shared.NewAmount(0), 0
	require.NoError(f.t, f.keeper.Econ.RenewalGroups.Set(f.ctx, key, group))
	basis, err := f.keeper.Econ.DispatchBasis.Get(f.ctx, key)
	require.NoError(f.t, err)
	return basis
}

func (f *renewalFixture) renew(largest uint64) (types.TaskDispatchBasisState, bool) {
	f.t.Helper()
	f.last++
	id := bytes32(0xa0 + f.last)
	core, err := f.keeper.TaskCore.Get(f.ctx, types.NewTaskKey(f.anchor))
	require.NoError(f.t, err)
	core.TaskId, core.OrderValue = id, shared.NewAmount(largest)
	require.NoError(f.t, f.keeper.TaskCore.Set(f.ctx, types.NewTaskKey(id), core))
	admission := dispatchOrderAdmission{core: core}
	copy(admission.taskID[:], id)
	basis := types.TaskDispatchBasisState{TaskId: id, Kind: renewalKind, AnchorTaskIdOrZero32: f.anchor}
	over, err := f.keeper.admitRenewal(f.ctx, admission, types.DispatchRecordState{}, basis)
	require.NoError(f.t, err)
	basis.RenewalOverLimit = over
	return basis, over
}

func (f *renewalFixture) settle(basis types.TaskDispatchBasisState, compute uint64) uint64 {
	f.t.Helper()
	counted, err := f.keeper.settleRenewal(f.ctx, basis, compute)
	require.NoError(f.t, err)
	return counted
}

func (f *renewalFixture) wait(d time.Duration) {
	ctx := sdk.UnwrapSDKContext(f.ctx)
	f.ctx = sdk.WrapSDKContext(ctx.WithBlockTime(ctx.BlockTime().Add(d)))
}

func TestDrawnOrderOpensItsGroup(t *testing.T) {
	f := newRenewalFixture(t)
	core, err := f.keeper.TaskCore.Get(f.ctx, types.NewTaskKey(f.anchor))
	require.NoError(t, err)
	require.Equal(t, types.RenewalGroupState{
		AnchorTaskId: f.anchor, WorkerAddress: f.worker, ModelId: core.ModelId, ProfileVersion: core.ProfileVersion,
		PayerAddress: core.UserAddress, SessionId: core.SessionId, StartTime: uint64(sdk.UnwrapSDKContext(f.ctx).BlockTime().Unix()),
		Used: shared.NewAmount(0),
	}, f.group())
	basis, err := f.keeper.Econ.DispatchBasis.Get(f.ctx, types.NewTaskKey(f.anchor))
	require.NoError(t, err)
	require.Zero(t, f.settle(basis, 0), "a refunded order")
	require.Zero(t, f.used())
}

// One draw counts for the limit at most, the drawn order included, in whatever
// order its renewals settle.
func TestRenewalGroupAmountLimit(t *testing.T) {
	const limit = types.RecommendedRenewalMaxAmount
	f := newRenewalFixture(t)
	require.Equal(t, uint64(limit), f.settle(f.setAnchor(10*limit), 9*limit), "a large drawn order")
	_, over := f.renew(1)
	require.True(t, over)

	f = newRenewalFixture(t)
	anchor := f.setAnchor(limit / 2)
	first, over := f.renew(limit / 4)
	require.False(t, over)
	second, over := f.renew(limit)
	require.False(t, over)
	total := f.settle(second, limit-10) + f.settle(anchor, limit/2)
	require.Equal(t, uint64(limit), total, "the second one has what the first left")
	require.Zero(t, f.settle(first, limit/4))
	require.Equal(t, uint64(limit), f.used())
	last, over := f.renew(1)
	require.True(t, over)
	require.Zero(t, f.settle(last, 1))
	require.Equal(t, uint32(2), uint32(f.group().RenewalCount))
}

// An order in flight takes nothing from one that settles before it.
func TestRenewalInFlightSetsNothingAside(t *testing.T) {
	const limit = types.RecommendedRenewalMaxAmount
	f := newRenewalFixture(t)
	anchor := f.setAnchor(limit)
	renewal, over := f.renew(limit - 10)
	require.False(t, over)
	require.Equal(t, uint64(100), f.settle(anchor, 100))
	require.Equal(t, uint64(50), f.settle(renewal, 50))
	require.Equal(t, uint64(150), f.used())
}

// renewedEntry is an entry of the next order of the session whose ticket keeps the
// Worker of the drawn order.
func (f *renewalFixture) renewedEntry(sequence uint64) *types.DispatchEntryV1 {
	t := f.t
	t.Helper()
	entry := f.entry(t, f.feeRule5Order(t, sequence, 0), f.hub.builders[0])
	key := f.hub.keys[f.hub.builders[0]]
	ticket, record := entry.WinnerTicket, entry.Record
	ticket.StickyAnchorSequence, ticket.StickyRunCount = 0, uint32(sequence)+1
	signDispatchTestMaterial(t, dispatchTicketMessageName, ticket, key, func(signature []byte) { ticket.BuilderServiceSignature = signature })
	hash, err := dispatchMaterialDigest(dispatchTicketMessageName, ticket)
	require.NoError(t, err)
	entry.Accept.DispatchTicketHash = hash[:]
	signDispatchTestMaterial(t, dispatchAcceptMessageName, entry.Accept, f.hub.keys[f.worker], func(signature []byte) { entry.Accept.ServiceSignature = signature })
	record.StickyAnchorSequence, record.StickyRunCount, record.DispatchTicketHash = 0, uint32(sequence)+1, hash[:]
	record.Rounds[0].Attempts[0].DispatchTicketHash = hash[:]
	signDispatchTestMaterial(t, dispatchRecordMessageName, record, key, func(signature []byte) { record.BuilderServiceSignature = signature })
	return entry
}

// A recorded renewal carries the answer of its group, through the message server.
func TestRecordedRenewalPastTheLimit(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*renewalFixture)
		over   bool
	}{
		"within both limits": {func(*renewalFixture) {}, false},
		"the amount is used up": {func(f *renewalFixture) {
			group := f.group()
			group.Used = shared.NewAmount(types.RecommendedRenewalMaxAmount)
			require.NoError(f.t, f.keeper.Econ.RenewalGroups.Set(f.ctx, types.NewTaskKey(f.anchor), group))
		}, true},
		"the time is over": {func(f *renewalFixture) {
			f.wait(time.Duration(types.RecommendedRenewalWindowSeconds+1) * time.Second)
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newRenewalFixture(t)
			tc.change(f)
			entry := f.renewedEntry(1)
			result, err := f.recordEntry(entry)
			require.NoError(t, err)
			require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, result.Status, result.String())
			basis, err := f.keeper.Econ.DispatchBasis.Get(f.ctx, entry.Record.TaskId)
			require.NoError(t, err)
			require.Equal(t, renewalKind, basis.Kind)
			require.Equal(t, f.anchor, basis.AnchorTaskIdOrZero32)
			require.Equal(t, tc.over, basis.RenewalOverLimit)
		})
	}
}

// Removing a task of another fee rule costs what it did without fee rule 5.
func TestFeeRule5CleanupIsFreeForOtherTasks(t *testing.T) {
	f := newRenewalFixture(t)
	ctx := sdk.UnwrapSDKContext(f.ctx).WithGasMeter(storetypes.NewGasMeter(1 << 40))
	require.NoError(t, f.keeper.removeFeeRule5Rows(ctx, types.NewTaskKey(bytes32(0x77))))
	require.Zero(t, ctx.GasMeter().GasConsumed())
}

func TestRenewalWindow(t *testing.T) {
	f := newRenewalFixture(t)
	f.settle(f.setAnchor(10), 10)
	f.wait(time.Duration(types.RecommendedRenewalWindowSeconds) * time.Second)
	basis, over := f.renew(10)
	require.False(t, over, "the last second of the window")
	f.wait(time.Second)
	_, late := f.renew(10)
	require.True(t, late)
	require.Equal(t, uint64(10), f.settle(basis, 10), "it was in time when it was admitted")
}

// A missing group never fails an order, and one order still has the limit.
func TestRenewalWithoutItsGroup(t *testing.T) {
	f := newRenewalFixture(t)
	basis, _ := f.renew(10)
	require.NoError(t, f.keeper.Econ.RenewalGroups.Remove(f.ctx, types.NewTaskKey(f.anchor)))
	_, over := f.renew(10)
	require.False(t, over)
	require.Equal(t, uint64(types.RecommendedRenewalMaxAmount), f.settle(basis, 1<<62))
}

// The settlement of a drawn order goes through the limit.
func TestSettlementAppliesTheGroupLimit(t *testing.T) {
	f, stub := newFeeRule5Fixture(t, 1_000_000*types.RecommendedRenewalMaxAmount, 0)
	params, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	require.NoError(t, f.keeper.Params.Set(f.ctx, params.WithFeeRuleV5()))
	settlement, events := f.settleUnselected(t)
	require.Empty(t, hookFailures(events))
	require.Equal(t, types.EmissionExclusionReasonV1_EMISSION_EXCLUSION_REASON_V1_RENEWAL_LIMIT, settlement.EmissionExclusionReason)
	require.Equal(t, shared.NewAmount(types.RecommendedRenewalMaxAmount), settlement.EmissionAmount)
	require.Greater(t, mustAmount(settlement.ComputeAmount), uint64(types.RecommendedRenewalMaxAmount), "the order is paid in full")
	require.Equal(t, uint64(types.RecommendedRenewalMaxAmount), stub.flows[0].ComputeAmount)
	f.requireConserved(t)
}

func TestRenewalGroupIsRemovedWithItsAnchor(t *testing.T) {
	f := newRenewalFixture(t)
	key := types.NewTaskKey(f.anchor)
	require.NoError(t, f.keeper.removeCompactedTaskDetails(f.ctx, key, nil))
	_, err := f.keeper.Econ.RenewalGroups.Get(f.ctx, key)
	require.True(t, errIsNotFound(err))
}

// A genesis must not bring a group whose anchor is gone: nothing would remove it.
func TestRenewalGroupGenesisNeedsItsAnchor(t *testing.T) {
	f := newRenewalFixture(t)
	var exported types.GenesisState
	require.NoError(t, f.keeper.exportFeeRule5Genesis(f.ctx, &exported))
	require.Len(t, exported.FeeRule_5.RenewalGroups, 1)
	require.Equal(t, f.group(), exported.FeeRule_5.RenewalGroups[0])
	genesis := types.DefaultGenesis()
	genesis.FeeRule_5 = &types.FeeRule5GenesisState{RenewalGroups: exported.FeeRule_5.RenewalGroups}
	require.ErrorContains(t, genesis.Validate(), "no anchor task")
}

// The rows of a drawn order stay until its renewals are gone, however long one of them is
// open or waits for the day ledger: they all share the limit that its group counts.
func TestAnAnchorIsCleanedAfterItsRenewals(t *testing.T) {
	const limit = types.RecommendedRenewalMaxAmount
	f := newRenewalFixture(t)
	anchor := types.NewTaskKey(f.anchor)
	var renewals []types.TaskDispatchBasisState
	for sequence := uint64(1); sequence <= 2; sequence++ {
		entry := f.renewedEntry(sequence)
		result, err := f.recordEntry(entry)
		require.NoError(t, err)
		require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, result.Status, result.String())
		basis, err := f.keeper.Econ.DispatchBasis.Get(f.ctx, entry.Record.TaskId)
		require.NoError(t, err)
		require.Equal(t, renewalKind, basis.Kind)
		renewals = append(renewals, basis)
	}
	f.settle(f.setAnchor(1), 0)

	height := uint64(sdk.UnwrapSDKContext(f.ctx).BlockHeight()) + 1_000_000
	f.ctx = sdk.WrapSDKContext(sdk.UnwrapSDKContext(f.ctx).WithBlockHeight(int64(height)))
	cleaned := func(id []byte) bool {
		t.Helper()
		key := types.NewTaskKey(id)
		core, err := f.keeper.TaskCore.Get(f.ctx, key)
		require.NoError(t, err)
		due := core.GetTaskFinalityHeight()
		require.NoError(t, addDeadlineIndex(f.ctx, f.keeper.EvidenceCleanupIndex, key, due))
		progress, err := f.keeper.runTaskCleanup(f.ctx, types.NewSessionStoreKey(core.SessionId), key, due, 1_000)
		require.NoError(t, err)
		has, err := f.keeper.Econ.DispatchBasis.Has(f.ctx, key)
		require.NoError(t, err)
		require.Equal(t, progress.done, !has)
		return progress.done
	}
	valid := func() {
		t.Helper()
		var genesis types.GenesisState
		require.NoError(t, f.keeper.exportFeeRule5Genesis(f.ctx, &genesis))
		bases := map[string]bool{}
		for _, row := range genesis.FeeRule_5.DispatchBases {
			bases[string(row.TaskId)] = true
		}
		for _, row := range genesis.FeeRule_5.DispatchBases {
			require.True(t, row.Kind != renewalKind || bases[string(row.AnchorTaskIdOrZero32)])
		}
		fresh := newV1FixtureUndispatched(t, false)
		require.NoError(t, fresh.keeper.initFeeRule5Genesis(fresh.ctx, genesis))
		before, err := f.keeper.hasRenewals(f.ctx, anchor)
		require.NoError(t, err)
		after, err := fresh.keeper.hasRenewals(fresh.ctx, anchor)
		require.NoError(t, err)
		require.Equal(t, before, after, "after an import")
	}
	final := func(id []byte) {
		t.Helper()
		key, zero := types.NewTaskKey(id), shared.NewAmount(0)
		core, err := f.keeper.TaskCore.Get(f.ctx, key)
		require.NoError(t, err)
		core.FinalityStatus = shared.TaskFinalityStatusV1_TASK_FINALITY_STATUS_V1_FINAL
		core.XTaskFinalityHeight = &types.TaskCoreState_TaskFinalityHeight{TaskFinalityHeight: 123}
		require.NoError(t, f.keeper.TaskCore.Set(f.ctx, key, core))
		require.NoError(t, f.keeper.WriteTaskSettlement(f.ctx, id, types.TaskSettlementState{
			TaskId: id, TaskFinalityHeight: 123, WorkerGross: zero, WorkerMaintenance: zero, WorkerNet: zero, VerifierSlotGross: zero,
			MaintenanceFee: zero, RefundAmount: zero, OriginalReservedAmount: zero, GasReimbursedTotal: zero,
		}))
		require.NoError(t, f.keeper.TaskRoundSummary.Set(f.ctx, key, types.TaskRoundSummaryState{
			TaskId: id, XRoundsClosedHeight: &types.TaskRoundSummaryState_RoundsClosedHeight{RoundsClosedHeight: 123},
			XSettlementFactsCutoffHeight: &types.TaskRoundSummaryState_SettlementFactsCutoffHeight{SettlementFactsCutoffHeight: 123},
		}))
	}

	_, batch, batchKey, found, err := f.keeper.workerBatchOfTask(f.ctx, anchor)
	require.NoError(t, err)
	require.True(t, found)
	batch.Status = batchSettled
	require.NoError(t, f.keeper.WorkerBatch.Set(f.ctx, batchKey, batch))
	final(f.anchor)
	require.False(t, cleaned(f.anchor), "both renewals are open")
	// The first renewal settles after that, and the day ledger refuses it.
	first, second := renewals[0], renewals[1]
	final(first.TaskId)
	f.keeper.queueUnreported(f.ctx, first.TaskId, 10, limit, nil)
	require.False(t, cleaned(first.TaskId), "it waits")
	require.False(t, cleaned(f.anchor))
	valid()
	require.Equal(t, uint64(limit), f.settle(second, limit))
	final(second.TaskId)
	require.True(t, cleaned(second.TaskId))
	require.False(t, cleaned(f.anchor))
	valid()
	require.Zero(t, f.settle(first, limit), "one limit for all of them")
	waiting, err := collectMapValues(f.ctx, f.keeper.Econ.UnreportedOrders)
	require.NoError(t, err)
	require.Len(t, waiting, 1)
	for _, row := range waiting {
		require.NoError(t, f.keeper.removeUnreported(f.ctx, row))
	}
	require.True(t, cleaned(first.TaskId))
	valid()
	require.True(t, cleaned(f.anchor))
	has, err := f.keeper.Econ.RenewalGroups.Has(f.ctx, anchor)
	require.NoError(t, err)
	require.False(t, has)
}

// A renewal whose dispatch was overturned has no anchor any more, and a task that is being
// cleaned cannot become one.
func TestAnAnchorIsHeldByItsRenewalsOnly(t *testing.T) {
	f := newRenewalFixture(t)
	anchor := types.NewTaskKey(f.anchor)
	held := func() bool {
		has, err := f.keeper.hasRenewals(f.ctx, anchor)
		require.NoError(t, err)
		return has
	}
	require.False(t, held())
	entry := f.renewedEntry(1)
	_, err := f.recordEntry(entry)
	require.NoError(t, err)
	require.True(t, held())
	require.NoError(t, f.keeper.setBasisOverturned(f.ctx, types.NewTaskKey(entry.Record.TaskId)))
	require.False(t, held())

	require.NoError(t, f.keeper.TaskCleanupCursor.Set(f.ctx, anchor, types.TaskCleanupCursorState{TaskId: f.anchor}))
	late := f.renewedEntry(2)
	_, err = f.recordEntry(late)
	require.NoError(t, err)
	basis, err := f.keeper.Econ.DispatchBasis.Get(f.ctx, late.Record.TaskId)
	require.NoError(t, err)
	require.Equal(t, types.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_COMMERCIAL, basis.Kind)
	require.False(t, held())
}
