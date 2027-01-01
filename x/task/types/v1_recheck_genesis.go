package types

import (
	"fmt"

	shared "github.com/TrueOpen/node/x/shared/types"
)

// validateVerifyFeeOfOrder checks what a row says about the verification fee its user
// gets back. The fee is decided when the audit of the order ends.
func validateVerifyFeeOfOrder(row RecheckOrderState) error {
	if row.VerificationFeeRefundStatus == VerificationFeeRefundStatusV1_VERIFICATION_FEE_REFUND_STATUS_V1_UNSPECIFIED {
		if row.VerificationFeeRefund != nil || row.VerificationFeeArrearsSeq != 0 {
			return fmt.Errorf("a verification fee that is not decided has an amount or an arrears row")
		}
		return nil
	}
	if row.VerificationFeeRefund == nil {
		return fmt.Errorf("a decided verification fee has no amount")
	}
	amount, err := shared.ParseAmount(*row.VerificationFeeRefund)
	if err != nil {
		return fmt.Errorf("verification_fee_refund: %w", err)
	}
	switch row.Status {
	case RecheckOrderStatusV1_RECHECK_ORDER_STATUS_V1_HELD, RecheckOrderStatusV1_RECHECK_ORDER_STATUS_V1_AUDITING,
		RecheckOrderStatusV1_RECHECK_ORDER_STATUS_V1_QUEUED:
		return fmt.Errorf("the verification fee is decided before the audit ended")
	}
	switch row.VerificationFeeRefundStatus {
	case VerificationFeeRefundStatusV1_VERIFICATION_FEE_REFUND_STATUS_V1_PAID:
		if amount == 0 && row.VerificationFeeArrearsSeq != 0 {
			return fmt.Errorf("a verification fee of zero has an arrears row")
		}
		return nil
	case VerificationFeeRefundStatusV1_VERIFICATION_FEE_REFUND_STATUS_V1_OWED:
		if amount == 0 || row.VerificationFeeArrearsSeq == 0 {
			return fmt.Errorf("an owed verification fee has no amount or no arrears row")
		}
		return nil
	default:
		return fmt.Errorf("verification_fee_refund_status is not registered")
	}
}

// ValidateRecheckGenesis checks the recheck rows of a genesis on their own. The
// import compares them with the batches and audit records they belong to.
func ValidateRecheckGenesis(gs RecheckGenesisState) error {
	triggers := make(map[string]RecheckTriggerState, len(gs.Triggers))
	for i, row := range gs.Triggers {
		if _, duplicate := triggers[string(row.TaskId)]; duplicate || len(row.TaskId) != Hash32Len || row.Worker == "" || row.TriggerHeight == 0 {
			return fmt.Errorf("recheck.triggers[%d] is malformed or a duplicate", i)
		}
		switch row.Reason {
		case RecheckReasonV1_RECHECK_REASON_V1_NOT_REGISTERED, RecheckReasonV1_RECHECK_REASON_V1_UNREACHABLE,
			RecheckReasonV1_RECHECK_REASON_V1_REFERENCE_REPORTS:
		default:
			return fmt.Errorf("recheck.triggers[%d].reason is not registered", i)
		}
		switch row.Status {
		case RecheckTriggerStatusV1_RECHECK_TRIGGER_STATUS_V1_SEED_WAIT:
			if len(row.Seed) != 0 || len(row.Periods) == 0 {
				return fmt.Errorf("recheck.triggers[%d] waits for a seed it has, or has nothing to pick", i)
			}
		case RecheckTriggerStatusV1_RECHECK_TRIGGER_STATUS_V1_SELECTING:
			if len(row.Seed) != Hash32Len || len(row.Periods) == 0 {
				return fmt.Errorf("recheck.triggers[%d] picks orders without a seed or a period", i)
			}
		case RecheckTriggerStatusV1_RECHECK_TRIGGER_STATUS_V1_HELD:
			if row.OpenOrders != 0 && !row.OriginClosed {
				return fmt.Errorf("recheck.triggers[%d] audits orders before its own audit ended", i)
			}
		case RecheckTriggerStatusV1_RECHECK_TRIGGER_STATUS_V1_AUDITING:
			if !row.OriginClosed {
				return fmt.Errorf("recheck.triggers[%d] audits orders before its own audit ended", i)
			}
		default:
			return fmt.Errorf("recheck.triggers[%d].status is not registered", i)
		}
		if row.OriginClosed && row.MustAuditActive {
			return fmt.Errorf("recheck.triggers[%d] forces audits after its own audit ended", i)
		}
		if row.OpenOrders > row.AuditedOrders || row.NewlyHeldOrders > row.HeldOrders ||
			row.EndedOrders > row.HeldOrders || row.FailedOrders > row.EndedOrders {
			return fmt.Errorf("recheck.triggers[%d] counts more orders than it picked", i)
		}
		seen := make(map[uint64]struct{}, len(row.Periods))
		for _, period := range row.Periods {
			if _, duplicate := seen[period.Period]; duplicate || period.Orders == 0 || period.Orders >= uint64(V1FenwickCapacity) {
				return fmt.Errorf("recheck.triggers[%d].periods is malformed", i)
			}
			seen[period.Period] = struct{}{}
		}
		triggers[string(row.TaskId)] = row
	}
	holds := make(map[string]uint32, len(gs.Orders))
	waits := make(map[string]bool)
	positions := make(map[string]struct{}, len(gs.Holds))
	for i, row := range gs.Holds {
		trigger, known := triggers[string(row.TriggerTaskId)]
		position := fmt.Sprintf("%X/%d", row.TriggerTaskId, row.Position)
		if _, duplicate := positions[position]; duplicate || !known || row.Position == 0 || row.Position > trigger.HeldOrders || len(row.TaskId) != Hash32Len {
			return fmt.Errorf("recheck.holds[%d] is malformed, a duplicate, or names no recheck", i)
		}
		positions[position] = struct{}{}
		waits[string(row.TriggerTaskId)] = true
		holds[string(row.TaskId)]++
	}
	orders := make(map[string]struct{}, len(gs.Orders))
	open := make(map[string]uint32, len(gs.Triggers))
	for i, row := range gs.Orders {
		if _, duplicate := orders[string(row.TaskId)]; duplicate || len(row.TaskId) != Hash32Len || row.Worker == "" {
			return fmt.Errorf("recheck.orders[%d] is malformed or a duplicate", i)
		}
		orders[string(row.TaskId)] = struct{}{}
		amount, err := shared.ParseAmount(row.HeldAmount)
		if err != nil {
			return fmt.Errorf("recheck.orders[%d].held_amount: %w", i, err)
		}
		if row.Holds != holds[string(row.TaskId)] {
			return fmt.Errorf("recheck.orders[%d].holds disagrees with recheck.holds", i)
		}
		if err := validateVerifyFeeOfOrder(row); err != nil {
			return fmt.Errorf("recheck.orders[%d]: %w", i, err)
		}
		auditing, queued, held := false, false, true
		switch row.Status {
		case RecheckOrderStatusV1_RECHECK_ORDER_STATUS_V1_HELD:
			if row.Holds == 0 || row.AuditHeight != 0 {
				return fmt.Errorf("recheck.orders[%d] is held by no recheck", i)
			}
		case RecheckOrderStatusV1_RECHECK_ORDER_STATUS_V1_AUDITING:
			auditing = true
		case RecheckOrderStatusV1_RECHECK_ORDER_STATUS_V1_QUEUED:
			auditing, queued = true, true
		case RecheckOrderStatusV1_RECHECK_ORDER_STATUS_V1_RELEASE_WAIT:
		case RecheckOrderStatusV1_RECHECK_ORDER_STATUS_V1_RELEASED,
			RecheckOrderStatusV1_RECHECK_ORDER_STATUS_V1_REFUNDED,
			RecheckOrderStatusV1_RECHECK_ORDER_STATUS_V1_FORFEITED:
			held = false
			if row.AuditHeight == 0 {
				return fmt.Errorf("recheck.orders[%d] ended without an audit and is not kept", i)
			}
		default:
			return fmt.Errorf("recheck.orders[%d].status is not registered", i)
		}
		if held != (amount != 0) || auditing != (row.DueHeight != 0) || queued != (row.QueuedHeight != 0) || (row.HoldsPlace && (!auditing || queued)) {
			return fmt.Errorf("recheck.orders[%d] does not match its status", i)
		}
		if auditing {
			if _, known := triggers[string(row.TriggerTaskId)]; !known || row.AuditHeight == 0 {
				return fmt.Errorf("recheck.orders[%d] is audited by no recheck", i)
			}
			open[string(row.TriggerTaskId)]++
		}
	}
	for task := range holds {
		if _, known := orders[task]; !known {
			return fmt.Errorf("recheck.holds names an order without a row")
		}
	}
	active := make(map[string]uint32)
	for i, row := range gs.Triggers {
		if row.OpenOrders != open[string(row.TaskId)] {
			return fmt.Errorf("recheck.triggers[%d].open_orders disagrees with recheck.orders", i)
		}
		// Under freeze_rule 1 it also waits for orders that another recheck audits.
		if row.Status == RecheckTriggerStatusV1_RECHECK_TRIGGER_STATUS_V1_AUDITING && row.OpenOrders == 0 && !waits[string(row.TaskId)] {
			return fmt.Errorf("recheck.triggers[%d] audits no order", i)
		}
		if row.MustAuditActive {
			active[row.Worker]++
		}
	}
	workers := make(map[string]struct{}, len(gs.MustAudits))
	for i, row := range gs.MustAudits {
		if _, duplicate := workers[row.Worker]; duplicate || row.Worker == "" || (row.Level == 0 && row.Remaining == 0 && row.ActiveRechecks == 0) || row.Remaining > row.Level {
			return fmt.Errorf("recheck.must_audits[%d] is malformed or a duplicate", i)
		}
		if row.ActiveRechecks != active[row.Worker] {
			return fmt.Errorf("recheck.must_audits[%d].active_rechecks disagrees with recheck.triggers", i)
		}
		workers[row.Worker] = struct{}{}
	}
	for worker := range active {
		if _, known := workers[worker]; !known {
			return fmt.Errorf("a recheck forces the audits of a worker without a recheck.must_audits row")
		}
	}
	return nil
}
