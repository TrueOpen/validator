package keeper

import (
	"context"
	"errors"
	"fmt"
	"math"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	"github.com/TrueOpen/node/x/task/types"
)

// unbondingWinnerRefusal refuses a record because of the winner's own unbonding.
// The receipt it leaves excludes the ticket from dispatch compensation, which a
// Task Builder owes for a record it failed to make. It is not a fault.
func unbondingWinnerRefusal() error {
	return &dispatchWinnerIneligibleError{
		reason:      types.DispatchWinnerIneligibleReasonV1_DISPATCH_WINNER_INELIGIBLE_REASON_V1_UNBONDING,
		receiptOnly: true,
	}
}

// refusedForOwnUnbonding reports whether refuse, which refuses bond, would accept
// it had the operator not asked for the unbondings still outstanding. A Worker
// that has none, or no bond at all, is never refused for one.
func refusedForOwnUnbonding(bond hubtypes.ServiceBondSnapshot, refuse func(hubtypes.ServiceBondSnapshot) error) bool {
	if bond.PendingUnbonding == 0 {
		return false
	}
	for _, amount := range []*uint64{&bond.ActiveBond, &bond.EffectiveActiveBond, &bond.AvailableBond} {
		sum, overflow := checkedAddUint64(*amount, bond.PendingUnbonding)
		if overflow {
			sum = math.MaxUint64
		}
		*amount = sum
	}
	return refuse(bond) == nil
}

// onTimeWinnerRefusal turns the refusal of an ineligible winner into RECORD_LATE
// when the record is past its deadline. The Task Builder missed the deadline, and
// what became of the Worker's bond since then neither excludes the ticket from
// compensation nor is a fault. Another refusal keeps its own code.
func (k Keeper) onTimeWinnerRefusal(ctx context.Context, err error, order types.TaskOrderV3, ticket *types.DispatchTicketV1, height uint64) error {
	var ineligible *dispatchWinnerIneligibleError
	if !errors.As(err, &ineligible) {
		return err
	}
	params, paramsErr := k.ParamsForSession(ctx, order.SessionId)
	if paramsErr != nil {
		return paramsErr
	}
	deadline, _, boundsErr := dispatchWindowBounds(order.EarliestSubmitHeight, ticket.BoundChangeHeight, params.Dispatch.RecordDeadlineBlocks, params.Dispatch.DispatchCompensationClaimWindowBlocks)
	if boundsErr != nil {
		return invalidDispatchTicket(boundsErr.Error())
	}
	if height > deadline {
		return rejectDispatch(types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_RECORD_LATE, fmt.Errorf("dispatch record is late"))
	}
	return err
}
