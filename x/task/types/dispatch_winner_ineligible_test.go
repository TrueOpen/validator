package types

import (
	"bytes"
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"
)

// Every reason the chain refuses a winner for makes a valid receipt, and no other does.
func TestValidateDispatchWinnerIneligibleReasons(t *testing.T) {
	first := DispatchWinnerIneligibleReasonV1_DISPATCH_WINNER_INELIGIBLE_REASON_V1_BOND_INSUFFICIENT
	last := DispatchWinnerIneligibleReasonV1(len(DispatchWinnerIneligibleReasonV1_name) - 1)
	for reason := first - 1; reason <= last+1; reason++ {
		row := DispatchWinnerIneligibleState{DispatchTicketHash: bytes.Repeat([]byte{1}, 32), TaskId: bytes.Repeat([]byte{2}, 32),
			WorkerOperatorAddress: sdk.AccAddress(bytes.Repeat([]byte{3}, 20)).String(), Reason: reason, RejectedHeight: 1, ClaimWindowCloseHeight: 2}
		err := ValidateDispatchWinnerIneligible(row)
		if reason >= first && reason <= last {
			require.NoError(t, err, reason)
		} else {
			require.Error(t, err, reason)
		}
	}
}
