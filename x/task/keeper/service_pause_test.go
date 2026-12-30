package keeper

import (
	"context"
	"errors"
	"testing"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// Tests of the way out of a Worker (service_pause.go).

// serviceHub answers for the bond of the Worker with the stops the module has set. Like
// the real Hub it finds none for an order of nothing.
type serviceHub struct {
	types.HubKeeper
	st     *v1C2HubState
	worker string
	key    string
	status hubtypes.ServiceBondStatus
}

func (h *serviceHub) GetServiceBond(_ sdk.Context, address sdk.AccAddress, orderValue uint64, _ bool) (hubtypes.ServiceBondSnapshot, bool) {
	operator := address.String()
	return hubtypes.ServiceBondSnapshot{OperatorAddress: operator, Status: h.status, PauseReasons: h.st.pauses[operator]}, operator == h.worker && orderValue != 0
}

func (h *serviceHub) GetCurrentServiceKey(_ context.Context, role, operator string) (hubtypes.CurrentServiceKeySnapshot, error) {
	if role != shared.ParticipantTypeCortexNode || operator != h.worker {
		return hubtypes.CurrentServiceKeySnapshot{}, errors.New("no key")
	}
	return hubtypes.CurrentServiceKeySnapshot{Status: hubtypes.ServiceKeyStatusActive, ServiceAddress: h.key}, nil
}

func (f *rcFixture) serve(t *testing.T) *serviceHub {
	t.Helper()
	hub := &serviceHub{HubKeeper: f.keeper.hubKeeper, st: f.st.c2, worker: f.worker, key: v1TestAddress(0xd1), status: hubtypes.ServiceBondStatusActive}
	return hub
}

func (f *rcFixture) setPause(hub *serviceHub, sender string, paused bool) (*types.MsgSetWorkerServicePauseResponse, bool, error) {
	k := f.keeper
	k.hubKeeper = hub
	req := &types.MsgSetWorkerServicePause{SenderAddress: sender, OperatorAddress: hub.worker, Paused: paused}
	due := k.WorkerServicePauseDue(f.at(int64(f.last)), req)
	out, err := msgServer{k: k}.SetWorkerServicePause(f.at(int64(f.last)), req)
	return out, due, err
}

func TestWorkerStopsItsOrders(t *testing.T) {
	for name, fixture := range map[string]func(*testing.T) *rcFixture{
		"freeze_rule 1": func(t *testing.T) *rcFixture { return newFreezeFixture(t, 1, nil) },
		"freeze_rule 0": func(t *testing.T) *rcFixture { return newRCFixture(t, 1, nil) },
	} {
		t.Run(name, func(t *testing.T) {
			f := fixture(t)
			hub := f.serve(t)
			f.st.c2.pauses[f.worker] = 1
			for i, step := range []struct {
				sender  string
				paused  bool
				changes bool
				reasons uint32
			}{
				{f.worker, false, false, 1},
				{hub.key, true, true, 65},
				{f.worker, true, false, 65},
				{f.worker, false, true, 1},
				{f.worker, true, true, 65},
				{hub.key, false, true, 1},
			} {
				out, due, err := f.setPause(hub, step.sender, step.paused)
				require.NoError(t, err, i)
				require.Equal(t, step.changes, due, i)
				want := shared.MutationStatusV1_MUTATION_STATUS_V1_NOOP
				if step.changes {
					want = shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED
				}
				require.Equal(t, want, out.Status, i)
				require.Equal(t, step.reasons, out.PauseReasons, i)
				require.Equal(t, step.reasons, f.st.c2.pauses[f.worker], i)
			}
			for want, change := range map[codes.Code]func(*serviceHub) string{
				codes.PermissionDenied:   func(*serviceHub) string { return v1TestAddress(0xd2) },
				codes.InvalidArgument:    func(*serviceHub) string { return "nobody" },
				codes.FailedPrecondition: func(h *serviceHub) string { h.status = hubtypes.ServiceBondStatusTombstoned; return h.worker },
			} {
				hub := f.serve(t)
				_, due, err := f.setPause(hub, change(hub), true)
				require.Equal(t, want, status.Code(err))
				require.False(t, due)
			}
		})
	}
}

// faults are the open questions about a Worker, and what ends each of them.
var faults = map[string]struct {
	begin func(*testing.T, *rcFixture)
	say   string
}{
	"frozen":  {func(t *testing.T, f *rcFixture) { f.freezeNow(t) }, "its pay is frozen"},
	"penalty": {func(t *testing.T, f *rcFixture) { f.cheat(t, f.orders[0]); f.dropFreeze(t) }, "a penalty of it is pending"},
	"review":  {func(t *testing.T, f *rcFixture) { f.expire(t); f.run(t, f.last+3); f.dropFreeze(t) }, "a review case of it is open"},
	"audited after a fault": {func(t *testing.T, f *rcFixture) {
		f.passes(t, f.origin, c3Pass())
		f.escalate(t)
		f.dropFreeze(t)
	}, "its orders are audited after a fault"},
	"gray review": {func(t *testing.T, f *rcFixture) {
		require.NoError(t, f.keeper.V1C2.Seq.Set(f.ctx, types.V1ConsequenceSeqState{NextIncidentSeq: 1, NextEscalationSeq: 1, NextPendingCheatSeq: 1, NextProbeRootSeq: 1, NextReviewSeq: 1}))
		require.NoError(t, f.keeper.v1OpenGrayReview(f.at(int64(f.last)), f.v1Params, f.workerKey(t), f.worker, f.modelID, f.last))
	}, "a gray review of it is open"},
}

func (f *rcFixture) dropFreeze(t *testing.T) {
	t.Helper()
	require.NoError(t, f.keeper.Freeze.Row.Remove(f.ctx, f.workerKey(t)))
}

// While a question about a Worker is open it can neither stop its orders nor take out bond.
// One that stopped before may come back.
func TestWorkerCannotLeaveDuringAFault(t *testing.T) {
	for name, fault := range faults {
		t.Run(name, func(t *testing.T) {
			f := newFreezeFixture(t, 2, nil)
			hub := f.serve(t)
			reason, err := f.keeper.WorkerExitBlocked(f.ctx, f.worker, false)
			require.NoError(t, err)
			require.Empty(t, reason)
			fault.begin(t, f)
			_, due, err := f.setPause(hub, f.worker, true)
			require.ErrorContains(t, err, fault.say)
			require.False(t, due)
			for _, leaves := range []bool{false, true} {
				reason, err := f.keeper.WorkerExitBlocked(f.ctx, f.worker, leaves)
				require.NoError(t, err)
				require.Equal(t, fault.say, reason)
			}
			f.st.c2.pauses[f.worker] |= hubtypes.WorkerPauseReasonOperator
			_, due, err = f.setPause(hub, hub.key, false)
			require.NoError(t, err)
			require.True(t, due)
		})
	}
}

// All of the bond leaves only when every order is paid and final; a part may leave before.
func TestWorkerLeavesWhenItsOrdersArePaid(t *testing.T) {
	f := newFreezeFixture(t, 2, nil)
	blocked := func(leaves bool) string {
		reason, err := f.keeper.WorkerExitBlocked(f.ctx, f.worker, leaves)
		require.NoError(t, err)
		return reason
	}
	require.Empty(t, blocked(false))
	require.Equal(t, "it has orders that are not paid", blocked(true))
	hub := f.serve(t)
	_, _, err := f.setPause(hub, f.worker, true)
	require.NoError(t, err)
	f.passes(t, f.origin, c3Pass())
	f.settled(t)
	require.Equal(t, 3*v1WorkerNet, f.st.earnings[f.worker])
	f.until(t, "it cannot leave: "+blocked(true), func() bool { return blocked(true) == "" })

	require.NoError(t, f.keeper.WorkerOpenBatchIndex.Set(f.ctx, collections.Join(f.workerKey(t), uint64(9))))
	require.Equal(t, "it has orders or audits that are not final", blocked(true))
	f.v1Params.Verification = f.v1Params.Verification.WithFreezeOf(types.VerificationParamsV1{})
	require.NoError(t, f.keeper.Params.Set(f.ctx, f.v1Params))
	require.Empty(t, blocked(true), "only the withdrawal is checked without the rule")
}
