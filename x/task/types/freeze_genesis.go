package types

import (
	"fmt"

	shared "github.com/TrueOpen/node/x/shared/types"
)

// ValidateFreezeGenesis checks the rows of freeze_rule 1 as far as they can be checked
// without the store. Under the other rule there must be none.
func ValidateFreezeGenesis(gs GenesisState) error {
	if !gs.Params.Verification.FreezeOn() {
		return validateNoFreezeRows(gs)
	}
	if err := validateBatchFunds(gs); err != nil {
		return err
	}
	watched := make(map[string]uint32)
	for _, meta := range gs.TaskAuditMetas {
		if meta.Watched {
			watched[meta.Worker]++
		}
	}
	rows := gs.Freeze
	if rows == nil {
		rows = &FreezeGenesisState{}
	}
	// Written by a version that ends a freeze by its time or executes penalties.
	if len(rows.Forfeits)+len(rows.ForfeitedThrough)+len(rows.ReviewCases)+len(rows.ReviewOrders) != 0 || rows.LastSweptWorker != "" || rows.NextCaseId > 1 {
		return fmt.Errorf("freeze holds rows that this version does not support")
	}
	if rows.Clock.Reading.OutageMs > rows.Clock.Reading.RunMs {
		return fmt.Errorf("freeze.clock counts more outage than time")
	}
	frozen, err := validateFreezes(*rows)
	if err != nil {
		return err
	}
	seen := make(map[string]struct{})
	for i, row := range rows.FreezeCarries {
		if err := addWorker(seen, "freeze.freeze_carries", i, row.Worker); err != nil {
			return err
		}
		if !readingBy(row.Ended, rows.Clock.Reading) {
			return fmt.Errorf("freeze.freeze_carries[%d].ended is ahead of the clock", i)
		}
	}
	seen = make(map[string]struct{})
	sequences := make(map[uint64]struct{})
	for i, row := range rows.PayQueue {
		if err := addWorker(seen, "freeze.pay_queue", i, row.Worker); err != nil {
			return err
		}
		if _, held := frozen[row.Worker]; held {
			return fmt.Errorf("freeze.pay_queue[%d] names a Worker whose pay is frozen", i)
		}
		if _, duplicate := sequences[row.Sequence]; duplicate || row.Sequence == 0 || row.Sequence >= rows.NextPaySequence {
			return fmt.Errorf("freeze.pay_queue[%d].sequence is a duplicate or not below the next one", i)
		}
		sequences[row.Sequence] = struct{}{}
	}
	tasks := make(map[string]struct{})
	for i, row := range rows.HeldOrderPays {
		if err := addTask(tasks, "freeze.held_order_pays", i, row.TaskId); err != nil {
			return err
		}
		if err := positiveAmount(row.Amount); err != nil {
			return fmt.Errorf("freeze.held_order_pays[%d].amount: %w", i, err)
		}
		if (row.Status != OrderPayStatusV1_ORDER_PAY_STATUS_V1_LATE_DUE && row.Status != OrderPayStatusV1_ORDER_PAY_STATUS_V1_PAID &&
			row.Status != OrderPayStatusV1_ORDER_PAY_STATUS_V1_REFUNDED) || row.ReviewPaid || row.Worker == "" || !readingBy(row.Created, rows.Clock.Reading) {
			return fmt.Errorf("freeze.held_order_pays[%d] is malformed", i)
		}
	}
	tasks = make(map[string]struct{})
	for i, row := range rows.RefundsOwed {
		if err := addTask(tasks, "freeze.refunds_owed", i, row.TaskId); err != nil {
			return err
		}
		if err := positiveAmount(row.Amount); err != nil {
			return fmt.Errorf("freeze.refunds_owed[%d].amount: %w", i, err)
		}
		account := row.RefundTarget.Kind == SessionRefundKindV1_SESSION_REFUND_KIND_V1_ACCOUNT && row.RefundTarget.GetAccountAddress() != ""
		note := row.RefundTarget.Kind == SessionRefundKindV1_SESSION_REFUND_KIND_V1_SHIELD_NOTE && len(row.RefundTarget.GetNoteCommitment()) == Hash32Len
		if len(row.SessionId) != Hash32Len || row.Failures == 0 || row.NextAttemptHeight == 0 || (!account && !note) {
			return fmt.Errorf("freeze.refunds_owed[%d] is malformed", i)
		}
	}
	seen = make(map[string]struct{})
	for i, row := range rows.WatchedOrders {
		if err := addWorker(seen, "freeze.watched_orders", i, row.Worker); err != nil {
			return err
		}
		if row.OpenOrders == 0 || row.OpenOrders != watched[row.Worker] {
			return fmt.Errorf("freeze.watched_orders[%d] disagrees with the audit records", i)
		}
		delete(watched, row.Worker)
	}
	if len(watched) != 0 {
		return fmt.Errorf("an audit record is watched and freeze.watched_orders does not count it")
	}
	return nil
}

func validateNoFreezeRows(gs GenesisState) error {
	if gs.Freeze != nil {
		return fmt.Errorf("freeze has rows and freeze_rule is %d", gs.Params.Verification.FreezeRule)
	}
	for i, batch := range gs.WorkerBatches {
		if batch.Created != nil || batch.MemberNetTotal != nil || batch.LateDueAmount != nil || batch.ReviewHeldAmount != nil ||
			batch.DirectPaidAmount != nil || batch.OtherRefundedAmount != nil || batch.PublicationWindowBlocks != 0 {
			return fmt.Errorf("worker_batches[%d] has fields of freeze_rule %d", i, FreezeRuleHold)
		}
	}
	for i, retry := range gs.GetV1Consequences().GetDeadlineRetries() {
		if retry.Kind == V1DeadlineWorkerPay {
			return fmt.Errorf("deadline_retries[%d] is of freeze_rule %d", i, FreezeRuleHold)
		}
	}
	for i, member := range gs.WorkerBatchTasks {
		if member.PayStatus != OrderPayStatusV1_ORDER_PAY_STATUS_V1_UNSPECIFIED {
			return fmt.Errorf("worker_batch_tasks[%d] has fields of freeze_rule %d", i, FreezeRuleHold)
		}
	}
	audits := make(map[string]bool)
	for i, trigger := range gs.GetRecheck().GetTriggers() {
		if trigger.EndedOrders != 0 || trigger.FailedOrders != 0 {
			return fmt.Errorf("recheck.triggers[%d] has fields of freeze_rule %d", i, FreezeRuleHold)
		}
		audits[string(trigger.TaskId)] = trigger.Status == RecheckTriggerStatusV1_RECHECK_TRIGGER_STATUS_V1_AUDITING
	}
	for i, hold := range gs.GetRecheck().GetHolds() {
		if audits[string(hold.TriggerTaskId)] {
			return fmt.Errorf("recheck.holds[%d] waits as under freeze_rule %d", i, FreezeRuleHold)
		}
	}
	for i, escalation := range gs.GetV1Consequences().GetMinerEscalations() {
		if escalation.Suspended || escalation.SuspendedPhaseBlocks != 0 || escalation.Incomplete || escalation.WindowBlocks != 0 ||
			escalation.SupplementBlocks != 0 || escalation.ExtensionsMax != 0 {
			return fmt.Errorf("miner_escalations[%d] has fields of freeze_rule %d", i, FreezeRuleHold)
		}
	}
	for i, pause := range gs.GetPenaltyRules().GetMaterialPauses() {
		if len(pause.TaskId) != 0 {
			return fmt.Errorf("material_pauses[%d] has fields of freeze_rule %d", i, FreezeRuleHold)
		}
	}
	for i, meta := range gs.TaskAuditMetas {
		if meta.FreezeAuditRequired || meta.Watched {
			return fmt.Errorf("task_audit_metas[%d] has fields of freeze_rule %d", i, FreezeRuleHold)
		}
	}
	return nil
}

func validateFreezes(rows FreezeGenesisState) (map[string]struct{}, error) {
	frozen := make(map[string]struct{}, len(rows.Freezes))
	ids := make(map[uint64]struct{}, len(rows.Freezes))
	for i, row := range rows.Freezes {
		if err := addWorker(frozen, "freeze.freezes", i, row.Worker); err != nil {
			return nil, err
		}
		if _, duplicate := ids[row.FreezeId]; duplicate || row.FreezeId == 0 || row.FreezeId >= rows.NextFreezeId {
			return nil, fmt.Errorf("freeze.freezes[%d].freeze_id is a duplicate or not below the next one", i)
		}
		ids[row.FreezeId] = struct{}{}
		if row.Phase != FreezePhaseV1_FREEZE_PHASE_V1_HELD || row.ExpiredHeight != 0 || row.ReviewCaseId != 0 || len(row.NextCauses) != 0 ||
			row.NextCausesOverflowed || row.NextHadClearedCause || row.CarriedCursor != nil || row.CarriedReviewCaseId != 0 || row.CarriedExpiredHeight != 0 ||
			row.Cursor.Stage != SettlementSweepStageV1_SETTLEMENT_SWEEP_STAGE_V1_UNSPECIFIED ||
			row.SortedPaid != nil || row.SortedRefunded != nil || row.SortedReviewed != nil ||
			row.CarriedSortedPaid != nil || row.CarriedSortedRefunded != nil || row.CarriedSortedReviewed != nil {
			return nil, fmt.Errorf("freeze.freezes[%d] is in a phase that this version does not support", i)
		}
		if row.StartedHeight == 0 || !readingBy(row.Started, rows.Clock.Reading) || row.Terms.MinSeconds == 0 || row.Terms.MaxSeconds < row.Terms.MinSeconds {
			return nil, fmt.Errorf("freeze.freezes[%d] is malformed", i)
		}
		if len(row.Causes) > FreezeCausesMax || (len(row.Causes) == 0 && !row.HadClearedCause && !row.CausesOverflowed) {
			return nil, fmt.Errorf("freeze.freezes[%d] has no cause or too many", i)
		}
		sources := make(map[string]struct{}, len(row.Causes))
		for _, cause := range row.Causes {
			penalty := cause.Kind == FreezeCauseKindV1_FREEZE_CAUSE_KIND_V1_PENDING_PENALTY
			_, known := FreezeCauseKindV1_name[int32(cause.Kind)]
			if !known || cause.Kind == FreezeCauseKindV1_FREEZE_CAUSE_KIND_V1_UNSPECIFIED || penalty != (cause.EffectId != 0) ||
				penalty != (len(cause.TaskId) == 0) || (!penalty && len(cause.TaskId) != Hash32Len) ||
				(cause.AwaitsRecheck && cause.Kind != FreezeCauseKindV1_FREEZE_CAUSE_KIND_V1_MATERIAL) {
				return nil, fmt.Errorf("freeze.freezes[%d] has a malformed cause", i)
			}
			if err := addUnique(sources, fmt.Sprintf("%d/%d/%X", cause.Kind, cause.EffectId, cause.TaskId), "freeze.freezes[%d] lists a cause twice", i); err != nil {
				return nil, err
			}
		}
	}
	return frozen, nil
}

type batchFunds struct {
	due, late, recheck uint64
	held, open         uint32
}

// validateBatchFunds checks that the sums of every batch add up, and that the orders
// that are not at their end make up the sums they are in. An order keeps its member row
// until then.
func validateBatchFunds(gs GenesisState) error {
	type batchKey struct {
		worker string
		period uint64
	}
	settled := make(map[batchKey]bool, len(gs.WorkerBatches))
	for _, batch := range gs.WorkerBatches {
		settled[batchKey{batch.OperatorAddress, batch.Period}] = batch.Status == WorkerBatchStatusV1_WORKER_BATCH_STATUS_V1_SETTLED
	}
	funds := make(map[batchKey]batchFunds)
	for i, member := range gs.WorkerBatchTasks {
		net, err := shared.ParseAmount(member.WorkerNet)
		if err != nil {
			return fmt.Errorf("worker_batch_tasks[%d].worker_net: %w", i, err)
		}
		key := batchKey{member.OperatorAddress, member.Period}
		sum := funds[key]
		overflow := false
		switch member.PayStatus {
		case OrderPayStatusV1_ORDER_PAY_STATUS_V1_OPEN:
			if net != 0 {
				return fmt.Errorf("worker_batch_tasks[%d] is open and earned something", i)
			}
			if !member.Final {
				sum.open++
			}
		case OrderPayStatusV1_ORDER_PAY_STATUS_V1_BATCH_DUE:
			if !settled[key] {
				sum.due, overflow = shared.CheckedAddUint64(sum.due, net)
			}
		case OrderPayStatusV1_ORDER_PAY_STATUS_V1_LATE_DUE:
			sum.late, overflow = shared.CheckedAddUint64(sum.late, net)
		case OrderPayStatusV1_ORDER_PAY_STATUS_V1_RECHECK_HELD:
			sum.held++
			sum.recheck, overflow = shared.CheckedAddUint64(sum.recheck, net)
		case OrderPayStatusV1_ORDER_PAY_STATUS_V1_PAID, OrderPayStatusV1_ORDER_PAY_STATUS_V1_REFUNDED,
			OrderPayStatusV1_ORDER_PAY_STATUS_V1_FORFEITED:
		default:
			return fmt.Errorf("worker_batch_tasks[%d].pay_status is not supported", i)
		}
		if overflow {
			return fmt.Errorf("worker batch %s/%d overflows", key.worker, key.period)
		}
		if member.PayStatus != OrderPayStatusV1_ORDER_PAY_STATUS_V1_OPEN && !member.Final {
			return fmt.Errorf("worker_batch_tasks[%d] is settled and not final", i)
		}
		funds[key] = sum
	}
	for i, batch := range gs.WorkerBatches {
		// A batch can only have been forfeited before the chain had the rule.
		forfeited := batch.Status == WorkerBatchStatusV1_WORKER_BATCH_STATUS_V1_FORFEITED_CHEAT || batch.Status == WorkerBatchStatusV1_WORKER_BATCH_STATUS_V1_FORFEITED_TIMEOUT
		if batch.Created == nil || batch.ReviewHeldAmount != nil || batch.PendingCheatHoldCount != 0 || (len(batch.ForfeitingTaskId) != 0 && !forfeited) {
			return fmt.Errorf("worker_batches[%d] is not one of freeze_rule %d", i, FreezeRuleHold)
		}
		total, amounts := uint64(0), [8]uint64{}
		for j, amount := range []*shared.Amount{
			&batch.WorkerDue, batch.LateDueAmount, batch.RecheckHeldAmount, batch.RecheckRefundedAmount,
			batch.OtherRefundedAmount, batch.DirectPaidAmount, &batch.ForfeitedAmount, batch.MemberNetTotal,
		} {
			if amount == nil {
				continue
			}
			value, err := shared.ParseAmount(*amount)
			if err != nil {
				return fmt.Errorf("worker_batches[%d]: %w", i, err)
			}
			amounts[j] = value
			if j < 7 {
				var overflow bool
				if total, overflow = shared.CheckedAddUint64(total, value); overflow {
					return fmt.Errorf("worker_batches[%d] overflows", i)
				}
			}
		}
		if total != amounts[7] {
			return fmt.Errorf("worker_batches[%d] does not add up to member_net_total", i)
		}
		key := batchKey{batch.OperatorAddress, batch.Period}
		sum := funds[key]
		if settled[key] {
			sum.due = amounts[0]
		}
		if want := (batchFunds{due: amounts[0], late: amounts[1], recheck: amounts[2], held: batch.RecheckHeldCount, open: batch.OpenTaskCount}); sum != want {
			return fmt.Errorf("worker_batches[%d] disagrees with its orders", i)
		}
	}
	return nil
}

func readingBy(reading, now FreezeClockReadingV1) bool {
	return reading.RunMs <= now.RunMs && reading.OutageMs <= now.OutageMs
}

func addWorker(seen map[string]struct{}, field string, i int, worker string) error {
	if worker == "" {
		return fmt.Errorf("%s[%d] names no Worker", field, i)
	}
	return addUnique(seen, worker, "duplicate "+field+" of %s", worker)
}

func addTask(seen map[string]struct{}, field string, i int, task []byte) error {
	if len(task) != Hash32Len {
		return fmt.Errorf("%s[%d].task_id must be Hash32", field, i)
	}
	return addUnique(seen, string(task), "duplicate "+field+" of %s", fmt.Sprintf("%X", task))
}

func positiveAmount(amount shared.Amount) error {
	value, err := shared.ParseAmount(amount)
	if err == nil && value == 0 {
		err = fmt.Errorf("must be positive")
	}
	return err
}
