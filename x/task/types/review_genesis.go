package types

import (
	"fmt"

	shared "github.com/TrueOpen/node/x/shared/types"
)

// validateReviews checks the review cases against their orders.
func validateReviews(rows FreezeGenesisState) error {
	totals := make(map[uint64]*reviewTotals, len(rows.ReviewCases))
	for i, row := range rows.ReviewCases {
		if row.CaseId == 0 || row.CaseId >= rows.NextCaseId || totals[row.CaseId] != nil {
			return fmt.Errorf("freeze.review_cases[%d].case_id is a duplicate or not below the next one", i)
		}
		totals[row.CaseId] = &reviewTotals{}
		if err := validateReviewCase(row, rows); err != nil {
			return fmt.Errorf("freeze.review_cases[%d]: %w", i, err)
		}
	}
	tasks := make(map[string]struct{}, len(rows.ReviewOrders))
	for i, row := range rows.ReviewOrders {
		if err := addTask(tasks, "freeze.review_orders", i, row.TaskId); err != nil {
			return err
		}
		sum := totals[row.CaseId]
		if sum == nil {
			return fmt.Errorf("freeze.review_orders[%d] is in no case", i)
		}
		if err := sum.add(row); err != nil {
			return fmt.Errorf("freeze.review_orders[%d]: %w", i, err)
		}
	}
	for i, row := range rows.ReviewCases {
		if err := totals[row.CaseId].check(row); err != nil {
			return fmt.Errorf("freeze.review_cases[%d]: %w", i, err)
		}
	}
	return nil
}

func validateReviewCase(row SettlementReviewCaseState, rows FreezeGenesisState) error {
	conviction := row.Kind == SettlementReviewKindV1_SETTLEMENT_REVIEW_KIND_V1_CONVICTION
	if row.Worker == "" || row.OpenedHeight == 0 || row.FreezeId >= max(rows.NextFreezeId, 1) || conviction != (row.FreezeId == 0) {
		return fmt.Errorf("it is malformed")
	}
	if conviction {
		_, known := ConvictionReviewDecisionV1_name[int32(row.Conviction)]
		if !known || row.PenaltyEffectId != 0 || len(row.IncidentIds) == 0 || !ascendingIDs(row.IncidentIds) || len(row.ModelId) != Hash32Len ||
			row.RestDecision != 0 || row.Status == SettlementReviewStatusV1_SETTLEMENT_REVIEW_STATUS_V1_BUILDING {
			return fmt.Errorf("it is a malformed conviction case")
		}
	} else if row.Kind != SettlementReviewKindV1_SETTLEMENT_REVIEW_KIND_V1_SETTLEMENT || row.Conviction != 0 || len(row.IncidentIds) != 0 || len(row.ModelId) != 0 {
		return fmt.Errorf("it is of no kind, or has fields of another one")
	}
	building := row.Status == SettlementReviewStatusV1_SETTLEMENT_REVIEW_STATUS_V1_BUILDING
	switch row.Status {
	case SettlementReviewStatusV1_SETTLEMENT_REVIEW_STATUS_V1_BUILDING, SettlementReviewStatusV1_SETTLEMENT_REVIEW_STATUS_V1_OPEN,
		SettlementReviewStatusV1_SETTLEMENT_REVIEW_STATUS_V1_EXECUTING, SettlementReviewStatusV1_SETTLEMENT_REVIEW_STATUS_V1_CLOSED:
	default:
		return fmt.Errorf("it has no status")
	}
	if building != (row.Started == nil) || building != (row.ReviewSeconds == 0) || (row.Started != nil && !readingBy(*row.Started, rows.Clock.Reading)) ||
		int(row.WarningsSent) > len(row.WarningSeconds)+1 || (building && (row.WarningsSent != 0 || len(row.WarningSeconds) != 0)) {
		return fmt.Errorf("its time does not go with its status")
	}
	last := uint64(0)
	for _, at := range row.WarningSeconds {
		if at <= last || at >= row.ReviewSeconds {
			return fmt.Errorf("its warnings are not in order")
		}
		last = at
	}
	rest := row.RestDecision != SettlementReviewDecisionV1_SETTLEMENT_REVIEW_DECISION_V1_UNSPECIFIED
	sweeps := row.Cursor.Stage == SettlementSweepStageV1_SETTLEMENT_SWEEP_STAGE_V1_CASE_ORDERS
	bySource := row.RestSource == SettlementReviewSourceV1_SETTLEMENT_REVIEW_SOURCE_V1_REVIEWER ||
		(row.RestSource == SettlementReviewSourceV1_SETTLEMENT_REVIEW_SOURCE_V1_EXPIRED &&
			row.RestDecision == SettlementReviewDecisionV1_SETTLEMENT_REVIEW_DECISION_V1_PAY && int(row.WarningsSent) == len(row.WarningSeconds)+1) ||
		(row.RestSource == SettlementReviewSourceV1_SETTLEMENT_REVIEW_SOURCE_V1_PENALTY &&
			row.RestDecision == SettlementReviewDecisionV1_SETTLEMENT_REVIEW_DECISION_V1_FORFEIT && row.PenaltyEffectId != 0)
	if _, known := SettlementReviewDecisionV1_name[int32(row.RestDecision)]; !known || rest != bySource || rest != (row.RestDecidedHeight != 0) || rest != sweeps ||
		(!rest && (row.Cursor.Stage != 0 || row.RestSource != 0)) || (len(row.Cursor.TaskId) != 0 && len(row.Cursor.TaskId) != Hash32Len) ||
		row.Cursor.Period != 0 || (rest && row.Cursor.CaseId != row.CaseId) || (rest && building) {
		return fmt.Errorf("the decision on its rest is malformed")
	}
	return nil
}

type reviewTotals struct {
	reserved, settled, unproven orderTotal
	audits, unexecuted, orders  uint64
	penalized                   bool
}

// orderTotal is OrderTotalV1 as numbers.
type orderTotal struct{ orders, amount uint64 }

func (t *orderTotal) add(amount uint64) error {
	sum, overflow := shared.CheckedAddUint64(t.amount, amount)
	if overflow {
		return fmt.Errorf("a total overflows")
	}
	t.orders, t.amount = t.orders+1, sum
	return nil
}

func (t *reviewTotals) add(row SettlementReviewOrderState) error {
	amount, err := shared.ParseAmount(row.Amount)
	if err != nil {
		return err
	}
	t.orders++
	decided := row.Decision != SettlementReviewDecisionV1_SETTLEMENT_REVIEW_DECISION_V1_UNSPECIFIED
	_, decision := SettlementReviewDecisionV1_name[int32(row.Decision)]
	_, source := SettlementReviewSourceV1_name[int32(row.Source)]
	_, reason := SettlementReviewReasonV1_name[int32(row.Reason)]
	if !decision || !source || !reason || row.Reason == 0 || decided != (row.Source != 0) || decided != (row.DecidedHeight != 0) ||
		(row.Executed && !decided) || (row.Settled && row.BillingUnproven) {
		return fmt.Errorf("it is malformed")
	}
	t.penalized = t.penalized || row.Source == SettlementReviewSourceV1_SETTLEMENT_REVIEW_SOURCE_V1_PENALTY
	if decided {
		if !row.Executed {
			t.unexecuted++
		}
		return nil
	}
	if row.Reason == SettlementReviewReasonV1_SETTLEMENT_REVIEW_REASON_V1_AUDIT_OPEN {
		t.audits++
	}
	if row.Settled {
		return t.settled.add(amount)
	}
	if row.BillingUnproven {
		if err := t.unproven.add(amount); err != nil {
			return err
		}
	}
	return t.reserved.add(amount)
}

func (t *reviewTotals) check(row SettlementReviewCaseState) error {
	for _, total := range []struct {
		has  OrderTotalV1
		want orderTotal
	}{{row.OpenReserved, t.reserved}, {row.OpenSettled, t.settled}, {row.OpenUnproven, t.unproven}} {
		amount, err := shared.ParseAmount(total.has.Amount)
		if err != nil {
			return err
		}
		if total.has.Orders != total.want.orders || amount != total.want.amount {
			return fmt.Errorf("its totals disagree with its orders")
		}
	}
	if row.OpenAudits != t.audits || row.UnexecutedOrders != t.unexecuted ||
		(t.orders == 0) != (row.Kind == SettlementReviewKindV1_SETTLEMENT_REVIEW_KIND_V1_CONVICTION) {
		return fmt.Errorf("its totals disagree with its orders")
	}
	if t.penalized && row.PenaltyEffectId == 0 {
		return fmt.Errorf("a penalty decided about its orders and has not taken it over")
	}
	undecided, rest := t.reserved.orders+t.settled.orders != 0, row.RestDecision != 0
	want := SettlementReviewStatusV1_SETTLEMENT_REVIEW_STATUS_V1_CLOSED
	switch {
	case row.Status == SettlementReviewStatusV1_SETTLEMENT_REVIEW_STATUS_V1_BUILDING:
		return nil
	case rest, !undecided && t.unexecuted != 0:
		want = SettlementReviewStatusV1_SETTLEMENT_REVIEW_STATUS_V1_EXECUTING
	case undecided, t.orders == 0 && row.Conviction == 0:
		want = SettlementReviewStatusV1_SETTLEMENT_REVIEW_STATUS_V1_OPEN
	}
	if row.Status != want || (want == SettlementReviewStatusV1_SETTLEMENT_REVIEW_STATUS_V1_CLOSED) != (row.ClosedHeight != 0) {
		return fmt.Errorf("its status disagrees with its orders")
	}
	return nil
}
