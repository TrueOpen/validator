package types

import (
	"fmt"
	"strings"
	"unicode/utf8"

	sdk "github.com/cosmos/cosmos-sdk/types"

	shared "github.com/TrueOpen/node/x/shared/types"
)

const (
	// maxCancelReasonBytes is the longest reason a canceller may give.
	maxCancelReasonBytes = 256
	// maxFailureReasonBytes bounds the stored text of a failed message.
	maxFailureReasonBytes = 512
)

// ValidateCancelReason accepts 1-256 bytes of UTF-8.
func ValidateCancelReason(reason string) error {
	if reason == "" || len(reason) > maxCancelReasonBytes || !utf8.ValidString(reason) {
		return fmt.Errorf("reason must be 1-%d bytes of UTF-8", maxCancelReasonBytes)
	}
	return nil
}

// FailureReason makes an error text storable: valid UTF-8, bounded, never empty.
func FailureReason(text string) string {
	text = strings.ToValidUTF8(text, "")
	if len(text) > maxFailureReasonBytes {
		text = strings.ToValidUTF8(text[:maxFailureReasonBytes], "")
	}
	if text == "" {
		return "unknown error"
	}
	return text
}

// Validate checks that the fields of a stored operation agree with its status.
func (o QueuedOperation) Validate() error {
	if o.ExecutableTime <= o.QueuedTime {
		return fmt.Errorf("executable_time must be after queued_time")
	}
	queued := o.Status == OperationStatus_OPERATION_STATUS_QUEUED
	failed := o.Status == OperationStatus_OPERATION_STATUS_FAILED
	cancelled := o.Status == OperationStatus_OPERATION_STATUS_CANCELLED
	if !queued && !failed && !cancelled && o.Status != OperationStatus_OPERATION_STATUS_EXECUTED {
		return fmt.Errorf("status is invalid")
	}
	if queued != (o.FinishedHeight == 0) {
		return fmt.Errorf("finished_height must be zero exactly while the operation is queued")
	}
	// The messages of an operation this binary could not decode are dropped
	// when it fails.
	if len(o.Messages) == 0 && !failed {
		return fmt.Errorf("messages must not be empty")
	}
	for i, message := range o.Messages {
		if message == nil || message.TypeUrl == "" {
			return fmt.Errorf("messages[%d] has no type", i)
		}
	}
	if failed != (o.FailureReason != "") || (!failed && o.FailedMessageIndex != 0) {
		return fmt.Errorf("failure fields do not match the status")
	}
	if cancelled {
		if _, err := shared.CanonicalBech32Address("cancelled_by_address", o.CancelledByAddress); err != nil {
			return err
		}
		if err := ValidateCancelReason(o.CancelReason); err != nil {
			return err
		}
	} else if o.CancelledByAddress != "" || o.CancelReason != "" {
		return fmt.Errorf("cancel fields do not match the status")
	}
	if o.NotCancellable && (cancelled || (len(o.Messages) != 0 &&
		(len(o.Messages) != 1 || o.Messages[0].TypeUrl != sdk.MsgTypeURL(&MsgUpdateTimelockParams{})))) {
		return fmt.Errorf("not_cancellable is only for one MsgUpdateTimelockParams")
	}
	return nil
}
