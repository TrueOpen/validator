package types

import (
	"bytes"
	"encoding/hex"
	"fmt"

	shared "github.com/TrueOpen/node/x/shared/types"
)

// validateFeeRule5Genesis checks the fee rule 5 rows against the task budgets:
// every fee rule 5 task has one dispatch basis, and no other task has any.
func validateFeeRule5Genesis(gs GenesisState) error {
	budgets := map[string]uint64{}
	for _, budget := range gs.TaskBudgets {
		budgets[hex.EncodeToString(budget.TaskId)] = budget.FeeRuleVersion
	}
	rows := FeeRule5GenesisState{}
	if gs.FeeRule_5 != nil {
		rows = *gs.FeeRule_5
	}
	if rows.UnbookedValidatorCash.AtomicUnits != "" {
		if _, err := shared.ParseAmount(rows.UnbookedValidatorCash); err != nil {
			return fmt.Errorf("fee rule 5 unbooked_validator_cash: %w", err)
		}
	}
	bases := map[string]struct{}{}
	for _, row := range rows.DispatchBases {
		tid, err := requireHash32("dispatch basis task_id", row.TaskId)
		if err != nil {
			return err
		}
		if err := addUnique(bases, tid, "duplicate dispatch basis for %s", tid); err != nil {
			return err
		}
		if budgets[tid] != TaskFeeRuleVersionV5 {
			return fmt.Errorf("dispatch basis %s has no fee rule %d task", tid, TaskFeeRuleVersionV5)
		}
		if err := ValidateDispatchBasis(row); err != nil {
			return fmt.Errorf("dispatch basis %s: %w", tid, err)
		}
	}
	// An anchor stays until its renewals are gone: their limit is counted in its group.
	for _, row := range rows.DispatchBases {
		if row.Kind != DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_RENEWAL {
			continue
		}
		if _, ok := bases[hex.EncodeToString(row.AnchorTaskIdOrZero32)]; !ok {
			return fmt.Errorf("the anchor of renewal %x has no dispatch basis", row.TaskId)
		}
	}
	for _, budget := range gs.TaskBudgets {
		if budget.FeeRuleVersion != TaskFeeRuleVersionV5 {
			continue
		}
		tid := hex.EncodeToString(budget.TaskId)
		if _, ok := bases[tid]; !ok {
			return fmt.Errorf("fee rule %d task %s has no dispatch basis", TaskFeeRuleVersionV5, tid)
		}
	}
	unreported := map[string]struct{}{}
	for _, row := range rows.UnreportedOrders {
		tid, err := requireHash32("unreported order task_id", row.TaskId)
		if err != nil {
			return err
		}
		if err := addUnique(unreported, tid, "duplicate unreported order %s", tid); err != nil {
			return err
		}
		if _, ok := bases[tid]; !ok {
			return fmt.Errorf("unreported order %s has no dispatch basis", tid)
		}
		if _, err := shared.ParseAmount(row.ComputeAmount); err != nil {
			return fmt.Errorf("unreported order %s compute_amount: %w", tid, err)
		}
		if row.FirstFailedTime == 0 {
			return fmt.Errorf("unreported order %s has no first_failed_time", tid)
		}
		for _, fee := range row.CheckerFees {
			if _, err := CanonicalOperatorAddressBytes("unreported order checker_address", fee.CheckerAddress); err != nil {
				return err
			}
			if _, err := shared.ParseAmount(fee.Amount); err != nil {
				return fmt.Errorf("unreported order %s checker fee: %w", tid, err)
			}
		}
	}
	groups := map[string]struct{}{}
	for _, row := range rows.RenewalGroups {
		anchor, err := requireHash32("renewal group anchor_task_id", row.AnchorTaskId)
		if err != nil {
			return err
		}
		if err := addUnique(groups, anchor, "duplicate renewal group %s", anchor); err != nil {
			return err
		}
		if _, ok := bases[anchor]; !ok {
			return fmt.Errorf("renewal group %s has no anchor task", anchor)
		}
		for _, field := range []struct {
			name  string
			value []byte
		}{{"model_id", row.ModelId}, {"session_id", row.SessionId}} {
			if _, err := requireHash32("renewal group "+field.name, field.value); err != nil {
				return err
			}
		}
		for _, field := range []struct{ name, value string }{{"worker_address", row.WorkerAddress}, {"payer_address", row.PayerAddress}} {
			if _, err := CanonicalOperatorAddressBytes("renewal group "+field.name, field.value); err != nil {
				return err
			}
		}
		if _, err := shared.ParseAmount(row.Used); err != nil {
			return fmt.Errorf("renewal group %s used: %w", anchor, err)
		}
	}
	paid := map[string]struct{}{}
	for _, row := range rows.ImmediatePaid {
		if _, err := CanonicalOperatorAddressBytes("immediate paid worker_address", row.WorkerAddress); err != nil {
			return err
		}
		key := fmt.Sprintf("%s/%d", row.WorkerAddress, row.Period)
		if err := addUnique(paid, key, "duplicate immediate paid row %s", key); err != nil {
			return err
		}
		v, err := parseNamedAmounts(namedAmount{"amount", row.Amount}, namedAmount{"clawed_back", row.ClawedBack})
		if err != nil {
			return fmt.Errorf("immediate paid %s: %w", key, err)
		}
		if v["clawed_back"] > v["amount"] {
			return fmt.Errorf("immediate paid %s clawed_back exceeds amount", key)
		}
	}
	return validateFeeRule5Settlements(gs)
}

// ValidateDispatchBasis checks one basis row on its own.
func ValidateDispatchBasis(row TaskDispatchBasisState) error {
	if len(row.TaskId) != Hash32Len || len(row.AnchorTaskIdOrZero32) != Hash32Len {
		return fmt.Errorf("task_id and anchor_task_id_or_zero32 must be %d bytes", Hash32Len)
	}
	anchored := !bytes.Equal(row.AnchorTaskIdOrZero32, make([]byte, Hash32Len))
	switch row.Kind {
	case DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_RENEWAL:
		if !anchored || bytes.Equal(row.AnchorTaskIdOrZero32, row.TaskId) {
			return fmt.Errorf("a renewal names another task as its anchor")
		}
		return nil
	case DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_DRAWN, DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_COMMERCIAL:
		if anchored || row.RenewalOverLimit {
			return fmt.Errorf("only a renewal has an anchor or a limit")
		}
		return nil
	default:
		return fmt.Errorf("dispatch basis kind %d is unknown", row.Kind)
	}
}

// validateFeeRule5Settlements checks each fee rule 5 settlement against the
// budget it settled and against its Verifier payouts.
func validateFeeRule5Settlements(gs GenesisState) error {
	budgets := make(map[string]TaskBudgetState, len(gs.TaskBudgets))
	for _, budget := range gs.TaskBudgets {
		budgets[hex.EncodeToString(budget.TaskId)] = budget
	}
	compacting := make(map[string]struct{}, len(gs.TaskCleanupCursors))
	for _, cursor := range gs.TaskCleanupCursors {
		compacting[hex.EncodeToString(cursor.TaskId)] = struct{}{}
	}
	payouts := map[string]uint64{}
	for _, payout := range gs.VerifierPayouts {
		tid := hex.EncodeToString(payout.TaskId)
		gross, err := shared.ParseAmount(payout.Gross)
		if err != nil {
			return fmt.Errorf("verifier payout %s gross: %w", tid, err)
		}
		sum, overflow := shared.CheckedAddUint64(payouts[tid], gross)
		if overflow {
			return fmt.Errorf("verifier payout %s gross overflows", tid)
		}
		payouts[tid] = sum
	}
	toFund := make(map[string]bool, len(gs.TaskAuditMetas))
	for _, meta := range gs.TaskAuditMetas {
		toFund[hex.EncodeToString(meta.TaskId)] = meta.GatewayShareRule == UnsubmittedGatewayShareSecurityFund
	}
	for _, s := range gs.TaskSettlements {
		if s.FeeRuleVersion != TaskFeeRuleVersionV5 {
			continue
		}
		tid := hex.EncodeToString(s.TaskId)
		if rule, ok := toFund[tid]; ok && rule != s.GatewayFeeToSecurityFund {
			return fmt.Errorf("task settlement %s sends its gateway fee elsewhere than its audit record says", tid)
		}
		v, err := parseNamedAmounts(namedAmount{"compute_amount", s.ComputeAmount}, namedAmount{"in_quota_amount", s.InQuotaAmount},
			namedAmount{"worker_net", s.WorkerNet}, namedAmount{"verify_pool_amount", s.VerifyPoolAmount})
		if err != nil {
			return fmt.Errorf("task settlement %s: %w", tid, err)
		}
		if budget, ok := budgets[tid]; ok {
			settled := FeeRuleV5Rates{
				InQuotaBps: s.FeeInQuotaBps, OverQuotaBps: s.FeeOverQuotaBps,
				GatewayBps: s.GatewayFeeBps, ValidatorBps: s.ValidatorFeeBps, VerifyShareBps: s.VerifyShareBps,
			}
			if settled != BudgetFeeRule5Rates(budget) || s.GatewayFeePayee != budget.RoutingFeePayee || s.ChannelAddress != budget.ChannelAddress {
				return fmt.Errorf("task settlement %s rates, gateway or channel differ from the budget snapshot", tid)
			}
			reserved, err := shared.ParseAmount(budget.QuotaReserved)
			if err != nil || v["in_quota_amount"] > reserved {
				return fmt.Errorf("task settlement %s in_quota_amount exceeds the quota reserved for it", tid)
			}
		}
		if _, ok := compacting[tid]; ok {
			continue
		}
		waived, err := amountOrUnset(s.WaivedVerifyShare)
		if err != nil {
			return fmt.Errorf("task settlement %s waived_verify_share: %w", tid, err)
		}
		sum, overflow := shared.CheckedSumUint64(v["worker_net"], v["verify_pool_amount"], waived, payouts[tid])
		if overflow || sum != v["compute_amount"] {
			return fmt.Errorf("task settlement %s parts do not add up to compute_amount", tid)
		}
	}
	return nil
}
