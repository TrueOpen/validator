package types

import (
	"fmt"

	shared "github.com/TrueOpen/node/x/shared/types"
)

// ValidatorCashPoolModuleName is the module account of the validators' part of
// the protocol fee. x/emission owns the account and the ledger of it.
const ValidatorCashPoolModuleName = "validator_cash_pool"

// Fee rule 5 parameter values the upgrade that starts it writes. They are not
// defaults: DefaultTaskParams stays on fee rule 3.
const (
	RecommendedGatewayFeeBps        = uint32(25)
	RecommendedValidatorFeeBps      = uint32(25)
	RecommendedRenewalWindowSeconds = uint64(1_800)
	// RecommendedRenewalMaxAmount is 3,000 TO1.
	RecommendedRenewalMaxAmount     = uint64(3_000_000_000)
	RecommendedImmediateExposureBps = uint32(2_856)
)

// Fee rule 5 takes the emission of an order back only while its dispatch can be
// challenged. The recommended windows are the most the protocol allows and what
// testnet runs: 2 hours to challenge and 30 minutes to answer at a block a second.
// The first is as long as the verdict window of the anchor audit, the second as its
// opening window. They count blocks, so a chain that stands still uses up neither;
// what they have to cover is a node or a gateway that is behind or restarting. Below
// the minimum fee rule 5 is refused.
const (
	RecommendedDispatchChallengeWindowBlocks   = uint64(7_200)
	RecommendedDispatchChallengeResponseBlocks = uint64(1_800)
	MinFeeRule5DispatchChallengeWindowBlocks   = RecommendedDispatchChallengeWindowBlocks / 2
	MinFeeRule5DispatchChallengeResponseBlocks = RecommendedDispatchChallengeResponseBlocks / 2
)

// ValidateFeeRule5Windows checks the dispatch challenge windows of a body that puts
// fee rule 5 in force. Validate does not call it: a body with shorter windows is
// valid, it only must not run.
func ValidateFeeRule5Windows(p DispatchParamsV1) error {
	if p.DispatchChallengeWindowBlocks < MinFeeRule5DispatchChallengeWindowBlocks {
		return fmt.Errorf("dispatch.dispatch_challenge_window_blocks must be at least %d under fee rule %d", MinFeeRule5DispatchChallengeWindowBlocks, TaskFeeRuleVersionV5)
	}
	if p.DispatchChallengeResponseBlocks < MinFeeRule5DispatchChallengeResponseBlocks {
		return fmt.Errorf("dispatch.dispatch_challenge_response_blocks must be at least %d under fee rule %d", MinFeeRule5DispatchChallengeResponseBlocks, TaskFeeRuleVersionV5)
	}
	return nil
}

// WithFeeRuleV5 returns the body the fee rule 5 migration puts in force. The
// rates of fee rule 3 are zero under fee rule 5, and settlement at finality
// stays off until governance turns it on.
func (p TaskParamsV1) WithFeeRuleV5() TaskParamsV1 {
	p.Fee.FeeRuleVersion = TaskFeeRuleVersionV5
	p.Fee.MaintenanceRateBps, p.Fee.RoutingFeeBps, p.Fee.ModelRevenueBps = 0, 0, 0
	p.Fee.GatewayFeeBps, p.Fee.ValidatorFeeBps = RecommendedGatewayFeeBps, RecommendedValidatorFeeBps
	p.Fee.RenewalWindowSeconds = RecommendedRenewalWindowSeconds
	p.Fee.RenewalMaxAmount = shared.NewAmount(RecommendedRenewalMaxAmount)
	p.Fee.ImmediateSettlementEnabled = false
	p.Fee.ImmediateExposureBps = RecommendedImmediateExposureBps
	return p
}

func validateFeeRule5Params(p TaskFeeParamsV1) error {
	if p.MaintenanceRateBps != 0 || p.RoutingFeeBps != 0 || p.ModelRevenueBps != 0 {
		return fmt.Errorf("fee rule %d requires zero maintenance_rate_bps, routing_fee_bps and model_revenue_bps", TaskFeeRuleVersionV5)
	}
	if p.GatewayFeeBps > BasisPointsMaximum || p.ValidatorFeeBps > BasisPointsMaximum ||
		p.GatewayFeeBps+p.ValidatorFeeBps > BasisPointsMaximum {
		return fmt.Errorf("fee.gateway_fee_bps plus fee.validator_fee_bps must be <= %d", BasisPointsMaximum)
	}
	if p.ImmediateExposureBps > BasisPointsMaximum {
		return fmt.Errorf("fee.immediate_exposure_bps must be <= %d", BasisPointsMaximum)
	}
	renewalMax, err := shared.ParseAmount(p.RenewalMaxAmount)
	if err != nil {
		return fmt.Errorf("fee.renewal_max_amount: %w", err)
	}
	if renewalMax == 0 || p.RenewalWindowSeconds == 0 {
		return fmt.Errorf("fee.renewal_max_amount and fee.renewal_window_seconds must be positive")
	}
	return nil
}

// ValidateFeeRule5NodeRates checks the gateway and validator rates against the
// two total rates, which x/stakebook keeps. The node rates must stay below the
// lower total rate, not only at it: the in-quota and over-quota fees are floored
// separately, and at equal rates that rounding would cut the node parts of many
// orders by one unit.
func ValidateFeeRule5NodeRates(gatewayBps, validatorBps, inQuotaBps, overQuotaBps uint32) error {
	rates := FeeRuleV5Rates{InQuotaBps: inQuotaBps, OverQuotaBps: overQuotaBps, GatewayBps: gatewayBps, ValidatorBps: validatorBps}
	if err := rates.Validate(); err != nil {
		return err
	}
	if node := gatewayBps + validatorBps; node != 0 && node >= min(inQuotaBps, overQuotaBps) {
		return fmt.Errorf("fee rule %d gateway and validator rates must add up to less than both total rates", TaskFeeRuleVersionV5)
	}
	return nil
}

// TaskOrderCostsFeeRule5 derives the admission maxima of an order under fee rule
// 5. The price covers inference and verification together, so order_value is the
// compute amount itself and the verify share is a part of it. The order is
// refused unless order_value + protocol_fee_max + tx_fee_reserve fits in max_fee,
// with the protocol fee at the higher of the two rates.
func TaskOrderCostsFeeRule5(order TaskOrderV3, rates FeeRuleV5Rates) (TaskOrderCostsV1, error) {
	priceBid, err := shared.ParseAmount(order.PriceBid)
	if err != nil || priceBid == 0 {
		return TaskOrderCostsV1{}, fmt.Errorf("price_bid must be canonical and positive")
	}
	compute, ok := mulDivFloorUint64(order.GenerationParams.MaxOutputTokens, priceBid, 1_000_000)
	if !ok || compute == 0 {
		return TaskOrderCostsV1{}, fmt.Errorf("order_value is zero or overflows uint64")
	}
	charge, err := FeeRuleV5MaxCharge(compute, rates)
	if err != nil {
		return TaskOrderCostsV1{}, err
	}
	verify, ok := mulDivFloorUint64(compute, uint64(rates.VerifyShareBps), uint64(BasisPointsMaximum))
	if !ok {
		return TaskOrderCostsV1{}, fmt.Errorf("verify_max overflows uint64")
	}
	maxFee, err := shared.ParseAmount(order.MaxFee)
	if err != nil {
		return TaskOrderCostsV1{}, fmt.Errorf("max_fee: %w", err)
	}
	txReserve, err := shared.ParseAmount(order.TxFeeReserve)
	if err != nil {
		return TaskOrderCostsV1{}, fmt.Errorf("tx_fee_reserve: %w", err)
	}
	required, overflow := shared.CheckedAddUint64(charge, txReserve)
	if overflow {
		return TaskOrderCostsV1{}, fmt.Errorf("order_value plus protocol_fee_max and tx_fee_reserve overflows uint64")
	}
	if required > maxFee {
		return TaskOrderCostsV1{}, fmt.Errorf("order_value plus protocol_fee_max and tx_fee_reserve exceeds max_fee")
	}
	return TaskOrderCostsV1{
		WorkerMax: shared.NewAmount(compute - verify), VerifyMax: shared.NewAmount(verify), OrderValue: shared.NewAmount(compute),
		RoutingFeeMax: shared.NewAmount(0), ModelRevenueMax: shared.NewAmount(0), ProtocolFeeMax: shared.NewAmount(charge - compute),
	}, nil
}

// BudgetFeeRule5Rates are the rates a fee rule 5 budget froze at admission.
func BudgetFeeRule5Rates(budget TaskBudgetState) FeeRuleV5Rates {
	return FeeRuleV5Rates{
		InQuotaBps: budget.FeeInQuotaBpsSnapshot, OverQuotaBps: budget.FeeOverQuotaBpsSnapshot,
		GatewayBps: budget.GatewayFeeBpsSnapshot, ValidatorBps: budget.ValidatorFeeBpsSnapshot,
		VerifyShareBps: budget.VerifyRatioBpsSnapshot,
	}
}

// requireFeeRule5PlanFields refuses a fee rule 5 plan with a value its
// commitment does not frame, or with one the rule does not have.
func requireFeeRule5PlanFields(plan SettlementPlanV1) error {
	if err := requireNoFeeRule3PlanFields(plan, TaskFeeRuleVersionV5); err != nil {
		return err
	}
	if !amountIsZeroOrUnset(plan.MaintenanceFee) {
		return fmt.Errorf("a fee rule %d settlement plan has no maintenance_fee", TaskFeeRuleVersionV5)
	}
	compute, err := shared.ParseAmount(plan.ComputeAmount)
	if err != nil {
		return fmt.Errorf("compute_amount: %w", err)
	}
	inQuota, err := shared.ParseAmount(plan.InQuotaAmount)
	if err != nil {
		return fmt.Errorf("in_quota_amount: %w", err)
	}
	if inQuota > compute {
		return fmt.Errorf("in_quota_amount exceeds compute_amount")
	}
	return nil
}

// appendFeeRule5PlanFields frames SettlementPlanV1 fields 29-42 and, only when it
// is true, field 43.
func appendFeeRule5PlanFields(builder *shared.CanonicalFrameBuilderV1, plan SettlementPlanV1) error {
	gateway, err := CanonicalOperatorAddressBytes("gateway_fee_payee", plan.GatewayFeePayee)
	if err != nil {
		return err
	}
	channel := shared.OptionalAbsentFrameV1()
	if plan.ChannelAddress != "" {
		raw, err := CanonicalOperatorAddressBytes("channel_address", plan.ChannelAddress)
		if err != nil {
			return err
		}
		channel = shared.OptionalPresentFrameV1(raw)
	}
	amounts := make([]shared.CanonicalFrameV1, 0, 7)
	for _, item := range []struct {
		name   string
		amount shared.Amount
	}{
		{"compute_amount", plan.ComputeAmount}, {"in_quota_amount", plan.InQuotaAmount}, {"protocol_fee", plan.ProtocolFee},
		{"gateway_fee", plan.GatewayFee}, {"validator_fee", plan.ValidatorFee}, {"treasury_fee", plan.TreasuryFee},
		{"verify_pool_amount", plan.VerifyPoolAmount},
	} {
		frame, err := shared.CanonicalAmountFrameV1(item.amount)
		if err != nil {
			return fmt.Errorf("%s: %w", item.name, err)
		}
		amounts = append(amounts, frame)
	}
	builder.Nested(amounts[0], amounts[1]).
		Raw(shared.Uint32BE(plan.FeeInQuotaBps), shared.Uint32BE(plan.FeeOverQuotaBps)).Nested(amounts[2]).
		Raw(shared.Uint32BE(plan.GatewayFeeBps), gateway).Nested(amounts[3]).
		Raw(shared.Uint32BE(plan.ValidatorFeeBps)).Nested(amounts[4], amounts[5]).
		Raw(shared.Uint32BE(plan.VerifyShareBps)).Nested(amounts[6]).Raw(channel)
	if plan.GatewayFeeToSecurityFund {
		builder.Raw(shared.Uint32BE(43), shared.Uint32BE(1))
	}
	return nil
}

type namedAmount struct {
	name   string
	amount shared.Amount
}

func parseNamedAmounts(items ...namedAmount) (map[string]uint64, error) {
	values := make(map[string]uint64, len(items))
	for _, item := range items {
		value, err := shared.ParseAmount(item.amount)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", item.name, err)
		}
		values[item.name] = value
	}
	return values, nil
}

// CheckFeeRule5Plan checks the money of a fee rule 5 plan: the parts of the
// compute amount and of the protocol fee add up, nothing pays maintenance, and
// what the user paid plus the refund is the reservation, exact to one unit.
func CheckFeeRule5Plan(plan SettlementPlanV1) error {
	if err := requireFeeRule5PlanFields(plan); err != nil {
		return err
	}
	v, err := parseNamedAmounts(
		namedAmount{"compute_amount", plan.ComputeAmount}, namedAmount{"worker_gross", plan.WorkerGross},
		namedAmount{"worker_maintenance", plan.WorkerMaintenance}, namedAmount{"worker_net", plan.WorkerNet},
		namedAmount{"verify_pool_amount", plan.VerifyPoolAmount}, namedAmount{"protocol_fee", plan.ProtocolFee},
		namedAmount{"gateway_fee", plan.GatewayFee}, namedAmount{"validator_fee", plan.ValidatorFee},
		namedAmount{"treasury_fee", plan.TreasuryFee}, namedAmount{"refund_amount", plan.RefundAmount},
		namedAmount{"original_reserved_amount", plan.OriginalReservedAmount},
	)
	if err != nil {
		return err
	}
	waived, err := amountOrUnset(plan.WaivedVerifyShare)
	if err != nil {
		return fmt.Errorf("waived_verify_share: %w", err)
	}
	if waived > v["refund_amount"] {
		return fmt.Errorf("waived_verify_share exceeds refund_amount")
	}
	if v["worker_maintenance"] != 0 || v["worker_net"] != v["worker_gross"] {
		return fmt.Errorf("fee rule %d takes no maintenance from the Worker", TaskFeeRuleVersionV5)
	}
	// A waived share is a part of the price that the user did not pay.
	compute := []uint64{v["worker_net"], v["verify_pool_amount"], waived}
	for i, payout := range plan.VerifierPayouts {
		p, err := parseNamedAmounts(namedAmount{"gross", payout.Gross}, namedAmount{"maintenance", payout.Maintenance}, namedAmount{"net", payout.Net})
		if err != nil {
			return fmt.Errorf("verifier_payouts[%d]: %w", i, err)
		}
		if p["maintenance"] != 0 || p["net"] != p["gross"] {
			return fmt.Errorf("fee rule %d takes no maintenance from a Verifier", TaskFeeRuleVersionV5)
		}
		compute = append(compute, p["net"])
	}
	total := []uint64{v["compute_amount"], v["protocol_fee"], v["refund_amount"] - waived}
	for i, item := range plan.GasReimbursements {
		value, err := shared.ParseAmount(item.ReimbursedAmount)
		if err != nil {
			return fmt.Errorf("gas_reimbursements[%d]: %w", i, err)
		}
		total = append(total, value)
	}
	for _, sum := range []struct {
		name  string
		parts []uint64
		want  uint64
	}{
		{"compute_amount", compute, v["compute_amount"]},
		{"protocol_fee", []uint64{v["gateway_fee"], v["validator_fee"], v["treasury_fee"]}, v["protocol_fee"]},
		{"original_reserved_amount", total, v["original_reserved_amount"]},
	} {
		got, overflow := shared.CheckedSumUint64(sum.parts...)
		if overflow || got != sum.want {
			return fmt.Errorf("the parts of %s add up to %d, not %d", sum.name, got, sum.want)
		}
	}
	return nil
}

func validateFeeRule5Budget(budget TaskBudgetState) error {
	if budget.MaintenanceRateBpsSnapshot != 0 || budget.RoutingFeeBpsSnapshot != 0 || budget.ModelRevenueBpsSnapshot != 0 ||
		!amountIsZeroOrUnset(budget.RoutingFeeMax) || !amountIsZeroOrUnset(budget.ModelRevenueMax) || budget.ModelRevenuePayee != "" {
		return fmt.Errorf("a fee rule %d task budget must leave the maintenance, routing fee and model revenue fields empty", TaskFeeRuleVersionV5)
	}
	rates := BudgetFeeRule5Rates(budget)
	if err := rates.Validate(); err != nil {
		return err
	}
	if _, err := CanonicalOperatorAddressBytes("routing_fee_payee", budget.RoutingFeePayee); err != nil {
		return err
	}
	v, err := parseNamedAmounts(
		namedAmount{"worker_max", budget.WorkerMax}, namedAmount{"verify_max", budget.VerifyMax},
		namedAmount{"protocol_fee_max", budget.ProtocolFeeMax}, namedAmount{"quota_reserved", budget.QuotaReserved},
	)
	if err != nil {
		return err
	}
	compute, overflow := shared.CheckedAddUint64(v["worker_max"], v["verify_max"])
	if overflow {
		return fmt.Errorf("worker_max plus verify_max overflows")
	}
	charge, err := FeeRuleV5MaxCharge(compute, rates)
	if err != nil {
		return err
	}
	verify, ok := mulDivFloorUint64(compute, uint64(rates.VerifyShareBps), uint64(BasisPointsMaximum))
	if !ok || verify != v["verify_max"] || charge-compute != v["protocol_fee_max"] {
		return fmt.Errorf("verify_max or protocol_fee_max is not the compute maximum at its rate snapshot")
	}
	if v["quota_reserved"] > compute {
		return fmt.Errorf("quota_reserved exceeds the compute maximum")
	}
	if budget.ChannelAddress == "" {
		if v["quota_reserved"] != 0 {
			return fmt.Errorf("quota_reserved is set without a channel")
		}
		return nil
	}
	_, err = CanonicalOperatorAddressBytes("channel_address", budget.ChannelAddress)
	return err
}

// validateFeeRule5Settlement checks what one settlement row shows on its own.
// The verifier payouts and the gas are rows of their own, so the sums that need
// them are bounds here.
func validateFeeRule5Settlement(state TaskSettlementState) error {
	plan := FeeRule5PlanOfSettlement(state)
	if err := requireFeeRule5PlanFields(plan); err != nil {
		return err
	}
	if _, err := CanonicalOperatorAddressBytes("gateway_fee_payee", state.GatewayFeePayee); err != nil {
		return err
	}
	if state.ChannelAddress != "" {
		if _, err := CanonicalOperatorAddressBytes("channel_address", state.ChannelAddress); err != nil {
			return err
		}
	}
	v, err := parseNamedAmounts(
		namedAmount{"compute_amount", state.ComputeAmount}, namedAmount{"in_quota_amount", state.InQuotaAmount},
		namedAmount{"worker_gross", state.WorkerGross}, namedAmount{"worker_maintenance", state.WorkerMaintenance},
		namedAmount{"worker_net", state.WorkerNet}, namedAmount{"verify_pool_amount", state.VerifyPoolAmount},
		namedAmount{"protocol_fee", state.ProtocolFee}, namedAmount{"gateway_fee", state.GatewayFee},
		namedAmount{"validator_fee", state.ValidatorFee}, namedAmount{"treasury_fee", state.TreasuryFee},
		namedAmount{"emission_amount", state.EmissionAmount},
	)
	if err != nil {
		return err
	}
	split, err := FeeRuleV5Split(v["compute_amount"], v["in_quota_amount"], FeeRuleV5Rates{
		InQuotaBps: state.FeeInQuotaBps, OverQuotaBps: state.FeeOverQuotaBps,
		GatewayBps: state.GatewayFeeBps, ValidatorBps: state.ValidatorFeeBps, VerifyShareBps: state.VerifyShareBps,
	})
	if err != nil {
		return err
	}
	if split.TotalFee != v["protocol_fee"] || split.Gateway != v["gateway_fee"] || split.Validator != v["validator_fee"] ||
		split.Treasury != v["treasury_fee"] || split.Inference != v["worker_gross"] {
		return fmt.Errorf("the settlement amounts are not the split of compute_amount at its rates")
	}
	waived, err := amountOrUnset(state.WaivedVerifyShare)
	if err != nil {
		return fmt.Errorf("waived_verify_share: %w", err)
	}
	if waived != 0 && waived != split.Verify {
		return fmt.Errorf("waived_verify_share is not the verify share of compute_amount")
	}
	if v["worker_maintenance"] != 0 || v["worker_net"] != v["worker_gross"] || v["verify_pool_amount"] > split.Verify {
		return fmt.Errorf("the settlement parts exceed compute_amount")
	}
	if v["emission_amount"] > v["compute_amount"] {
		return fmt.Errorf("emission_amount exceeds compute_amount")
	}
	if v["emission_amount"] != 0 && state.EmissionDay == 0 {
		return fmt.Errorf("a settlement with an emission_amount needs its emission_day")
	}
	if _, known := EmissionExclusionReasonV1_name[int32(state.EmissionExclusionReason)]; !known {
		return fmt.Errorf("emission_exclusion_reason is unknown")
	}
	return nil
}

// FeeRule5PlanOfSettlement returns a plan with the fee fields of a settlement
// row, SettlementPlanV1 fields 20-44.
func FeeRule5PlanOfSettlement(s TaskSettlementState) SettlementPlanV1 {
	plan := SettlementPlanV1{
		FeeRuleVersion: s.FeeRuleVersion, MaintenanceFee: s.MaintenanceFee,
		WorkerVerifyShareGross: s.WorkerVerifyShareGross, WorkerVerifyShareMaintenance: s.WorkerVerifyShareMaintenance,
		UnpaidSeatTotal: s.UnpaidSeatTotal,
		RoutingFeeBps:   s.RoutingFeeBps, RoutingFeePayee: s.RoutingFeePayee, RoutingFee: s.RoutingFee,
		ModelRevenueBps: s.ModelRevenueBps, ModelRevenuePayee: s.ModelRevenuePayee, ModelRevenue: s.ModelRevenue,
	}
	CopyFeeRule5SettlementFields(&plan, s)
	return plan
}

// CopyFeeRule5SettlementFields copies TaskSettlementState fields 39-52, 56 and 57 into
// SettlementPlanV1 fields 29-44. Fee rule 3 has the last one too.
func CopyFeeRule5SettlementFields(plan *SettlementPlanV1, s TaskSettlementState) {
	plan.ComputeAmount, plan.InQuotaAmount = s.ComputeAmount, s.InQuotaAmount
	plan.FeeInQuotaBps, plan.FeeOverQuotaBps, plan.ProtocolFee = s.FeeInQuotaBps, s.FeeOverQuotaBps, s.ProtocolFee
	plan.GatewayFeeBps, plan.GatewayFeePayee, plan.GatewayFee = s.GatewayFeeBps, s.GatewayFeePayee, s.GatewayFee
	plan.ValidatorFeeBps, plan.ValidatorFee, plan.TreasuryFee = s.ValidatorFeeBps, s.ValidatorFee, s.TreasuryFee
	plan.VerifyShareBps, plan.VerifyPoolAmount, plan.ChannelAddress = s.VerifyShareBps, s.VerifyPoolAmount, s.ChannelAddress
	plan.GatewayFeeToSecurityFund = s.GatewayFeeToSecurityFund
	plan.WaivedVerifyShare = s.WaivedVerifyShare
}

// CopyFeeRule5PlanFields copies SettlementPlanV1 fields 29-44 into
// TaskSettlementState fields 39-52, 56 and 57, so the plan can be rebuilt from the row.
func CopyFeeRule5PlanFields(s *TaskSettlementState, plan SettlementPlanV1) {
	s.ComputeAmount, s.InQuotaAmount = plan.ComputeAmount, plan.InQuotaAmount
	s.FeeInQuotaBps, s.FeeOverQuotaBps, s.ProtocolFee = plan.FeeInQuotaBps, plan.FeeOverQuotaBps, plan.ProtocolFee
	s.GatewayFeeBps, s.GatewayFeePayee, s.GatewayFee = plan.GatewayFeeBps, plan.GatewayFeePayee, plan.GatewayFee
	s.ValidatorFeeBps, s.ValidatorFee, s.TreasuryFee = plan.ValidatorFeeBps, plan.ValidatorFee, plan.TreasuryFee
	s.VerifyShareBps, s.VerifyPoolAmount, s.ChannelAddress = plan.VerifyShareBps, plan.VerifyPoolAmount, plan.ChannelAddress
	s.GatewayFeeToSecurityFund = plan.GatewayFeeToSecurityFund
	s.WaivedVerifyShare = plan.WaivedVerifyShare
}
