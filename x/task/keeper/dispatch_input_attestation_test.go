package keeper

import (
	"context"
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

func attestationSchedule(rows ...[2]uint64) func(*types.TaskParamsV1) {
	return func(p *types.TaskParamsV1) {
		p.Dispatch.InputAttestationSchedule = nil
		for _, row := range rows {
			p.Dispatch.InputAttestationSchedule = append(p.Dispatch.InputAttestationSchedule, &types.InputAttestationRowV1{EffectiveHeight: row[0], Mode: uint32(row[1]), AttestedRecordLagBlocks: 200})
		}
	}
}

// attestedEntry signs an entry whose ticket carries issued, when it is not 0, and
// whose accept carries held.
func (f *dispatchFixture) attestedEntry(t *testing.T, issued uint64, held bool) *types.DispatchEntryV1 {
	t.Helper()
	entry := f.entry(t, f.signedOrder(t, 0, f.ownerKey), f.hub.builders[0])
	if issued != 0 {
		entry.WinnerTicket.IssueHeight, entry.WinnerTicket.AnswerByMs = issued, 900
	}
	entry.Accept.InputHeld = held
	f.resignEntry(t, entry)
	return entry
}

func TestInputAttestationAtAdmission(t *testing.T) {
	// The order's earliest height and the height of the record; the Session was
	// bound at 121.
	const start = uint64(123)
	const (
		ok     = types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_UNSPECIFIED
		ticket = types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_TICKET_INVALID
		accept = types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_ACCEPT_SIGNATURE_INVALID
	)
	for _, tc := range []struct {
		name   string
		rows   [][2]uint64
		issued uint64
		held   bool
		want   types.DispatchRejectCodeV1
		rule   uint64
	}{
		{"no list", nil, 0, false, ok, 0},
		{"no list, ticket with issue_height", nil, start, false, ticket, 0},
		{"no list, accept with input_held", nil, 0, true, accept, 0},
		{"row starts after the order", [][2]uint64{{start + 1, 1}}, 0, false, ok, 0},
		{"row starts after the order, input_held", [][2]uint64{{start + 1, 1}}, start, true, ticket, 0},
		{"row starts at the order", [][2]uint64{{start, 1}}, start, true, ok, start},
		{"attested", [][2]uint64{{1, 1}}, start - 1, true, ok, start},
		{"issue_height without input_held", [][2]uint64{{1, 1}}, start, false, ok, start},
		{"nothing attested", [][2]uint64{{1, 1}}, 0, false, ok, start},
		{"input_held without issue_height", [][2]uint64{{1, 1}}, 0, true, accept, 0},
		{"issue_height above the record", [][2]uint64{{1, 1}}, start + 1, true, ticket, 0},
		{"back to mode 0", [][2]uint64{{1, 1}, {start, 0}}, 0, false, ok, 0},
		{"back to mode 0, input_held", [][2]uint64{{1, 1}, {start, 0}}, start, true, ticket, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDispatchFixture(t)
			entry := f.attestedEntry(t, tc.issued, tc.held)
			require.Equal(t, start, entry.SignedOrder.Order.EarliestSubmitHeight)
			// The Session froze its parameters before the list was set.
			params, err := f.keeper.Params.Get(f.ctx)
			require.NoError(t, err)
			attestationSchedule(tc.rows...)(&params)
			require.NoError(t, f.keeper.Params.Set(f.ctx, params))
			response, err := NewMsgServerImpl(f.keeper).RecordDispatch(f.ctx, &types.MsgRecordDispatch{SubmitterAddress: f.hub.builders[0], Entries: []*types.DispatchRecordEntryV1{dispatchEntryItem(entry)}})
			require.NoError(t, err)
			require.Equal(t, tc.want, response.Results[0].RejectCode, response.Results[0])
			if tc.want != ok {
				require.Empty(t, f.hub.roleFaults)
				has, err := f.keeper.TaskCore.Has(f.ctx, entry.Record.TaskId)
				require.NoError(t, err)
				require.False(t, has)
				return
			}
			require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, response.Results[0].Status)
			assignment, err := f.keeper.ReadTaskAssignment(f.ctx, entry.Record.TaskId)
			require.NoError(t, err)
			require.Equal(t, tc.held, assignment.InputAttested)
			require.Equal(t, tc.issued, assignment.TicketIssueHeight)
			require.Equal(t, tc.rule, assignment.AttestationRuleHeight)
		})
	}
}

// A Session bound to a Builder after the order's earliest height moves the order
// to the row of that later height.
func TestInputAttestationRowFollowsTheBoundChangeHeight(t *testing.T) {
	params := types.DefaultTaskParams()
	attestationSchedule([2]uint64{130, 1})(&params)
	order := types.TaskOrderV3{EarliestSubmitHeight: 123}
	var assignment types.TaskAssignmentState
	ticket := &types.DispatchTicketV1{BoundChangeHeight: 129, IssueHeight: 129, AnswerByMs: 1}
	require.Error(t, recordInputAttestation(params.Dispatch, order, ticket, &types.DispatchAcceptV1{InputHeld: true}, 131, &assignment))
	require.Zero(t, assignment)
	ticket.BoundChangeHeight = 130
	require.NoError(t, recordInputAttestation(params.Dispatch, order, ticket, &types.DispatchAcceptV1{InputHeld: true}, 131, &assignment))
	require.Equal(t, types.TaskAssignmentState{InputAttested: true, TicketIssueHeight: 129, AttestationRuleHeight: 130}, assignment)
}

func TestInputAttestationOfACompensationClaim(t *testing.T) {
	for _, tc := range []struct {
		name  string
		rows  [][2]uint64
		held  bool
		valid bool
	}{
		{"no list", nil, false, true},
		{"no list, input_held", nil, true, false},
		{"mode 1, input_held", [][2]uint64{{1, 1}}, true, true},
		{"mode 1", [][2]uint64{{1, 1}}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDispatchFixtureAtHeight(t, 121, attestationSchedule(tc.rows...))
			issued := uint64(0)
			if tc.held {
				issued = 123
			}
			entry := f.attestedEntry(t, issued, tc.held)
			dispatchFixtureHeight(f, 150)
			_, err := NewMsgServerImpl(f.keeper).ClaimDispatchCompensation(f.ctx, &types.MsgClaimDispatchCompensation{Order: entry.SignedOrder, Ticket: entry.WinnerTicket, Accept: entry.Accept, SubmitterAddress: f.worker})
			if tc.valid {
				requireClaimed(t, f, entry, err)
				return
			}
			require.ErrorContains(t, err, "no input attestation")
			_, err = f.keeper.readDispatchClaim(f.ctx, entry.Accept.DispatchTicketHash)
			require.True(t, errIsNotFound(err))
		})
	}
}

func TestInputAttestationScheduleUpdate(t *testing.T) {
	f := newDispatchFixture(t)
	update := func(change func(*types.TaskParamsV1)) error {
		params, err := f.keeper.Params.Get(f.ctx)
		require.NoError(t, err)
		meta, err := f.keeper.GetTaskParamsMeta(f.ctx)
		require.NoError(t, err)
		change(&params)
		_, err = NewMsgServerImpl(f.keeper).UpdateTaskParams(f.ctx, &types.MsgUpdateTaskParams{Authority: sdk.AccAddress(f.keeper.authority).String(), ExpectedVersion: meta.ParamsVersion, Params: params})
		return err
	}
	params, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	// One epoch of the fixture and the record deadline.
	notice := f.keeper.epochLengthBlocks(f.ctx) + params.Dispatch.RecordDeadlineBlocks
	require.Equal(t, uint64(140), notice)
	height := uint64(sdk.UnwrapSDKContext(f.ctx).BlockHeight())
	first := height + notice

	require.ErrorIs(t, update(attestationSchedule([2]uint64{first - 1, 1})), types.ErrTaskParamsRuntimeImmutable)
	require.ErrorIs(t, update(func(p *types.TaskParamsV1) {
		attestationSchedule([2]uint64{first, 1})(p)
		p.Dispatch.RecordDeadlineBlocks++
	}), types.ErrTaskParamsRuntimeImmutable, "the longer record deadline counts")
	require.NoError(t, update(attestationSchedule([2]uint64{first, 1})))
	require.ErrorIs(t, update(attestationSchedule()), types.ErrTaskParamsRuntimeImmutable)
	require.ErrorIs(t, update(attestationSchedule([2]uint64{first + 1, 1})), types.ErrTaskParamsRuntimeImmutable)
	require.NoError(t, update(func(p *types.TaskParamsV1) { p.Dispatch.OrderFreshnessMarginBlocks++ }), "an unrelated update keeps the list")

	dispatchFixtureHeight(f, first+5)
	require.ErrorIs(t, update(attestationSchedule([2]uint64{first, 1}, [2]uint64{first + 6, 0})), types.ErrTaskParamsRuntimeImmutable)
	require.NoError(t, update(attestationSchedule([2]uint64{first, 1}, [2]uint64{first + 5 + notice, 0})))
}

func TestInputAttestationSurvivesExportAndImport(t *testing.T) {
	// The first row starts below the notice of any later height.
	f := newDispatchFixtureAtHeight(t, 121, attestationSchedule([2]uint64{1, 1}, [2]uint64{400, 0}))
	entry := f.attestedEntry(t, 123, true)
	f.record(t, entry)
	want, err := f.keeper.ReadTaskAssignment(f.ctx, entry.Record.TaskId)
	require.NoError(t, err)
	require.True(t, want.InputAttested)
	genesis, err := f.keeper.ExportGenesis(f.ctx)
	require.NoError(t, err)
	require.NoError(t, genesis.Validate())
	fresh := initInternalFixtureWithHub(t, heldRefsHub{f.hub})
	require.NoError(t, fresh.keeper.Params.Remove(fresh.ctx))
	fresh.ctx = sdk.WrapSDKContext(sdk.UnwrapSDKContext(fresh.ctx).WithChainID("dispatch-test").WithBlockHeight(sdk.UnwrapSDKContext(f.ctx).BlockHeight() + 1))
	require.NoError(t, fresh.keeper.InitGenesis(fresh.ctx, *genesis))
	got, err := fresh.keeper.ReadTaskAssignment(fresh.ctx, entry.Record.TaskId)
	require.NoError(t, err)
	require.Equal(t, want, got)
	before, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	after, err := fresh.keeper.Params.Get(fresh.ctx)
	require.NoError(t, err)
	require.Equal(t, before.Dispatch.InputAttestationSchedule, after.Dispatch.InputAttestationSchedule)
}

// heldRefsHub is the dispatch Hub holding the references of its one task.
type heldRefsHub struct{ *dispatchTestHub }

func (heldRefsHub) HasCandidatePoolTaskRef(context.Context, []byte, []byte) (bool, error) {
	return true, nil
}

func (heldRefsHub) HasBuilderSetTaskRef(context.Context, []byte, string) (bool, error) {
	return true, nil
}

func (h heldRefsHub) GetParameterBucketVersion(ctx context.Context, kind shared.BucketKind, key string, version uint64) (hubtypes.ParameterBucketVersionState, error) {
	b, err := h.dispatchTestHub.GetParameterBucketVersion(ctx, kind, key, version)
	b.BucketKind, b.BucketKey, b.SchemaVersion, b.TaskRefCount = kind, key, hubtypes.ParameterBucketSchemaVersionV1, 1
	return b, err
}
