package keeper

import (
	"bytes"
	"context"
	"errors"
	"math"
	"math/rand"
	"sort"
	"strings"
	"testing"

	"cosmossdk.io/collections"
	upgradetypes "cosmossdk.io/x/upgrade/types"
	"github.com/cosmos/cosmos-sdk/baseapp"
	"github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	govv1beta1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1beta1"
	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/timelock/types"
)

func TestAnOperationRunsOnlyAfterTheDelay(t *testing.T) {
	f := newFixture(t)
	f.ctx = f.ctx.WithEventManager(sdk.NewEventManager())
	response, err := f.tryQueue(spend("good", 1), spend("good", 2))
	require.NoError(t, err)
	require.Equal(t, uint64(1), response.OperationId)
	require.Equal(t, uint64(genesisTime.Unix())+48*hour, response.ExecutableTime)
	require.Equal(t, []string{"timelock.v1.EventOperationQueued"}, f.eventTypes())
	require.NoError(t, f.k.EndBlocker(f.ctx))
	f.block(48*hour - 1)
	require.Equal(t, queued, f.status(1))
	require.Empty(t, f.ran())
	require.Empty(t, f.eventTypes())

	f.block(1)
	operation := f.operation(1)
	require.Equal(t, executed, operation.Status)
	require.Equal(t, uint64(f.ctx.BlockHeight()), operation.FinishedHeight)
	require.Equal(t, []uint64{1, 2}, f.ran())
	require.Equal(t, []string{"effect", "effect", "timelock.v1.EventOperationExecuted"}, f.eventTypes())
	require.Empty(t, f.queueKeys())

	f.block(48 * hour)
	require.Equal(t, []uint64{1, 2}, f.ran(), "an operation runs once")
}

func TestQueueRefusals(t *testing.T) {
	f := newFixture(t)
	legacy, err := govv1.NewLegacyContent(govv1beta1.NewTextProposal("t", "d"), govAddress.String())
	require.NoError(t, err)
	nested := &types.MsgQueueTimelocked{Authority: govAddress.String(), Messages: pack(t, spend("good", 1))}
	many := make([]sdk.Msg, 17)
	for i := range many {
		many[i] = spend("good", 1)
	}
	for name, tc := range map[string]struct {
		messages []sdk.Msg
		want     string
	}{
		"no message":         {nil, "0 messages"},
		"too many messages":  {many, "17 messages"},
		"nested operation":   {[]sdk.Msg{nested}, "message 0: a timelocked operation cannot queue another one"},
		"legacy content":     {[]sdk.Msg{spend("good", 1), legacy}, "message 1: a legacy proposal content"},
		"another signer":     {[]sdk.Msg{banktypes.NewMsgSend(somebody, somebody, sdk.NewCoins(sdk.NewInt64Coin("good", 1)))}, "only signer"},
		"cancel by somebody": {[]sdk.Msg{&types.MsgCancelTimelocked{CancellerAddress: brake.String(), OperationId: 1, Reason: "x"}}, "only signer"},
		"not implemented": {[]sdk.Msg{spend("good", 1), &banktypes.MsgMultiSend{
			Inputs: []banktypes.Input{{Address: govAddress.String()}},
		}}, "message 1: /cosmos.bank.v1beta1.MsgMultiSend is not implemented"},
		"no handler": {[]sdk.Msg{&govv1.MsgUpdateParams{Authority: govAddress.String()}}, "no handler"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := f.tryQueue(tc.messages...)
			require.ErrorIs(t, err, types.ErrInvalidOperation)
			require.ErrorContains(t, err, tc.want)
		})
	}
	_, err = f.server.QueueTimelocked(f.ctx, &types.MsgQueueTimelocked{Authority: govAddress.String(), Messages: []*codectypes.Any{nil}})
	require.ErrorIs(t, err, types.ErrInvalidOperation)
	_, err = f.server.QueueTimelocked(f.ctx, &types.MsgQueueTimelocked{Authority: govAddress.String(), Messages: []*codectypes.Any{{TypeUrl: "/no.such.Msg"}}})
	require.ErrorIs(t, err, types.ErrInvalidOperation)
	for _, signer := range []string{brake.String(), "", "nobody"} {
		_, err = f.server.QueueTimelocked(f.ctx, &types.MsgQueueTimelocked{Authority: signer, Messages: pack(t, spend("good", 1))})
		require.ErrorIs(t, err, types.ErrInvalidAuthority)
	}
	require.Empty(t, f.queueKeys())
	require.Empty(t, f.ran(), "trying a message leaves nothing")
	next, err := f.k.NextOperationID.Get(f.ctx)
	require.NoError(t, err)
	require.Equal(t, uint64(1), next, "a refused operation takes no id")
}

func TestAFailedOperationRollsBackAlone(t *testing.T) {
	f := newFixture(t)
	f.queue(spend("good", 1), spend("good", 2), spend("fail", 3), spend("good", 4))
	f.queue(spend("good", 5), spend("panic", 6))
	f.queue(spend("gas", 7))
	f.queue(spend("good", 8))
	f.block(48 * hour)

	require.Equal(t, []uint64{8}, f.ran())
	for id, want := range map[uint64]struct {
		index  uint32
		reason string
	}{
		1: {2, "refused by the handler"},
		2: {1, "/cosmos.bank.v1beta1.MsgSend panicked"},
		3: {0, "out of gas: the operation limit is 20000000"},
	} {
		operation := f.operation(id)
		require.Equal(t, failed, operation.Status)
		require.Equal(t, want.index, operation.FailedMessageIndex)
		require.Equal(t, want.reason, operation.FailureReason)
		require.Equal(t, uint64(f.ctx.BlockHeight()), operation.FinishedHeight)
	}
	require.Equal(t, executed, f.status(4))
	require.Equal(t, []string{
		"timelock.v1.EventOperationFailed", "timelock.v1.EventOperationFailed", "timelock.v1.EventOperationFailed",
		"effect", "timelock.v1.EventOperationExecuted",
	}, f.eventTypes(), "a rolled back message leaves no events")
	require.Empty(t, f.queueKeys())
	f.block(hour)
	require.Equal(t, []uint64{8}, f.ran(), "a failed operation is not retried")
}

func TestTheGasLimitCoversTheWholeOperation(t *testing.T) {
	f := newFixture(t)
	update := f.paramsUpdate(func(p *types.TimelockParamsV1) { p.MaxOperationGas = 12_000 })
	_, err := f.server.UpdateTimelockParams(f.ctx, update)
	require.NoError(t, err)
	one := f.queue(spend("good", 1))
	many := f.queue(spend("good", 2), spend("good", 3), spend("good", 4), spend("good", 5), spend("good", 6))
	f.block(48 * hour)
	require.Equal(t, executed, f.status(one))
	require.Equal(t, failed, f.status(many))
	require.Contains(t, f.operation(many).FailureReason, "out of gas")
	require.Equal(t, []uint64{1}, f.ran())
}

func TestManyDueOperationsAreSpreadOverBlocks(t *testing.T) {
	f := newFixture(t)
	for i := int64(1); i <= 300; i++ {
		denom := "good"
		if i%10 == 0 {
			denom = "fail"
		}
		f.queue(spend(denom, i))
	}
	var want []uint64
	for i := uint64(1); i <= 300; i++ {
		if i%10 != 0 {
			want = append(want, i)
		}
	}
	f.block(100 * hour)
	for left := 292; ; left -= 8 {
		require.Len(t, f.queueKeys(), max(left, 0))
		if left <= 0 {
			break
		}
		f.block(1)
	}
	require.Equal(t, want, f.ran())
}

func TestShorterDelayDoesNotMoveQueuedOperations(t *testing.T) {
	f := newFixture(t)
	shorten := f.queue(f.paramsUpdate(func(p *types.TimelockParamsV1) { p.DelaySeconds = hour }))
	f.block(47 * hour)
	old := f.queue(spend("good", 1))
	f.block(hour)
	require.Equal(t, executed, f.status(shorten))
	require.Equal(t, hour, f.params().DelaySeconds)
	recent := f.queue(spend("good", 2))

	f.block(hour)
	require.Equal(t, executed, f.status(recent))
	require.Equal(t, queued, f.status(old), "it keeps the 48 hours it was queued with")
	f.block(46*hour - 1)
	require.Equal(t, queued, f.status(old))
	f.block(1)
	require.Equal(t, executed, f.status(old))
	require.Equal(t, []uint64{2, 1}, f.ran())

	longer := f.queue(f.paramsUpdate(func(p *types.TimelockParamsV1) { p.DelaySeconds = 72 * hour }))
	short := f.queue(spend("good", 3))
	f.block(hour)
	require.Equal(t, executed, f.status(longer))
	require.Equal(t, executed, f.status(short), "a longer delay does not hold back queued operations either")
}

func TestCancel(t *testing.T) {
	f := newFixture(t)
	id := f.queue(spend("good", 1))
	require.ErrorIs(t, f.cancel(somebody, id), types.ErrInvalidCanceller)
	require.ErrorIs(t, f.cancel(govAddress, id), types.ErrInvalidCanceller, "governance has no brake of its own")
	require.ErrorIs(t, f.cancel(brake, id+1), types.ErrOperationNotFound)
	require.ErrorIs(t, f.cancel(brake, 0), types.ErrOperationNotFound)
	for _, reason := range []string{"", strings.Repeat("a", 257)} {
		_, err := f.server.CancelTimelocked(f.ctx, &types.MsgCancelTimelocked{CancellerAddress: brake.String(), OperationId: id, Reason: reason})
		require.ErrorIs(t, err, types.ErrInvalidReason)
	}
	require.Equal(t, queued, f.status(id))

	f.ctx = f.ctx.WithEventManager(sdk.NewEventManager())
	require.NoError(t, f.cancel(brake, id))
	require.Equal(t, []string{"timelock.v1.EventOperationCancelled"}, f.eventTypes())
	operation := f.operation(id)
	require.Equal(t, cancelled, operation.Status)
	require.Equal(t, brake.String(), operation.CancelledByAddress)
	require.Equal(t, "wrong recipient", operation.CancelReason)
	require.Equal(t, uint64(f.ctx.BlockHeight()), operation.FinishedHeight)
	require.Empty(t, f.queueKeys())
	require.ErrorIs(t, f.cancel(brake, id), types.ErrOperationNotQueued)
	f.block(48 * hour)
	require.Empty(t, f.ran())

	again := f.queue(spend("good", 1))
	f.block(48 * hour)
	require.Equal(t, []uint64{1}, f.ran(), "governance may queue the same messages again")
	require.ErrorIs(t, f.cancel(brake, again), types.ErrOperationNotQueued)
	broken := f.queue(spend("fail", 1))
	f.block(48 * hour)
	require.ErrorIs(t, f.cancel(brake, broken), types.ErrOperationNotQueued)
}

// The canceller can let one passed software upgrade run at the end of the block, and
// nothing else.
func TestExpediteUpgrade(t *testing.T) {
	f := newFixture(t)
	upgrade := func(height int64) sdk.Msg {
		return &upgradetypes.MsgSoftwareUpgrade{Authority: govAddress.String(), Plan: upgradetypes.Plan{Name: "fix", Height: height}}
	}
	expedite := func(who string, id uint64, reason string) error {
		return f.k.ExpediteUpgradeFor(f.ctx, who, id, reason)
	}
	urgent, later := f.queue(upgrade(100)), f.queue(upgrade(200))
	other, mixed := f.queue(spend("good", 1)), f.queue(upgrade(300), spend("good", 2))
	stopped := f.queue(upgrade(400))
	require.NoError(t, f.cancel(brake, stopped))
	f.block(hour)
	planned := f.operation(urgent).ExecutableTime
	for _, who := range []string{somebody.String(), govAddress.String(), ""} {
		require.ErrorIs(t, expedite(who, urgent, "fault"), types.ErrInvalidCanceller)
	}
	for _, reason := range []string{"", strings.Repeat("a", 257)} {
		require.ErrorIs(t, expedite(brake.String(), urgent, reason), types.ErrInvalidReason)
	}
	require.ErrorIs(t, expedite(brake.String(), 99, "fault"), types.ErrOperationNotFound)
	require.ErrorIs(t, expedite(brake.String(), stopped, "fault"), types.ErrOperationNotQueued)
	require.ErrorIs(t, expedite(brake.String(), other, "fault"), types.ErrNotExpeditable)
	require.ErrorIs(t, expedite(brake.String(), mixed, "fault"), types.ErrNotExpeditable)
	f.block(hour)
	require.Empty(t, f.ran())

	f.ctx = f.ctx.WithEventManager(sdk.NewEventManager())
	require.NoError(t, expedite(brake.String(), urgent, "fault"))
	require.Equal(t, []string{"timelock.v1.EventOperationExpedited"}, f.eventTypes())
	require.ErrorIs(t, expedite(brake.String(), urgent, "again"), types.ErrNotExpeditable, "due already")
	require.Empty(t, f.ran(), "not inside the message")
	require.Len(t, f.queueKeys(), 4)
	require.NoError(t, f.k.EndBlocker(f.ctx))
	require.Equal(t, []uint64{100}, f.ran())
	operation := f.operation(urgent)
	require.Equal(t, executed, operation.Status)
	require.Equal(t, uint64(f.ctx.BlockTime().Unix()), operation.ExecutableTime)
	require.Less(t, operation.ExecutableTime, planned)
	require.Equal(t, brake.String(), operation.ExpeditedByAddress)
	require.Equal(t, "fault", operation.ExpediteReason)
	require.Equal(t, operation.FinishedHeight, operation.ExpeditedHeight)
	require.ErrorIs(t, expedite(brake.String(), urgent, "again"), types.ErrOperationNotQueued)

	exported, err := f.k.ExportGenesis(f.ctx)
	require.NoError(t, err)
	require.NoError(t, exported.Validate())
	copied := newFixtureFrom(t, *exported)
	require.Equal(t, operation, copied.operation(urgent))
	require.Equal(t, f.queueKeys(), copied.queueKeys())

	f.block(46*hour - 1)
	require.Equal(t, []uint64{100}, f.ran(), "the others wait as before")
	require.Equal(t, queued, f.status(later))
	f.block(1)
	require.Equal(t, []uint64{100, 200, 1, 300, 2}, f.ran())
	require.Empty(t, f.queueKeys())

	off := newFixtureFrom(t, *types.DefaultGenesis())
	id := off.queue(upgrade(100))
	require.ErrorIs(t, off.k.ExpediteUpgradeFor(off.ctx, brake.String(), id, "fault"), types.ErrInvalidCanceller)
}

func TestCancellingCanBeTurnedOff(t *testing.T) {
	f := newFixtureFrom(t, *types.DefaultGenesis())
	id := f.queue(spend("good", 1))
	require.ErrorIs(t, f.cancel(brake, id), types.ErrInvalidCanceller)
	_, err := f.server.CancelTimelocked(f.ctx, &types.MsgCancelTimelocked{OperationId: id, Reason: "x"})
	require.ErrorIs(t, err, types.ErrInvalidCanceller)
}

// Only the canceller in force can cancel, and it cannot stop its own removal.
func TestTheCancellerCannotKeepItsSeat(t *testing.T) {
	replace := func(p *types.TimelockParamsV1) { p.CancellerAddress = somebody.String() }
	for name, tc := range map[string]struct {
		messages  func(*fixture) []sdk.Msg
		protected bool
	}{
		"replace": {func(f *fixture) []sdk.Msg { return []sdk.Msg{f.paramsUpdate(replace)} }, true},
		"remove": {func(f *fixture) []sdk.Msg {
			return []sdk.Msg{f.paramsUpdate(func(p *types.TimelockParamsV1) { p.CancellerAddress = "" })}
		}, true},
		"replace and shorten the delay": {func(f *fixture) []sdk.Msg {
			return []sdk.Msg{f.paramsUpdate(func(p *types.TimelockParamsV1) { replace(p); p.DelaySeconds = 1 })}
		}, false},
		"shorten the delay": {func(f *fixture) []sdk.Msg {
			return []sdk.Msg{f.paramsUpdate(func(p *types.TimelockParamsV1) { p.DelaySeconds = 1 })}
		}, false},
		"change nothing":         {func(f *fixture) []sdk.Msg { return []sdk.Msg{f.paramsUpdate(func(*types.TimelockParamsV1) {})} }, false},
		"replace beside a spend": {func(f *fixture) []sdk.Msg { return []sdk.Msg{f.paramsUpdate(replace), spend("good", 1)} }, false},
		"replace twice": {func(f *fixture) []sdk.Msg {
			second := f.paramsUpdate(replace)
			second.ExpectedVersion++
			return []sdk.Msg{f.paramsUpdate(replace), second}
		}, false},
		"replace against a later version": {func(f *fixture) []sdk.Msg {
			update := f.paramsUpdate(replace)
			update.ExpectedVersion++
			return []sdk.Msg{update}
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			id := f.queue(tc.messages(f)...)
			require.Equal(t, tc.protected, f.operation(id).NotCancellable)
			err := f.cancel(brake, id)
			if !tc.protected {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, types.ErrOperationProtected)
			other := f.queue(spend("good", 1))
			f.block(48*hour - 1)
			require.NoError(t, f.cancel(brake, other), "it keeps the brake until it is replaced")
			f.block(1)
			require.Equal(t, executed, f.status(id))
			third := f.queue(spend("good", 1))
			if name == "replace" {
				require.ErrorIs(t, f.cancel(somebody, third), types.ErrInvalidCanceller, "it has not accepted")
				require.NoError(t, f.accept(somebody))
				require.NoError(t, f.cancel(somebody, third))
			}
			require.ErrorIs(t, f.cancel(brake, third), types.ErrInvalidCanceller)
		})
	}
}

// Governance names a canceller, and only that address can take the seat. Until then the
// present one keeps it.
func TestANewCancellerAccepts(t *testing.T) {
	f := newFixture(t)
	pending := func() string {
		response, err := f.query.Params(f.ctx, &types.QueryParamsRequest{})
		require.NoError(t, err)
		return response.PendingCancellerAddress
	}
	require.ErrorIs(t, f.accept(somebody), types.ErrNotPendingCanceller)
	_, err := f.server.AcceptTimelockCanceller(f.ctx, &types.MsgAcceptTimelockCanceller{})
	require.ErrorIs(t, err, types.ErrNotPendingCanceller, "nobody is named and nobody signs")

	f.ctx = f.ctx.WithEventManager(sdk.NewEventManager())
	update := f.paramsUpdate(func(p *types.TimelockParamsV1) { p.CancellerAddress, p.MaxMessagesPerOperation = somebody.String(), 3 })
	_, err = f.server.UpdateTimelockParams(f.ctx, update)
	require.NoError(t, err)
	require.Equal(t, []string{"timelock.v1.EventCancellerProposed", "timelock.v1.EventTimelockParamsUpdated"}, f.eventTypes())
	require.Equal(t, somebody.String(), pending())
	require.Equal(t, brake.String(), f.params().CancellerAddress)
	require.Equal(t, uint32(3), f.params().MaxMessagesPerOperation, "the rest of the update applies")
	require.ErrorIs(t, f.accept(brake), types.ErrNotPendingCanceller)
	require.NoError(t, f.cancel(brake, f.queue(spend("good", 1))))

	require.NoError(t, f.name(brake.String()))
	require.Empty(t, pending(), "naming the present one withdraws the other")
	require.ErrorIs(t, f.accept(somebody), types.ErrNotPendingCanceller)

	require.NoError(t, f.name(somebody.String()))
	refused := errors.New("not fit any more")
	f.k.SetCancellerCheck(func(context.Context, string) error { return refused })
	require.ErrorContains(t, f.accept(somebody), refused.Error(), "it is checked again")
	f.k.SetCancellerCheck(func(context.Context, string) error { return nil })
	f.ctx = f.ctx.WithEventManager(sdk.NewEventManager())
	before, err := f.k.ParamsMeta.Get(f.ctx)
	require.NoError(t, err)
	require.NoError(t, f.accept(somebody))
	after, err := f.k.ParamsMeta.Get(f.ctx)
	require.NoError(t, err)
	require.Equal(t, before.ParamsVersion+1, after.ParamsVersion)
	require.Equal(t, []string{"timelock.v1.EventTimelockParamsUpdated", "timelock.v1.EventCancellerAccepted"}, f.eventTypes())
	require.Empty(t, pending())
	require.Equal(t, somebody.String(), f.params().CancellerAddress)
	require.ErrorIs(t, f.accept(somebody), types.ErrNotPendingCanceller, "once")
	require.NoError(t, f.cancel(somebody, f.queue(spend("good", 1))))
	require.ErrorIs(t, f.cancel(brake, f.queue(spend("good", 1))), types.ErrInvalidCanceller)

	require.NoError(t, f.name(brake.String()))
	require.NoError(t, f.name(""))
	require.Empty(t, pending(), "removing the canceller withdraws the choice too")
	require.Empty(t, f.params().CancellerAddress)
	require.NoError(t, f.name(brake.String()))
	require.NoError(t, f.accept(brake), "an empty seat is taken the same way")
}

// A protected update cannot turn into a wider one while it waits: when the
// parameters move under it, its version no longer matches and it fails.
func TestAProtectedUpdateNeverRevertsAnotherChange(t *testing.T) {
	f := newFixture(t)
	longer := f.queue(f.paramsUpdate(func(p *types.TimelockParamsV1) { p.DelaySeconds = 72 * hour }))
	replace := f.queue(f.paramsUpdate(func(p *types.TimelockParamsV1) { p.CancellerAddress = somebody.String() }))
	require.True(t, f.operation(replace).NotCancellable)
	f.block(48 * hour)
	require.Equal(t, executed, f.status(longer))
	require.Equal(t, failed, f.status(replace))
	require.Contains(t, f.operation(replace).FailureReason, "version mismatch")
	require.Equal(t, 72*hour, f.params().DelaySeconds)
	require.Equal(t, brake.String(), f.params().CancellerAddress)
}

// With governance itself as the canceller, a queued message can cancel. It must
// not touch the operation it runs in, and one it cancels must not run.
func TestExecutionIsNotReentrant(t *testing.T) {
	genesis := types.DefaultGenesis()
	genesis.Params.CancellerAddress = govAddress.String()
	f := newFixtureFrom(t, *genesis)
	cancelOperation := func(id uint64) sdk.Msg {
		return &types.MsgCancelTimelocked{CancellerAddress: govAddress.String(), OperationId: id, Reason: "from inside"}
	}
	self := f.queue(spend("good", 1), cancelOperation(1))
	other := f.queue(spend("good", 2), cancelOperation(3))
	victim := f.queue(spend("good", 3))
	f.block(48 * hour)
	require.Equal(t, uint64(1), self)
	require.Equal(t, failed, f.status(self))
	require.Contains(t, f.operation(self).FailureReason, "no longer queued")
	require.Equal(t, executed, f.status(other))
	require.Equal(t, cancelled, f.status(victim))
	require.Equal(t, []uint64{2}, f.ran())
	require.Empty(t, f.queueKeys())
}

func TestUpdateParams(t *testing.T) {
	f := newFixture(t)
	valid := func() *types.MsgUpdateTimelockParams {
		return f.paramsUpdate(func(p *types.TimelockParamsV1) { p.MaxMessagesPerOperation = 3 })
	}
	for name, tc := range map[string]struct {
		change func(*types.MsgUpdateTimelockParams)
		want   error
	}{
		"signer":        {func(m *types.MsgUpdateTimelockParams) { m.Authority = brake.String() }, types.ErrInvalidAuthority},
		"version":       {func(m *types.MsgUpdateTimelockParams) { m.ExpectedVersion++ }, types.ErrParamsVersionMismatch},
		"no version":    {func(m *types.MsgUpdateTimelockParams) { m.ExpectedVersion = 0 }, types.ErrParamsVersionMismatch},
		"zero delay":    {func(m *types.MsgUpdateTimelockParams) { m.Params.DelaySeconds = 0 }, types.ErrInvalidParams},
		"huge delay":    {func(m *types.MsgUpdateTimelockParams) { m.Params.DelaySeconds = math.MaxUint64 }, types.ErrInvalidParams},
		"no executions": {func(m *types.MsgUpdateTimelockParams) { m.Params.MaxExecutionsPerBlock = 0 }, types.ErrInvalidParams},
		"foreign canceler": {func(m *types.MsgUpdateTimelockParams) {
			m.Params.CancellerAddress = sdk.MustBech32ifyAddressBytes("cosmos", somebody)
		}, types.ErrInvalidParams},
	} {
		t.Run(name, func(t *testing.T) {
			before := f.params()
			update := valid()
			tc.change(update)
			_, err := f.server.UpdateTimelockParams(f.ctx, update)
			require.ErrorIs(t, err, tc.want)
			require.Equal(t, before, f.params())
		})
	}
	response, err := f.server.UpdateTimelockParams(f.ctx, valid())
	require.NoError(t, err)
	require.Equal(t, uint64(2), response.NewVersion)
	require.Equal(t, uint32(3), f.params().MaxMessagesPerOperation)
	meta, err := f.k.ParamsMeta.Get(f.ctx)
	require.NoError(t, err)
	require.Equal(t, types.TimelockParamsMetaState{ParamsVersion: 2, UpdatedHeight: uint64(f.ctx.BlockHeight())}, meta)

	genesis := types.DefaultGenesis()
	genesis.Params.CancellerAddress = sdk.MustBech32ifyAddressBytes("cosmos", somebody)
	require.ErrorContains(t, f.k.InitGenesis(f.ctx, *genesis), "canceller_address")
}

func TestExportAndImportKeepTheQueueOrder(t *testing.T) {
	f := newFixture(t)
	f.queue(spend("fail", 100))
	f.block(48 * hour)
	f.queue(spend("good", 1))
	f.queue(spend("good", 2), spend("good", 3))
	shorten := f.paramsUpdate(func(p *types.TimelockParamsV1) { p.DelaySeconds = hour })
	_, err := f.server.UpdateTimelockParams(f.ctx, shorten)
	require.NoError(t, err)
	f.queue(spend("good", 4))
	gone := f.queue(spend("good", 5))
	require.NoError(t, f.cancel(brake, gone))
	require.NoError(t, f.name(somebody.String()))
	f.queue(f.paramsUpdate(func(p *types.TimelockParamsV1) { p.CancellerAddress = "" }))
	f.queue(spend("good", 6))
	f.block(hour / 2)

	exported, err := f.k.ExportGenesis(f.ctx)
	require.NoError(t, err)
	raw, err := f.cdc.MarshalJSON(exported)
	require.NoError(t, err)
	var decoded types.GenesisState
	require.NoError(t, f.cdc.UnmarshalJSON(raw, &decoded))

	g := newFixtureFrom(t, decoded)
	g.ctx = g.ctx.WithBlockHeight(f.ctx.BlockHeight()).WithBlockTime(f.ctx.BlockTime())
	again, err := g.k.ExportGenesis(g.ctx)
	require.NoError(t, err)
	rawAgain, err := g.cdc.MarshalJSON(again)
	require.NoError(t, err)
	require.Equal(t, string(raw), string(rawAgain))
	keys := f.queueKeys()
	require.Len(t, keys, 5)
	require.Equal(t, uint64(4), keys[0].K2(), "the shorter delay runs first")
	require.Equal(t, keys, g.queueKeys())

	for range 3 {
		f.block(24 * hour)
		g.block(24 * hour)
	}
	require.Equal(t, []uint64{4, 6, 1, 2, 3}, f.ran())
	require.Equal(t, f.ran(), g.ran())
}

// A row this binary cannot decode must neither stop the chain nor hold a slot.
func TestUndecodableOperationsLeaveTheQueue(t *testing.T) {
	f := newFixture(t)
	unknown := f.queue(spend("good", 1))
	operation := f.operation(unknown)
	operation.Messages[0].TypeUrl = "/retired.v1.MsgGone"
	require.NoError(t, f.k.Operations.Set(f.ctx, unknown, operation))
	corrupt := f.queue(spend("good", 2))
	rowKey, err := collections.EncodeKeyWithPrefix(types.OperationsPrefix.Bytes(), collections.Uint64Key, corrupt)
	require.NoError(t, err)
	f.ctx.KVStore(f.storeKey).Set(rowKey, []byte{0xff})
	missing := f.queue(spend("good", 3))
	require.NoError(t, f.k.Operations.Remove(f.ctx, missing))
	f.queue(spend("good", 4))

	f.block(48 * hour)
	require.Equal(t, []uint64{4}, f.ran())
	require.Empty(t, f.queueKeys())
	stored := f.operation(unknown)
	require.Equal(t, failed, stored.Status)
	require.Empty(t, stored.Messages)
	require.NoError(t, stored.Validate())
	require.Equal(t, []string{
		"timelock.v1.EventOperationFailed", "timelock.v1.EventOperationFailed", "timelock.v1.EventOperationFailed",
		"effect", "timelock.v1.EventOperationExecuted",
	}, f.eventTypes())
}

// Rows from a genesis file never went through QueueTimelocked, so execution
// applies the same checks again.
func TestExecutionChecksTheMessagesAgain(t *testing.T) {
	legacy, err := govv1.NewLegacyContent(govv1beta1.NewTextProposal("t", "d"), govAddress.String())
	require.NoError(t, err)
	now := uint64(genesisTime.Unix())
	genesis := types.DefaultGenesis()
	for _, message := range []sdk.Msg{
		banktypes.NewMsgSend(somebody, somebody, sdk.NewCoins(sdk.NewInt64Coin("good", 1))),
		&types.MsgQueueTimelocked{Authority: govAddress.String(), Messages: pack(t, spend("good", 1))},
		legacy,
	} {
		genesis.Operations = append(genesis.Operations, types.QueuedOperation{
			Id: genesis.NextOperationId, Messages: pack(t, message), Status: queued, QueuedTime: now, ExecutableTime: now + 1, QueuedHeight: 1,
		})
		genesis.NextOperationId++
	}
	f := newFixtureFrom(t, *genesis)
	f.block(1)
	for id := uint64(1); id <= 3; id++ {
		require.Equal(t, failed, f.status(id))
	}
	require.Empty(t, f.ran())
	next, err := f.k.NextOperationID.Get(f.ctx)
	require.NoError(t, err)
	require.Equal(t, uint64(4), next, "nothing was queued from inside an operation")
}

// panickyRouter and panickyCodec stand for a later binary in which the check or
// the decoding of a message that is already queued panics.
type panickyRouter struct{ baseapp.MessageRouter }

func (r panickyRouter) Handler(msg sdk.Msg) baseapp.MsgServiceHandler {
	if send, ok := msg.(*banktypes.MsgSend); ok && send.Amount[0].Denom == "broken" {
		panic("no route for " + send.String())
	}
	return r.MessageRouter.Handler(msg)
}

type panickyCodec struct{ codec.Codec }

func (c panickyCodec) UnpackAny(message *codectypes.Any, target any) error {
	if bytes.Contains(message.GetValue(), []byte("broken")) {
		panic("unknown type " + message.GetTypeUrl())
	}
	return c.Codec.UnpackAny(message, target)
}

// A panic before the messages run must not keep the operation at the head of the
// queue, where a full block of them would stop every later operation.
func TestAPanicBeforeTheMessagesRunLeavesTheQueue(t *testing.T) {
	const send = "/cosmos.bank.v1beta1.MsgSend"
	for name, tc := range map[string]struct {
		upgrade func(*Keeper)
		index   uint32
		reason  string
	}{
		"check":  {func(k *Keeper) { k.router = panickyRouter{k.router} }, 1, "checking " + send + " panicked"},
		"decode": {func(k *Keeper) { k.cdc = panickyCodec{k.cdc} }, 0, "the messages cannot be decoded"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			perBlock := int(f.params().MaxExecutionsPerBlock)
			var broken []uint64
			for range perBlock {
				broken = append(broken, f.queue(spend("good", 1), spend("broken", 2)))
			}
			later := f.queue(spend("good", 3))
			tc.upgrade(&f.k)

			f.block(48 * hour)
			require.Len(t, f.queueKeys(), 1, "only the later operation still waits")
			for _, id := range broken {
				operation := f.operation(id)
				require.Equal(t, failed, operation.Status)
				require.Equal(t, tc.index, operation.FailedMessageIndex)
				require.Equal(t, tc.reason, operation.FailureReason)
				require.NoError(t, operation.Validate())
			}
			f.block(1)
			require.Equal(t, executed, f.status(later))
			require.Equal(t, []uint64{3}, f.ran())
			require.Empty(t, f.queueKeys())
		})
	}
}

// A failed read is a fault of this node. Recording the operation as failed would
// make its state differ from the others'.
func TestAStoreFaultIsNotAFailedOperation(t *testing.T) {
	f := newFixture(t)
	f.queue(spend("later", 1))
	f.k.router = faultyRouter{f.k.router}
	require.PanicsWithValue(t, errStoreFault, func() { f.block(48 * hour) })
}

type faultyRouter struct{ baseapp.MessageRouter }

func (faultyRouter) Handler(sdk.Msg) baseapp.MsgServiceHandler { panic(errStoreFault) }

func TestAPanicWhileQueueingIsRefused(t *testing.T) {
	f := newFixture(t)
	f.k.router = panickyRouter{f.k.router}
	f.server = NewMsgServerImpl(f.k)
	_, err := f.tryQueue(spend("broken", 1))
	require.ErrorIs(t, err, types.ErrInvalidOperation)
	require.Empty(t, f.queueKeys())
}

func TestQueries(t *testing.T) {
	f := newFixture(t)
	for i := int64(1); i <= 60; i++ {
		f.queue(spend("good", i))
	}
	for id := uint64(1); id <= 60; id += 20 {
		require.NoError(t, f.cancel(brake, id))
	}
	ids := func(request *types.QueryOperationsRequest) ([]uint64, uint64) {
		response, err := f.query.Operations(f.ctx, request)
		require.NoError(t, err)
		found := []uint64{}
		for _, operation := range response.Operations {
			found = append(found, operation.Id)
		}
		return found, response.Next
	}
	page, next := ids(&types.QueryOperationsRequest{})
	require.Len(t, page, 50)
	require.Equal(t, uint64(60), page[0])
	require.Equal(t, uint64(11), next)
	page, next = ids(&types.QueryOperationsRequest{StartBefore: next})
	require.Len(t, page, 10)
	require.Equal(t, uint64(10), page[0])
	require.Zero(t, next)
	page, next = ids(&types.QueryOperationsRequest{Status: cancelled, Limit: 2})
	require.Equal(t, []uint64{41, 21}, page)
	require.Equal(t, uint64(21), next)
	page, next = ids(&types.QueryOperationsRequest{Status: cancelled, Limit: 2, StartBefore: next})
	require.Equal(t, []uint64{1}, page)
	require.Zero(t, next)
	page, next = ids(&types.QueryOperationsRequest{Status: failed, Limit: 200})
	require.Empty(t, page)
	require.Zero(t, next)
	for _, request := range []*types.QueryOperationsRequest{nil, {Limit: 201}, {Status: 9}} {
		_, err := f.query.Operations(f.ctx, request)
		require.Error(t, err)
	}

	response, err := f.query.Operation(f.ctx, &types.QueryOperationRequest{OperationId: 7})
	require.NoError(t, err)
	raw, err := f.cdc.Marshal(response)
	require.NoError(t, err)
	var decoded types.QueryOperationResponse
	require.NoError(t, f.cdc.Unmarshal(raw, &decoded))
	require.IsType(t, &banktypes.MsgSend{}, decoded.Operation.Messages[0].GetCachedValue(), "a client can read the messages")
	list, err := f.query.Operations(f.ctx, &types.QueryOperationsRequest{Limit: 1})
	require.NoError(t, err)
	raw, err = f.cdc.Marshal(list)
	require.NoError(t, err)
	var decodedList types.QueryOperationsResponse
	require.NoError(t, f.cdc.Unmarshal(raw, &decodedList))
	require.IsType(t, &banktypes.MsgSend{}, decodedList.Operations[0].Messages[0].GetCachedValue())
	for _, request := range []*types.QueryOperationRequest{nil, {}, {OperationId: 61}} {
		_, err := f.query.Operation(f.ctx, request)
		require.Error(t, err)
	}
	params, err := f.query.Params(f.ctx, &types.QueryParamsRequest{})
	require.NoError(t, err)
	require.Equal(t, f.params(), params.Params)
}

// Random sequences checked against a plain model of the queue.
func TestRandomSequences(t *testing.T) {
	type entry struct {
		id, due uint64
		number  uint64
		succeed bool
	}
	for seed := int64(0); seed < 40; seed++ {
		random := rand.New(rand.NewSource(seed))
		f := newFixture(t)
		var model []entry
		want := []uint64{}
		number := int64(0)
		for range 120 {
			for range random.Intn(6) {
				switch random.Intn(8) {
				case 0:
					_, err := f.server.UpdateTimelockParams(f.ctx, f.paramsUpdate(func(p *types.TimelockParamsV1) {
						p.DelaySeconds = 1 + uint64(random.Intn(40))
						p.MaxExecutionsPerBlock = 1 + uint32(random.Intn(4))
					}))
					require.NoError(t, err)
				case 1:
					if len(model) == 0 {
						continue
					}
					i := random.Intn(len(model))
					require.NoError(t, f.cancel(brake, model[i].id))
					model = append(model[:i], model[i+1:]...)
				default:
					number++
					denom := []string{"good", "good", "good", "fail", "panic", "gas"}[random.Intn(6)]
					response, err := f.tryQueue(spend(denom, number))
					require.NoError(t, err)
					model = append(model, entry{response.OperationId, response.ExecutableTime, uint64(number), denom == "good"})
				}
			}
			f.block(uint64(random.Intn(12)))
			sort.Slice(model, func(i, j int) bool {
				if model[i].due != model[j].due {
					return model[i].due < model[j].due
				}
				return model[i].id < model[j].id
			})
			now := uint64(f.ctx.BlockTime().Unix())
			for n := uint32(0); n < f.params().MaxExecutionsPerBlock && len(model) > 0 && model[0].due <= now; n++ {
				if model[0].succeed {
					want = append(want, model[0].number)
				}
				model = model[1:]
			}
			keys := f.queueKeys()
			require.Len(t, keys, len(model))
			for i, key := range keys {
				require.Equal(t, collections.Join(model[i].due, model[i].id), key)
			}
			require.Equal(t, want, f.ran())
		}
		exported, err := f.k.ExportGenesis(f.ctx)
		require.NoError(t, err)
		require.NoError(t, exported.Validate())
	}
}

func TestMainnetKeepsItsMinimumDelay(t *testing.T) {
	genesis := types.DefaultGenesis()
	f := newFixtureOn(t, "trueopen-1", *genesis)
	shorter := f.paramsUpdate(func(p *types.TimelockParamsV1) { p.DelaySeconds = 48*hour - 1 })
	_, err := f.server.UpdateTimelockParams(f.ctx, shorter)
	require.ErrorIs(t, err, types.ErrInvalidParams)
	id := f.queue(shorter)
	f.block(48 * hour)
	require.Equal(t, failed, f.status(id))
	require.Equal(t, 48*hour, f.params().DelaySeconds)
	_, err = f.server.UpdateTimelockParams(f.ctx, f.paramsUpdate(func(p *types.TimelockParamsV1) { p.DelaySeconds = 49 * hour }))
	require.NoError(t, err)

	genesis.Params.DelaySeconds = hour
	require.ErrorContains(t, f.k.InitGenesis(f.ctx, *genesis), "delay_seconds")
	require.NoError(t, newFixtureOn(t, "trueopen-testnet-1", *genesis).params().Validate())
}
