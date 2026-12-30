package types

import (
	"fmt"

	shared "github.com/TrueOpen/node/x/shared/types"
)

// ValidateV1Genesis checks the V1 protocol rows of a genesis on their own.
// Cross-row checks that need the stores are done at import.
func ValidateV1Genesis(gs GenesisState) error {
	if gs.SettlementPeriodBase != nil && len(gs.SettlementPeriodBase.Epochs) != 0 {
		var previous SettlementPeriodEpochV1
		for index, epoch := range gs.SettlementPeriodBase.Epochs {
			if epoch.PeriodBlocks == 0 || (index > 0 && (epoch.BaseHeight < previous.BaseHeight || epoch.BasePeriod <= previous.BasePeriod)) {
				return fmt.Errorf("settlement_period_base.epochs[%d] does not continue the schedule", index)
			}
			previous = epoch
		}
	}
	if clock := gs.OutagePauseClock; clock != nil {
		if len(clock.RecentPausedBitmap_300) != V1OutageBitmapWords {
			return fmt.Errorf("outage_pause_clock bitmap must have %d words", V1OutageBitmapWords)
		}
		if clock.ManualOutageActive != (clock.ManualOutageExpiresHeight != 0) {
			return fmt.Errorf("outage_pause_clock manual outage and its expiry disagree")
		}
	}
	if ledger := gs.AuditPoolLedger; ledger != nil {
		if _, err := shared.ParseAmount(ledger.BalanceTotal); err != nil {
			return fmt.Errorf("audit_pool_ledger.balance_total: %w", err)
		}
		arrears, err := shared.ParseAmount(ledger.ArrearsTotal)
		if err != nil {
			return fmt.Errorf("audit_pool_ledger.arrears_total: %w", err)
		}
		if ledger.HeadSeq == 0 || ledger.HeadSeq > ledger.NextSeq {
			return fmt.Errorf("audit_pool_ledger sequences are invalid")
		}
		sum := uint64(0)
		for index, row := range gs.VerifierArrears {
			due, err := validateArrearsRow(row, ledger.NextSeq)
			if err != nil || row.Seq < ledger.HeadSeq || (index > 0 && row.Seq <= gs.VerifierArrears[index-1].Seq) {
				return fmt.Errorf("verifier_arrears[%d] is out of sequence or malformed", index)
			}
			sum += due
		}
		if sum != arrears {
			return fmt.Errorf("verifier arrears rows sum to %d, the ledger records %d", sum, arrears)
		}
		quarantined := uint64(0)
		if ledger.QuarantinedTotal.AtomicUnits != "" {
			if quarantined, err = shared.ParseAmount(ledger.QuarantinedTotal); err != nil {
				return fmt.Errorf("audit_pool_ledger.quarantined_total: %w", err)
			}
		}
		queued := make(map[uint64]struct{}, len(gs.VerifierArrears))
		for _, row := range gs.VerifierArrears {
			queued[row.Seq] = struct{}{}
		}
		held := uint64(0)
		for index, row := range gs.QuarantinedVerifierArrears {
			due, err := validateArrearsRow(row, ledger.NextSeq)
			if err != nil || (index > 0 && row.Seq <= gs.QuarantinedVerifierArrears[index-1].Seq) {
				return fmt.Errorf("quarantined_verifier_arrears[%d] is out of sequence or malformed", index)
			}
			// A row is either queued or quarantined: a retry puts it back
			// under its own sequence.
			if _, both := queued[row.Seq]; both {
				return fmt.Errorf("quarantined_verifier_arrears[%d] is also queued", index)
			}
			if row.QuarantineCount == 0 || row.QuarantineRetryHeight == 0 {
				return fmt.Errorf("quarantined_verifier_arrears[%d] has no retry", index)
			}
			held += due
		}
		if held != quarantined {
			return fmt.Errorf("quarantined arrears rows sum to %d, the ledger records %d", held, quarantined)
		}
	} else if len(gs.VerifierArrears) != 0 || len(gs.QuarantinedVerifierArrears) != 0 {
		return fmt.Errorf("verifier_arrears require audit_pool_ledger")
	}
	seenTask := make(map[string]struct{}, len(gs.TaskAuditMetas))
	for index, meta := range gs.TaskAuditMetas {
		if len(meta.TaskId) != Hash32Len || meta.DispatchSeq == 0 || meta.DispatchSeq >= uint64(V1FenwickCapacity) || meta.Worker == "" {
			return fmt.Errorf("task_audit_metas[%d] is malformed", index)
		}
		if _, duplicate := seenTask[string(meta.TaskId)]; duplicate {
			return fmt.Errorf("task_audit_metas[%d] duplicates a task", index)
		}
		seenTask[string(meta.TaskId)] = struct{}{}
		if _, err := shared.ParseAmount(meta.ReceiptGrossAmount); err != nil {
			return fmt.Errorf("task_audit_metas[%d].receipt_gross_amount: %w", index, err)
		}
		if _, err := shared.ParseAmount(meta.FenwickRevenue); err != nil {
			return fmt.Errorf("task_audit_metas[%d].fenwick_revenue: %w", index, err)
		}
		if meta.DrawHeight != 0 && len(meta.DrawSeed) != Hash32Len {
			return fmt.Errorf("task_audit_metas[%d] is drawn without a seed", index)
		}
		if meta.SettlementHeldForBilling && (meta.HoldExpireHeight == 0 || meta.Conclusion != AuditConclusionV1_AUDIT_CONCLUSION_V1_UNVERIFIED_TIMEOUT) {
			return fmt.Errorf("task_audit_metas[%d] holds a settlement without an expiry", index)
		}
		if (meta.UnavailableReason != V1MaterialUnavailableReasonV1_V1_MATERIAL_UNAVAILABLE_REASON_V1_UNSPECIFIED) !=
			(meta.Conclusion == AuditConclusionV1_AUDIT_CONCLUSION_V1_MATERIAL_UNAVAILABLE) {
			return fmt.Errorf("task_audit_metas[%d].unavailable_reason belongs to a MATERIAL_UNAVAILABLE conclusion", index)
		}
		if meta.AuditRateBps > BasisPointsMaximum {
			return fmt.Errorf("task_audit_metas[%d].audit_rate_bps exceeds %d", index, BasisPointsMaximum)
		}
		if !v1QuarantineMatchesMeta(meta) {
			return fmt.Errorf("task_audit_metas[%d].quarantined_queue does not match where the task stands", index)
		}
		if meta.GatewayShareRule > UnsubmittedGatewayShareSecurityFund {
			return fmt.Errorf("task_audit_metas[%d].gateway_share_rule %d is not registered", index, meta.GatewayShareRule)
		}
		if err := validateV1GenesisMetaBilling(meta); err != nil {
			return fmt.Errorf("task_audit_metas[%d]: %w", index, err)
		}
		if !v1ConfirmationMatchesMeta(meta) {
			return fmt.Errorf("task_audit_metas[%d].receipt_confirmation does not match where the task stands", index)
		}
	}
	seenGateway := make(map[string]struct{}, len(gs.GatewayReceiptCounts))
	for index, row := range gs.GatewayReceiptCounts {
		key := fmt.Sprintf("%s/%d", row.BuilderAddress, row.Period)
		if _, duplicate := seenGateway[key]; duplicate || row.BuilderAddress == "" {
			return fmt.Errorf("gateway_receipt_counts[%d] is malformed or a duplicate", index)
		}
		seenGateway[key] = struct{}{}
		left := row.WorkerSubmitted
		for _, ended := range []uint64{row.Confirmed, row.NotReceived, row.Lapsed} {
			if ended > left {
				return fmt.Errorf("gateway_receipt_counts[%d] ends more waits than it started", index)
			}
			left -= ended
		}
		if row.WorkerSubmitted > row.Receipts {
			return fmt.Errorf("gateway_receipt_counts[%d] has more waits than receipts", index)
		}
	}
	for index, state := range gs.DrawHeightStates {
		ready := state.Status == DrawSeedStatusV1_DRAW_SEED_STATUS_V1_READY
		if state.AnchorHeight == 0 || (!ready && state.Status != DrawSeedStatusV1_DRAW_SEED_STATUS_V1_COLLECTING) ||
			(ready && len(state.HeightSeed) != Hash32Len) || (index > 0 && state.AnchorHeight <= gs.DrawHeightStates[index-1].AnchorHeight) {
			return fmt.Errorf("draw_height_states[%d] is malformed or out of order", index)
		}
	}
	for index, node := range gs.WorkerPeriodFenwicks {
		if node.TreeIndex == 0 || node.TreeIndex >= V1FenwickCapacity || node.Worker == "" {
			return fmt.Errorf("worker_period_fenwicks[%d] is malformed", index)
		}
	}
	for index, row := range gs.WorkerPeriodFloors {
		if _, err := shared.ParseAmount(row.FloorAmount); err != nil || row.Worker == "" {
			return fmt.Errorf("worker_period_floors[%d] is malformed", index)
		}
	}
	return nil
}

// v1QuarantineMatchesMeta reports whether a task's quarantine names a task
// queue the task still stands in, so that a retry has a row to put back.
func v1QuarantineMatchesMeta(meta TaskAuditMetaState) bool {
	if meta.QuarantinedQueue == V1QueueKindV1_V1_QUEUE_KIND_V1_UNSPECIFIED {
		return meta.QuarantineRetryHeight == 0
	}
	if meta.QuarantineCount == 0 || meta.FirstQuarantinedHeight == 0 || meta.QuarantineRetryHeight <= meta.FirstQuarantinedHeight ||
		meta.ForceClosedHeight != 0 {
		return false
	}
	switch meta.QuarantinedQueue {
	case V1QueueKindV1_V1_QUEUE_KIND_V1_DRAW:
		return meta.ReceiptHeight != 0 && meta.AnchorHeight != 0 && meta.DrawHeight == 0
	case V1QueueKindV1_V1_QUEUE_KIND_V1_BILLING_HOLD:
		return meta.SettlementHeldForBilling && meta.HoldExpireHeight != 0
	case V1QueueKindV1_V1_QUEUE_KIND_V1_SLOW_RECEIPT:
		return meta.BillingStatus == BillingCheckStatusV1_BILLING_CHECK_STATUS_V1_UNCHECKED_SLOW && meta.SlowDueHeight != 0
	default:
		// The arrears queue holds rows, not tasks.
		return false
	}
}

// v1ConfirmationMatchesMeta reports whether a task stands where the wait of its
// receipt puts it: a wait is queued and undrawn, a confirmed one is checked, and
// a refunded one ended RECEIPT_UNCONFIRMED without a draw.
func v1ConfirmationMatchesMeta(meta TaskAuditMetaState) bool {
	refunded := meta.Conclusion == AuditConclusionV1_AUDIT_CONCLUSION_V1_RECEIPT_UNCONFIRMED
	undrawn := meta.ReceiptHeight != 0 && meta.AnchorHeight == 0 && meta.DrawHeight == 0 && !meta.HasBuilderAttestation
	switch meta.ReceiptConfirmation {
	case ReceiptConfirmationV1_RECEIPT_CONFIRMATION_V1_UNSPECIFIED:
		return !refunded && !meta.OutputConfirmedByGateway
	case ReceiptConfirmationV1_RECEIPT_CONFIRMATION_V1_PENDING:
		return undrawn && meta.Conclusion == AuditConclusionV1_AUDIT_CONCLUSION_V1_UNSPECIFIED && meta.ForceClosedHeight == 0 &&
			meta.BillingStatus == BillingCheckStatusV1_BILLING_CHECK_STATUS_V1_UNCHECKED_SLOW && meta.SlowDueHeight != 0
	case ReceiptConfirmationV1_RECEIPT_CONFIRMATION_V1_CONFIRMED:
		return !refunded && meta.HasBuilderAttestation
	case ReceiptConfirmationV1_RECEIPT_CONFIRMATION_V1_NOT_RECEIVED:
		return undrawn && refunded && meta.SlowDueHeight == 0 && !meta.OutputConfirmedByGateway
	case ReceiptConfirmationV1_RECEIPT_CONFIRMATION_V1_LAPSED:
		// Closed in quarantine it was refunded without a conclusion.
		return undrawn && meta.SlowDueHeight == 0 && refunded == (meta.ForceClosedHeight == 0)
	default:
		return false
	}
}

func validateArrearsRow(row VerifierArrearsState, nextSeq uint64) (uint64, error) {
	net, err := shared.ParseAmount(row.NetDue)
	if err != nil {
		return 0, err
	}
	maint, err := shared.ParseAmount(row.MaintDue)
	if err != nil {
		return 0, err
	}
	if row.Seq == 0 || row.Seq >= nextSeq || len(row.TaskId) != Hash32Len || len(row.SessionId) != Hash32Len {
		return 0, fmt.Errorf("arrears row is malformed")
	}
	switch row.Kind {
	case ArrearsKindV1_ARREARS_KIND_V1_UNSPECIFIED:
		if row.RefundTarget != nil {
			return 0, fmt.Errorf("a verification fee owed to a Verifier has no refund target")
		}
	case ArrearsKindV1_ARREARS_KIND_V1_USER_REFUND:
		if row.Verifier != "" || row.Beneficiary != "" || maint != 0 || net == 0 {
			return 0, fmt.Errorf("a refund owed to a user names a Verifier or no amount")
		}
		if err := validateArrearsRefundTarget(row.RefundTarget); err != nil {
			return 0, err
		}
	default:
		return 0, fmt.Errorf("arrears kind %d is not registered", row.Kind)
	}
	return net + maint, nil
}

func validateArrearsRefundTarget(target *SessionRefundTargetV1) error {
	if target != nil {
		switch target.Kind {
		case SessionRefundKindV1_SESSION_REFUND_KIND_V1_ACCOUNT:
			if target.GetAccountAddress() != "" {
				return nil
			}
		case SessionRefundKindV1_SESSION_REFUND_KIND_V1_SHIELD_NOTE:
			if len(target.GetNoteCommitment()) == Hash32Len {
				return nil
			}
		}
	}
	return fmt.Errorf("a refund owed to a user has no usable refund target")
}

func validateV1GenesisMetaBilling(meta TaskAuditMetaState) error {
	if !meta.HasBuilderAttestation {
		if meta.BillingAnomalyClass != BillingAnomalyClassV1_BILLING_ANOMALY_CLASS_V1_UNSPECIFIED ||
			len(meta.AttestedBillingDigest) != 0 {
			return fmt.Errorf("unattested task carries C6 billing anomaly metadata")
		}
		return nil
	}
	switch meta.BillingStatus {
	case BillingCheckStatusV1_BILLING_CHECK_STATUS_V1_VERIFIED:
		if meta.BillingAnomalyClass != BillingAnomalyClassV1_BILLING_ANOMALY_CLASS_V1_UNSPECIFIED ||
			len(meta.AttestedBillingDigest) != 0 {
			return fmt.Errorf("verified task carries non-empty billing anomaly metadata")
		}
	case BillingCheckStatusV1_BILLING_CHECK_STATUS_V1_PENDING:
		switch meta.BillingAnomalyClass {
		case BillingAnomalyClassV1_BILLING_ANOMALY_CLASS_V1_UNSPECIFIED:
			// A VERIFIED check that arrived after the slow-channel window had
			// expired: the task stays billing-pending (its 100% audit stands)
			// and only the Task Builder's figure is recorded, so it carries no
			// digest (C6 design section 4; ruling 5 of audit round 2).
			if len(meta.AttestedBillingDigest) != 0 {
				return fmt.Errorf("late-checked pending task must not store attested_billing_digest")
			}
		case BillingAnomalyClassV1_BILLING_ANOMALY_CLASS_V1_RULE_UNCOVERED:
			if len(meta.AttestedBillingDigest) != 0 {
				return fmt.Errorf("RULE_UNCOVERED task must not store attested_billing_digest (N-11)")
			}
		case BillingAnomalyClassV1_BILLING_ANOMALY_CLASS_V1_SUSPECTED_MISMATCH:
			if len(meta.AttestedBillingDigest) != Hash32Len || isZeroHash32Bytes(meta.AttestedBillingDigest) {
				return fmt.Errorf("SUSPECTED_MISMATCH task requires a non-zero 32-byte attested_billing_digest")
			}
		default:
			return fmt.Errorf("attested pending task has unknown billing_anomaly_class %s", meta.BillingAnomalyClass)
		}
	default:
		return fmt.Errorf("attested task has invalid billing_status %s", meta.BillingStatus)
	}
	return nil
}
