package keeper

import (
	"testing"

	"github.com/stretchr/testify/require"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

func TestAcceptExpiryBoundsTheRecord(t *testing.T) {
	const (
		start    = uint64(123) // the order's earliest height in the fixture
		deadline = start + 20
	)
	on := func(p *types.TaskParamsV1) {
		p.Dispatch.AcceptExpiryBlocks, p.Dispatch.WorkerRecordWindowBlocks = 5, 10
	}
	const (
		ok     = types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_UNSPECIFIED
		late   = types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_RECORD_LATE
		accept = types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_ACCEPT_SIGNATURE_INVALID
	)
	for _, tc := range []struct {
		name             string
		rule             bool
		accepted, record uint64
		want             types.DispatchRejectCodeV1
	}{
		{"last block of the accept", true, start, start + 5, ok},
		{"accept expired", true, start, start + 6, late},
		{"late accept ends at the record deadline", true, deadline - 2, deadline, ok},
		{"record deadline is not extended", true, deadline - 2, deadline + 1, late},
		{"accept height in the future", true, start + 3, start + 2, accept},
		{"accept without a height keeps the record deadline", true, 0, deadline, ok},
		{"accept without a height after the record deadline", true, 0, deadline + 1, late},
		{"height in a session without the rule", false, start, start, accept},
		{"session without the rule", false, 0, deadline, ok},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configure := func(*types.TaskParamsV1) {}
			if tc.rule {
				configure = on
			}
			f := newDispatchFixtureAtHeight(t, 121, configure)
			entry := f.entry(t, f.signedOrder(t, 0, f.ownerKey), f.hub.builders[0])
			if tc.accepted != 0 {
				entry.Accept.AcceptHeight = tc.accepted
				signDispatchTestMaterial(t, dispatchAcceptMessageName, entry.Accept, f.hub.keys[f.worker], func(signature []byte) { entry.Accept.ServiceSignature = signature })
			}
			dispatchFixtureHeight(f, tc.record)
			response, err := NewMsgServerImpl(f.keeper).RecordDispatch(f.ctx, &types.MsgRecordDispatch{SubmitterAddress: f.hub.builders[0], Entries: []*types.DispatchRecordEntryV1{dispatchEntryItem(entry)}})
			require.NoError(t, err)
			require.Equal(t, tc.want, response.Results[0].RejectCode, response.Results[0])
			if tc.want == ok {
				require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, response.Results[0].Status)
			}
		})
	}
}

// Governance changing the rule does not reach a Session frozen before.
func TestAcceptExpiryIsFrozenWithTheSession(t *testing.T) {
	f := newDispatchFixture(t)
	entry := f.entry(t, f.signedOrder(t, 0, f.ownerKey), f.hub.builders[0])
	params, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	params.Dispatch.AcceptExpiryBlocks, params.Dispatch.WorkerRecordWindowBlocks = 5, 10
	require.NoError(t, f.keeper.Params.Set(f.ctx, params))
	dispatchFixtureHeight(f, 143)
	response, err := NewMsgServerImpl(f.keeper).RecordDispatch(f.ctx, &types.MsgRecordDispatch{SubmitterAddress: f.hub.builders[0], Entries: []*types.DispatchRecordEntryV1{dispatchEntryItem(entry)}})
	require.NoError(t, err)
	require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, response.Results[0].Status)
}
