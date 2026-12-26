package types

import (
	"fmt"

	shared "github.com/TrueOpen/node/x/shared/types"
)

// Fee rule 5 is defined on the wire but no code here computes or commits it.
// Its fields are not framed by the commitments of fee rules 2 and 3, so a
// value in one of them would be state nobody signed. These checks refuse it.

func noFeeRule5Values(where string, numbers []uint64, amounts []shared.Amount, texts ...string) error {
	set := false
	for _, number := range numbers {
		set = set || number != 0
	}
	for _, amount := range amounts {
		set = set || !amountIsZeroOrUnset(amount)
	}
	for _, text := range texts {
		set = set || text != ""
	}
	if set {
		return fmt.Errorf("%s sets a fee rule 5 field, and fee rule 5 is not supported", where)
	}
	return nil
}

func requireNoFeeRule5Params(p TaskFeeParamsV1) error {
	enabled := uint64(0)
	if p.ImmediateSettlementEnabled {
		enabled = 1
	}
	return noFeeRule5Values("fee",
		[]uint64{uint64(p.GatewayFeeBps), uint64(p.ValidatorFeeBps), p.RenewalWindowSeconds, enabled, uint64(p.ImmediateExposureBps)},
		[]shared.Amount{p.RenewalMaxAmount})
}

func requireNoFeeRule5Budget(b TaskBudgetState) error {
	return noFeeRule5Values("task budget",
		[]uint64{uint64(b.FeeInQuotaBpsSnapshot), uint64(b.FeeOverQuotaBpsSnapshot), uint64(b.GatewayFeeBpsSnapshot), uint64(b.ValidatorFeeBpsSnapshot), b.QuotaDay},
		[]shared.Amount{b.ProtocolFeeMax, b.QuotaReserved}, b.ChannelAddress)
}

func requireNoFeeRule5Plan(p SettlementPlanV1) error {
	return noFeeRule5Values("settlement plan",
		[]uint64{uint64(p.FeeInQuotaBps), uint64(p.FeeOverQuotaBps), uint64(p.GatewayFeeBps), uint64(p.ValidatorFeeBps), uint64(p.VerifyShareBps)},
		[]shared.Amount{p.ComputeAmount, p.InQuotaAmount, p.ProtocolFee, p.GatewayFee, p.ValidatorFee, p.TreasuryFee, p.VerifyPoolAmount},
		p.GatewayFeePayee, p.ChannelAddress)
}

func requireNoFeeRule5Settlement(s TaskSettlementState) error {
	return noFeeRule5Values("task settlement",
		[]uint64{uint64(s.FeeInQuotaBps), uint64(s.FeeOverQuotaBps), uint64(s.GatewayFeeBps), uint64(s.ValidatorFeeBps), uint64(s.VerifyShareBps), uint64(s.EmissionExclusionReason)},
		[]shared.Amount{s.EmissionAmount, s.ComputeAmount, s.InQuotaAmount, s.ProtocolFee, s.GatewayFee, s.ValidatorFee, s.TreasuryFee, s.VerifyPoolAmount},
		s.GatewayFeePayee, s.ChannelAddress)
}
