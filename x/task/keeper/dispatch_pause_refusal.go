package keeper

import (
	"errors"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	"github.com/TrueOpen/node/x/task/types"
)

// pausedWinnerRefusal refuses a record because the chain has stopped the winner for
// being late, or the winner asked for it. As with unbondingWinnerRefusal the Task Builder
// did what it owed: the receipt excludes the ticket from dispatch compensation, and is not
// a fault.
func pausedWinnerRefusal() error {
	return &dispatchWinnerIneligibleError{
		reason:      types.DispatchWinnerIneligibleReasonV1_DISPATCH_WINNER_INELIGIBLE_REASON_V1_PAUSED,
		receiptOnly: true,
	}
}

func refusedForPause(err error) bool {
	var ineligible *dispatchWinnerIneligibleError
	return errors.As(err, &ineligible) && ineligible.reason == types.DispatchWinnerIneligibleReasonV1_DISPATCH_WINNER_INELIGIBLE_REASON_V1_PAUSED
}

// pausedWithoutFault reports whether a stop that the Worker brought on itself by being
// late is in force, the one near the end of a freeze, or the one it asked for. Any other
// reason to stop it does not count here.
func pausedWithoutFault(bond hubtypes.ServiceBondSnapshot) bool {
	return bond.PauseReasons&(hubtypes.WorkerPauseReasonLateSubmission|hubtypes.WorkerPauseReasonTimeout|hubtypes.WorkerPauseReasonFreezeEnding|hubtypes.WorkerPauseReasonOperator) != 0
}
