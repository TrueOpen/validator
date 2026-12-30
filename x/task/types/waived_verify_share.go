package types

import (
	"fmt"

	shared "github.com/TrueOpen/node/x/shared/types"
)

// The verify share of an order that nobody could verify stays with its user
// (AUDIT_CONCLUSION_V1_UNVERIFIED_TIMEOUT). SettlementPlanV1.waived_verify_share
// says how much that is. The amount is part of refund_amount and of no charged
// amount. It is unset in rows written before the field existed.

// waivedVerifyShareNumber is the field number that opens the frame of a waived share.
const waivedVerifyShareNumber = 44

func amountOrUnset(amount shared.Amount) (uint64, error) {
	if amountIsZeroOrUnset(amount) {
		return 0, nil
	}
	return shared.ParseAmount(amount)
}

// appendWaivedVerifyShare frames SettlementPlanV1 field 44 of a plan that has one. A
// plan without a waived share keeps the hash it had before the field existed.
func appendWaivedVerifyShare(builder *shared.CanonicalFrameBuilderV1, plan SettlementPlanV1) error {
	if amountIsZeroOrUnset(plan.WaivedVerifyShare) {
		return nil
	}
	frame, err := shared.CanonicalAmountFrameV1(plan.WaivedVerifyShare)
	if err != nil {
		return fmt.Errorf("waived_verify_share: %w", err)
	}
	builder.Raw(shared.Uint32BE(waivedVerifyShareNumber)).Nested(frame)
	return nil
}

// validateWaivedVerifyShare checks the waived share of a settlement row: the user got
// it back, and an order has either a waived or a charged share, never both.
func validateWaivedVerifyShare(state TaskSettlementState) error {
	waived, err := amountOrUnset(state.WaivedVerifyShare)
	if err != nil {
		return fmt.Errorf("waived_verify_share: %w", err)
	}
	if waived == 0 {
		return nil
	}
	refund, err := shared.ParseAmount(state.RefundAmount)
	if err != nil {
		return fmt.Errorf("refund_amount: %w", err)
	}
	if waived > refund {
		return fmt.Errorf("waived_verify_share exceeds refund_amount")
	}
	if !amountIsZeroOrUnset(state.UnpaidSeatTotal) || !amountIsZeroOrUnset(state.VerifyPoolAmount) ||
		!amountIsZeroOrUnset(state.WorkerVerifyShareGross) || state.VerifierPayoutCount != 0 {
		return fmt.Errorf("a settlement with a waived_verify_share charges no verify share")
	}
	return nil
}

// SettledVerifyFee is the verification fee a V1 settlement paid into the audit pool.
func SettledVerifyFee(state TaskSettlementState) (uint64, error) {
	if state.FeeRuleVersion == TaskFeeRuleVersionV5 {
		return amountOrUnset(state.VerifyPoolAmount)
	}
	return amountOrUnset(state.UnpaidSeatTotal)
}
