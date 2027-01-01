package keeper

import (
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// requireLinkedReceipt asserts what a refusal for the Worker's link leaves: the receipt
// that excludes the ticket from dispatch compensation, and nothing against the Worker.
func (f *linkedFixture) requireLinkedReceipt(t *testing.T, entry *types.DispatchEntryV1) {
	t.Helper()
	receipt, err := f.keeper.DispatchWinnerIneligible.Get(f.ctx, entry.Accept.DispatchTicketHash)
	require.NoError(t, err)
	require.EqualValues(t, types.DispatchWinnerIneligibleReasonV1_DISPATCH_WINNER_INELIGIBLE_REASON_V1_PAUSED, receipt.Reason)
	require.Empty(t, f.dispatchFixture.hub.roleFaults, "the refusal is no fault of the Worker")
	require.Empty(t, f.dispatchFixture.hub.ineligibleCounts, "and no performance count")
	require.NoError(t, f.keeper.EnsureDispatchInvariant(f.ctx))
}

// linkedAfterFirstOrder returns a fixture whose Worker took one order and was then
// linked to a Verifier, at the first height the admission takes a new snapshot.
func linkedAfterFirstOrder(t *testing.T) *linkedFixture {
	t.Helper()
	f := newLinkedFixture(t)
	first := uint64(sdk.UnwrapSDKContext(f.ctx).BlockHeight())
	_, result := f.recordResult(t, 0)
	require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, result.Status, result.RejectCode.String())
	f.link(t, f.verifiers[3])
	dispatchFixtureHeight(f.dispatchFixture, first+types.V1PoolSnapshotIntervalBlocks)
	return f
}

// The ticket of a record that is refused for the Worker's link carries no dispatch
// compensation: the Task Builder recorded it in time and the cause is the Worker's own
// address set.
func TestALinkedWorkerClaimsNoCompensation(t *testing.T) {
	f := linkedAfterFirstOrder(t)
	entry, result := f.recordResult(t, 1)
	f.requireLinkedRefusal(t, entry, result)
	f.requireLinkedReceipt(t, entry)
	requireNotClaimable(t, f.dispatchFixture, entry, f.claimAfterDeadline(t, entry))
}

// An order behind the refused one in the same transaction is refused for it, and
// would have been refused for the link anyway: its ticket is excluded as well.
func TestALinkedWorkerClaimsNoCompensationBehindARefusedOrder(t *testing.T) {
	f := linkedAfterFirstOrder(t)
	second := f.entry(t, f.signedOrder(t, 1, f.delegateKey), f.dispatchFixture.hub.builders[0])
	third := f.entry(t, f.signedOrder(t, 2, f.delegateKey), f.dispatchFixture.hub.builders[0])
	response, err := NewMsgServerImpl(f.keeper).RecordDispatch(f.ctx, &types.MsgRecordDispatch{
		SubmitterAddress: f.dispatchFixture.hub.builders[0],
		Entries:          []*types.DispatchRecordEntryV1{dispatchEntryItem(second), dispatchEntryItem(third)},
	})
	require.NoError(t, err)
	f.requireLinkedRefusal(t, second, response.Results[0])
	require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_REJECTED, response.Results[1].Status)
	require.Equal(t, types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_CONFLICT, response.Results[1].RejectCode)
	f.requireLinkedReceipt(t, second)
	f.requireLinkedReceipt(t, third)
	requireNotClaimable(t, f.dispatchFixture, third, f.claimAfterDeadline(t, third))
}

// A Worker that is not linked keeps the compensation of an order that is refused for
// the one before it, as before.
func TestAnUnlinkedWorkerKeepsTheCompensationBehindARefusedOrder(t *testing.T) {
	f := newLinkedFixture(t)
	first := f.entry(t, f.signedOrder(t, 0, f.delegateKey), f.dispatchFixture.hub.builders[0])
	first.Accept.ServiceSignature[0] ^= 0xff
	second := f.entry(t, f.signedOrder(t, 1, f.delegateKey), f.dispatchFixture.hub.builders[0])
	response, err := NewMsgServerImpl(f.keeper).RecordDispatch(f.ctx, &types.MsgRecordDispatch{
		SubmitterAddress: f.dispatchFixture.hub.builders[0],
		Entries:          []*types.DispatchRecordEntryV1{dispatchEntryItem(first), dispatchEntryItem(second)},
	})
	require.NoError(t, err)
	require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_REJECTED, response.Results[0].Status)
	require.Equal(t, types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_CONFLICT, response.Results[1].RejectCode)
	has, err := f.keeper.DispatchWinnerIneligible.Has(f.ctx, second.Accept.DispatchTicketHash)
	require.NoError(t, err)
	require.False(t, has)
	requireClaimed(t, f.dispatchFixture, second, f.claimAfterDeadline(t, second))
}
