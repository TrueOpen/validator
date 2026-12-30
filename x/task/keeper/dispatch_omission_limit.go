package keeper

import (
	"bytes"
	"context"
	"fmt"

	"cosmossdk.io/collections"
	storetypes "cosmossdk.io/store/types"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// omissionCharge is what one upheld OMISSION challenge costs the Task Builder.
type omissionCharge struct {
	penalty, compensation             uint64
	penaltyCapped, compensationCapped bool
}

// limitOmissionCharge lowers a charge so that all upheld OMISSION challenges against one
// order take at most max_omission_penalties_per_order penalties and pay at most
// max_omission_compensations_per_order times the compensation of one entitled victim.
// What was in fact taken and paid before counts. A limit of zero does not apply, and
// without a limit nothing is read.
func (k Keeper) limitOmissionCharge(ctx context.Context, row types.DispatchChallengeState, charge omissionCharge, params types.DispatchParamsV1) (omissionCharge, error) {
	if params.MaxOmissionPenaltiesPerOrder == 0 && params.MaxOmissionCompensationsPerOrder == 0 {
		return charge, nil
	}
	penaltyLeft := multipliedLimit(charge.penalty, params.MaxOmissionPenaltiesPerOrder)
	compensationLeft := multipliedLimit(charge.compensation, params.MaxOmissionCompensationsPerOrder)
	// The upheld scopes of the order: the common start of their keys is the kind and
	// the task.
	prefix := append(shared.EnumBE(uint32(row.Kind)), row.TaskId...)
	scopes := new(collections.Range[[]byte]).StartInclusive(prefix).EndExclusive(storetypes.PrefixEndBytes(prefix))
	err := k.DispatchUpheldScope.Walk(ctx, scopes, func(_, faultID []byte) (bool, error) {
		fault, found, err := k.hubKeeper.GetDispatchFault(ctx, row.BuilderAddress, faultID)
		if err != nil {
			return false, err
		}
		if !found || !bytes.Equal(fault.TaskId, row.TaskId) {
			return false, fmt.Errorf("an upheld omission of the order has no fault receipt")
		}
		penalty, err := shared.ParseAmount(fault.PenaltyAmount)
		if err != nil {
			return false, err
		}
		compensation, err := shared.ParseAmount(fault.CompensatedAmount)
		if err != nil {
			return false, err
		}
		penaltyLeft -= min(penalty, penaltyLeft)
		compensationLeft -= min(compensation, compensationLeft)
		return penaltyLeft == 0 && compensationLeft == 0, nil
	})
	if err != nil {
		return charge, err
	}
	if params.MaxOmissionPenaltiesPerOrder != 0 && charge.penalty > penaltyLeft {
		charge.penalty, charge.penaltyCapped = penaltyLeft, true
	}
	if params.MaxOmissionCompensationsPerOrder != 0 && charge.compensation > compensationLeft {
		charge.compensation, charge.compensationCapped = compensationLeft, true
	}
	return charge, nil
}

// multipliedLimit is amount times count, the largest amount if that overflows. It is zero
// without a limit: there is nothing to look for then.
func multipliedLimit(amount uint64, count uint32) uint64 {
	limit, overflow := shared.CheckedMulUint64(amount, uint64(count))
	if overflow {
		return ^uint64(0)
	}
	return limit
}
