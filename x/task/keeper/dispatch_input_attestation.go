package keeper

import (
	"context"
	"fmt"

	errorsmod "cosmossdk.io/errors"

	"github.com/TrueOpen/wire/dispatch"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// validateInputAttestation checks the attestation fields of a ticket and its
// accept against the mode of the order. params are the current parameters, never
// those a Session froze.
func validateInputAttestation(mode uint32, ticket *types.DispatchTicketV1, accept *types.DispatchAcceptV1) error {
	if mode == dispatch.InputAttestationOff {
		if ticket.IssueHeight != 0 || ticket.AnswerByMs != 0 {
			return invalidDispatchTicket("the ticket carries issue_height, the order has no input attestation")
		}
		if accept.InputHeld {
			return rejectDispatch(types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_ACCEPT_SIGNATURE_INVALID, fmt.Errorf("the accept carries input_held, the order has no input attestation"))
		}
		return nil
	}
	if accept.InputHeld && ticket.IssueHeight == 0 {
		return rejectDispatch(types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_ACCEPT_SIGNATURE_INVALID, fmt.Errorf("input_held needs a ticket with issue_height"))
	}
	return nil
}

// recordInputAttestation checks the attestation of an order at height and writes
// it to the assignment. Under mode 0 the assignment stays as it is.
func recordInputAttestation(params types.DispatchParamsV1, order types.TaskOrderV3, ticket *types.DispatchTicketV1, accept *types.DispatchAcceptV1, height uint64, assignment *types.TaskAssignmentState) error {
	row, ruleHeight := params.InputAttestationRowFor(order.EarliestSubmitHeight, ticket.BoundChangeHeight)
	if err := validateInputAttestation(row.Mode, ticket, accept); err != nil {
		return err
	}
	if row.Mode == dispatch.InputAttestationOff {
		return nil
	}
	if ticket.IssueHeight > height {
		return invalidDispatchTicket("issue_height is above the current height")
	}
	assignment.InputAttested, assignment.TicketIssueHeight, assignment.AttestationRuleHeight = accept.InputHeld, ticket.IssueHeight, ruleHeight
	return nil
}

// checkInputAttestationUpdate holds a parameter update to appended rows with
// notice: one epoch and the longer of the two record deadlines. A gateway or a
// Worker that read the list before the update has then read it again before an
// order of the new row can be recorded.
func (k Keeper) checkInputAttestationUpdate(ctx context.Context, current, next types.DispatchParamsV1, height uint64) error {
	if len(current.InputAttestationSchedule) == 0 && len(next.InputAttestationSchedule) == 0 {
		return nil
	}
	notice, overflow := shared.CheckedHeightAddV1(k.epochLengthBlocks(ctx), max(current.RecordDeadlineBlocks, next.RecordDeadlineBlocks))
	if overflow {
		return errorsmod.Wrap(types.ErrInvariantBroken, "input attestation notice overflows")
	}
	earliest, overflow := shared.CheckedHeightAddV1(height, notice)
	if overflow {
		return errorsmod.Wrap(types.ErrInvariantBroken, "input attestation notice overflows")
	}
	if err := types.CheckInputAttestationAppend(current.InputAttestationSchedule, next.InputAttestationSchedule, earliest); err != nil {
		return errorsmod.Wrap(types.ErrTaskParamsRuntimeImmutable, err.Error())
	}
	return nil
}
