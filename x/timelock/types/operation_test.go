package types

import (
	"strings"
	"testing"
	"unicode/utf8"

	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"
)

func queuedOperation() QueuedOperation {
	return QueuedOperation{
		Id: 1, Messages: []*codectypes.Any{{TypeUrl: "/bank.Msg"}}, Status: OperationStatus_OPERATION_STATUS_QUEUED,
		QueuedTime: 10, ExecutableTime: 20, QueuedHeight: 5,
	}
}

func TestOperationValidate(t *testing.T) {
	canceller := sdk.AccAddress(make([]byte, 20)).String()
	finish := func(status OperationStatus, more func(*QueuedOperation)) func(*QueuedOperation) {
		return func(o *QueuedOperation) {
			o.Status, o.FinishedHeight = status, 9
			if more != nil {
				more(o)
			}
		}
	}
	expedited := func(more func(*QueuedOperation)) func(*QueuedOperation) {
		return func(o *QueuedOperation) {
			o.Messages[0].TypeUrl = "/cosmos.upgrade.v1beta1.MsgSoftwareUpgrade"
			o.ExpeditedByAddress, o.ExpediteReason, o.ExpeditedHeight = canceller, "fault", 6
			more(o)
		}
	}
	failed, executed, cancelled := OperationStatus_OPERATION_STATUS_FAILED, OperationStatus_OPERATION_STATUS_EXECUTED, OperationStatus_OPERATION_STATUS_CANCELLED
	for name, tc := range map[string]struct {
		change func(*QueuedOperation)
		want   string
	}{
		"queued":   {func(*QueuedOperation) {}, ""},
		"executed": {finish(executed, nil), ""},
		"failed":   {finish(failed, func(o *QueuedOperation) { o.FailureReason = "no" }), ""},
		"failed without messages": {finish(failed, func(o *QueuedOperation) {
			o.FailureReason, o.Messages = "no", nil
		}), ""},
		"cancelled": {finish(cancelled, func(o *QueuedOperation) {
			o.CancelledByAddress, o.CancelReason = canceller, "wrong"
		}), ""},
		"protected": {func(o *QueuedOperation) {
			o.NotCancellable, o.Messages[0].TypeUrl = true, "/timelock.v1.MsgUpdateTimelockParams"
		}, ""},
		"expedited in the block it was queued": {expedited(func(o *QueuedOperation) { o.ExecutableTime = 10 }), ""},
		"expedited and cancelled": {finish(cancelled, expedited(func(o *QueuedOperation) {
			o.CancelledByAddress, o.CancelReason = canceller, "wrong"
		})), ""},
		"expedited before it began":       {expedited(func(o *QueuedOperation) { o.ExecutableTime = 9 }), "executable_time"},
		"expedited before it was queued":  {expedited(func(o *QueuedOperation) { o.ExpeditedHeight = 4 }), "expedited_height"},
		"expedited by nobody":             {expedited(func(o *QueuedOperation) { o.ExpeditedByAddress = "" }), "expedited_by_address"},
		"expedited without a reason":      {expedited(func(o *QueuedOperation) { o.ExpediteReason = "" }), "reason"},
		"expedited without a height":      {expedited(func(o *QueuedOperation) { o.ExpeditedHeight = 0 }), "expedited_height"},
		"expedited ordinary message":      {expedited(func(o *QueuedOperation) { o.Messages[0].TypeUrl = "/bank.Msg" }), "software upgrade"},
		"expedited with a second message": {expedited(func(o *QueuedOperation) { o.Messages = append(o.Messages, o.Messages[0]) }), "software upgrade"},

		"no delay":                   {func(o *QueuedOperation) { o.ExecutableTime = 10 }, "executable_time"},
		"no status":                  {func(o *QueuedOperation) { o.Status = 0 }, "status"},
		"unknown status":             {func(o *QueuedOperation) { o.Status = 9 }, "status"},
		"queued and finished":        {func(o *QueuedOperation) { o.FinishedHeight = 1 }, "finished_height"},
		"executed and not finished":  {func(o *QueuedOperation) { o.Status = executed }, "finished_height"},
		"no messages":                {func(o *QueuedOperation) { o.Messages = nil }, "messages"},
		"nil message":                {func(o *QueuedOperation) { o.Messages[0] = nil }, "no type"},
		"queued with a failure":      {func(o *QueuedOperation) { o.FailureReason = "no" }, "failure fields"},
		"queued with a failed index": {func(o *QueuedOperation) { o.FailedMessageIndex = 1 }, "failure fields"},
		"failed without a reason":    {finish(failed, nil), "failure fields"},
		"cancelled by nobody":        {finish(cancelled, nil), "cancelled_by_address"},
		"cancelled without a reason": {finish(cancelled, func(o *QueuedOperation) { o.CancelledByAddress = canceller }), "reason"},
		"queued with a canceller":    {func(o *QueuedOperation) { o.CancelledByAddress = canceller }, "cancel fields"},
		"protected ordinary message": {func(o *QueuedOperation) { o.NotCancellable = true }, "not_cancellable"},
		"protected and yet cancelled": {finish(cancelled, func(o *QueuedOperation) {
			o.CancelledByAddress, o.CancelReason, o.NotCancellable = canceller, "wrong", true
		}), "not_cancellable"},
	} {
		t.Run(name, func(t *testing.T) {
			operation := queuedOperation()
			tc.change(&operation)
			genesis := DefaultGenesis()
			genesis.NextOperationId = 2
			genesis.Operations = []QueuedOperation{operation}
			if tc.want == "" {
				require.NoError(t, genesis.Validate())
				return
			}
			require.ErrorContains(t, genesis.Validate(), tc.want)
		})
	}

	genesis := DefaultGenesis()
	genesis.NextOperationId = 2
	genesis.Operations = []QueuedOperation{queuedOperation(), queuedOperation()}
	require.ErrorContains(t, genesis.Validate(), "duplicate id")
	genesis.Operations = genesis.Operations[:1]
	genesis.NextOperationId = 1
	require.ErrorContains(t, genesis.Validate(), "next_operation_id")
}

func TestReasons(t *testing.T) {
	require.NoError(t, ValidateCancelReason(strings.Repeat("a", 256)))
	for _, reason := range []string{"", strings.Repeat("a", 257), "\xff"} {
		require.Error(t, ValidateCancelReason(reason))
	}
	require.Equal(t, "unknown error", FailureReason("\xff"))
	require.Equal(t, "ab", FailureReason("a\xffb"))
	long := FailureReason("a" + strings.Repeat("界", 400))
	require.True(t, utf8.ValidString(long))
	require.LessOrEqual(t, len(long), maxFailureReasonBytes)
	require.Greater(t, len(long), maxFailureReasonBytes-3)
}
