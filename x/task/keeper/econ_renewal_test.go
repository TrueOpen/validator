package keeper

import (
	"testing"
	"time"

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
	group.Used, group.RenewalCount = shared.NewAmount(largest), 0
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
		Used: core.OrderValue,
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
	require.False(t, over, "the group was below the limit")
	third, over := f.renew(1)
	require.True(t, over)
	require.Equal(t, uint32(2), uint32(f.group().RenewalCount))
	require.Zero(t, f.settle(third, 1))
	total := f.settle(second, limit)
	require.Equal(t, uint64(limit/4), total, "the others may still need their largest amounts")
	total += f.settle(anchor, limit/2)
	total += f.settle(first, limit/4)
	require.Equal(t, uint64(limit), total)
	require.Equal(t, uint64(limit), f.used())
}

// Orders use less than their largest amount. What they leave is free again.
func TestRenewalGroupFreesWhatWasNotUsed(t *testing.T) {
	const limit = types.RecommendedRenewalMaxAmount
	f := newRenewalFixture(t)
	require.Equal(t, uint64(10), f.settle(f.setAnchor(limit), 10))
	require.Equal(t, uint64(10), f.used())
	for i := uint64(1); i <= 5; i++ {
		basis, over := f.renew(limit / 2)
		require.False(t, over)
		require.Equal(t, uint64(100), f.settle(basis, 100))
		require.Equal(t, 10+100*i, f.used())
	}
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
