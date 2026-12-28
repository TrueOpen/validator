package types

import (
	"fmt"

	sdk "github.com/cosmos/cosmos-sdk/types"
)

// DispatchBasis tells how the GPU node of an order was chosen. The values are
// those of task.v1 DispatchBasisKindV1; emission cannot import the task types.
type DispatchBasis uint32

const (
	// DispatchBasisDrawn is an order placed by the verifiable draw.
	DispatchBasisDrawn DispatchBasis = 1
	// DispatchBasisRenewal is an order that follows a drawn anchor within the
	// renewal limits.
	DispatchBasisRenewal DispatchBasis = 2
	// DispatchBasisCommercial is an order that settles and earns no emission.
	DispatchBasisCommercial DispatchBasis = 3
)

// CheckerFee is what one Checker was paid for a check.
type CheckerFee struct {
	Checker sdk.AccAddress
	Amount  uint64
}

// OrderFlow is what x/task reports once for each order that became final and
// ended with a payment. All amounts are uto1 after refunds and without the
// protocol fee. The validators' part of the fee is not in it: that one is booked
// by CreditValidatorCash, which must succeed or fail with the payment.
type OrderFlow struct {
	// Day is the UTC day the order became final on, which is the current one.
	Day uint64
	// RecordDay is the UTC day the order was recorded for dispatch, which the daily
	// limits belong to. Zero means that it is not known.
	RecordDay      uint64
	ModelID        []byte
	ProfileVersion uint32
	Payer          sdk.AccAddress
	Gateway        sdk.AccAddress
	Worker         sdk.AccAddress
	// ComputeAmount is the net compute amount the order may earn emission for.
	// The caller passes the part that is left after the per-order and renewal
	// limits.
	ComputeAmount uint64
	// InferenceFee is the part of ComputeAmount the GPU node was paid.
	InferenceFee uint64
	// CheckerFees are the check fees paid with this order that count for the model.
	// The caller leaves them out for an order that a limit keeps from emission. Those
	// of an order that was not paid, or not settled yet, count without its amount.
	CheckerFees []CheckerFee
	Basis       DispatchBasis
	// GatewayUnpaid is set when the gateway share of the order went to the
	// security fund: the order earns the gateway no emission either.
	GatewayUnpaid bool
}

// GatewayWeight is what the order adds to the GATEWAY weight.
func (f OrderFlow) GatewayWeight() uint64 {
	if f.GatewayUnpaid {
		return 0
	}
	return f.ComputeAmount
}

// LimitDay is the day whose limits the order counts for: its record day, or the day it
// became final on when the record day is not known, later, or over RecordLagDays ago.
func (f OrderFlow) LimitDay() uint64 {
	if f.RecordDay == 0 || f.RecordDay > f.Day || f.Day-f.RecordDay > RecordLagDays {
		return f.Day
	}
	return f.RecordDay
}

// Validate checks what does not need the store.
func (f OrderFlow) Validate() error {
	if len(f.ModelID) != 32 || f.ProfileVersion == 0 {
		return fmt.Errorf("order flow needs a model id of 32 bytes and a profile version")
	}
	if len(f.Payer) == 0 || len(f.Gateway) == 0 || len(f.Worker) == 0 {
		return fmt.Errorf("order flow needs a payer, a gateway and a worker")
	}
	if f.InferenceFee > f.ComputeAmount {
		return fmt.Errorf("inference fee %d exceeds the compute amount %d", f.InferenceFee, f.ComputeAmount)
	}
	if f.Basis < DispatchBasisDrawn || f.Basis > DispatchBasisCommercial {
		return fmt.Errorf("dispatch basis %d is unknown", f.Basis)
	}
	for _, fee := range f.CheckerFees {
		if len(fee.Checker) == 0 {
			return fmt.Errorf("a checker fee has no checker")
		}
	}
	return nil
}
