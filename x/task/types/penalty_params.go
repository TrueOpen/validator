package types

import (
	"fmt"

	shared "github.com/TrueOpen/node/x/shared/types"
)

func (v VerificationParamsV1) penaltyFieldsUnset() bool {
	return v.ObjectiveFaultLadderKinds == 0 && v.InferTimeoutPauseFree == 0 && v.InferTimeoutPauseWindowBlocks == 0 &&
		v.InferTimeoutPauseBlocks == 0 && v.WithdrawHoldMaxBlocks == 0 && v.PenaltyLockMaxBlocks == 0
}

// Bits of objective_fault_ladder_kinds.
const (
	ladderOutputEquivocation    = uint32(1)
	ladderDispatchContradiction = uint32(2)
	ladderInferTimeout          = uint32(4)
)

// FaultOnLadder reports whether the kind is charged on the steps that confirmed
// cheats are charged on. A cheat always is.
func (v VerificationParamsV1) FaultOnLadder(kind PendingCheatEffectKindV1) bool {
	switch kind {
	case PendingCheatEffectKindV1_PENDING_CHEAT_EFFECT_KIND_V1_CHEAT:
		return true
	case PendingCheatEffectKindV1_PENDING_CHEAT_EFFECT_KIND_V1_OUTPUT_EQUIVOCATION:
		return v.ObjectiveFaultLadderKinds&ladderOutputEquivocation != 0
	case PendingCheatEffectKindV1_PENDING_CHEAT_EFFECT_KIND_V1_DISPATCH_CONTRADICTION:
		return v.ObjectiveFaultLadderKinds&ladderDispatchContradiction != 0
	case PendingCheatEffectKindV1_PENDING_CHEAT_EFFECT_KIND_V1_INFER_TIMEOUT:
		return v.ObjectiveFaultLadderKinds&ladderInferTimeout != 0
	}
	return false
}

// OwnLadderFault reports the kinds that are counted with the cheats but found
// without an audit: they have evidence of their own, leave the trigger batch alone
// and name the day whose reward they cost.
func (k PendingCheatEffectKindV1) OwnLadderFault() bool {
	switch k {
	case PendingCheatEffectKindV1_PENDING_CHEAT_EFFECT_KIND_V1_OUTPUT_EQUIVOCATION,
		PendingCheatEffectKindV1_PENDING_CHEAT_EFFECT_KIND_V1_DISPATCH_CONTRADICTION,
		PendingCheatEffectKindV1_PENDING_CHEAT_EFFECT_KIND_V1_INFER_TIMEOUT:
		return true
	}
	return false
}

// validatePenalties checks fields 232-237.
func (v VerificationParamsV1) validatePenalties() error {
	if v.ObjectiveFaultLadderKinds&^(ladderOutputEquivocation|ladderDispatchContradiction|ladderInferTimeout) != 0 {
		return fmt.Errorf("verification.objective_fault_ladder_kinds has an unknown bit")
	}
	if v.ObjectiveFaultLadderKinds&ladderInferTimeout != 0 {
		return fmt.Errorf("verification.objective_fault_ladder_kinds: an inference timeout is not on it before deliveries are confirmed with a signature")
	}
	// No acceptance says yet that the Worker held the input, so an order without a
	// result may not be its fault: the stop is short and takes no money, and one order
	// each of two gateways is never enough for it.
	if free, window, pause := v.InferTimeoutPauseFree, v.InferTimeoutPauseWindowBlocks, v.InferTimeoutPauseBlocks; free != 0 || window != 0 || pause != 0 {
		if free < inferTimeoutPauseFreeMinimum || free > inferTimeoutPauseFreeMaximum {
			return fmt.Errorf("verification.infer_timeout_pause_free must be in [%d, %d]", inferTimeoutPauseFreeMinimum, inferTimeoutPauseFreeMaximum)
		}
		if window == 0 || window > inferTimeoutPauseWindowMaximum || pause == 0 || pause > inferTimeoutPauseMaximum {
			return fmt.Errorf("verification.infer_timeout_pause_window_blocks must be in [1, %d] and infer_timeout_pause_blocks in [1, %d]",
				inferTimeoutPauseWindowMaximum, inferTimeoutPauseMaximum)
		}
	}
	if (v.WithdrawHoldMaxBlocks == 0) != (v.PenaltyLockMaxBlocks == 0) || v.PenaltyLockMaxBlocks < v.WithdrawHoldMaxBlocks {
		return fmt.Errorf("verification.withdraw_hold_max_blocks and verification.penalty_lock_max_blocks must be set together, the second no shorter than the first")
	}
	if v.PenaltyLockMaxBlocks > penaltyWaitMaximumBlocks {
		return fmt.Errorf("verification.penalty_lock_max_blocks must be <= %d", penaltyWaitMaximumBlocks)
	}
	return nil
}

// Presets of a new chain, at 2.5 blocks a second: seven and thirty days.
const (
	RecommendedWithdrawHoldMaxBlocks = uint64(1_512_000)
	RecommendedPenaltyLockMaxBlocks  = uint64(6_480_000)
	penaltyWaitMaximumBlocks         = uint64(1) << 40
)

// Limits of the stop after inference timeouts: a day to count in, an hour to stop for.
const (
	inferTimeoutPauseFreeMinimum   = uint32(2)
	inferTimeoutPauseFreeMaximum   = uint32(100)
	inferTimeoutPauseWindowMaximum = uint64(216_000)
	inferTimeoutPauseMaximum       = uint64(9_000)
)

// penaltyCanonicalFields frames fields 232-237 after field 231, and nothing while
// all of them are unset. The leading field number keeps the group apart from any
// other optional group.
func penaltyCanonicalFields(v VerificationParamsV1) []shared.CanonicalFieldV1 {
	if v.penaltyFieldsUnset() {
		return nil
	}
	return shared.RawCanonicalFieldsV1(
		shared.Uint32BE(232),
		shared.Uint32BE(v.ObjectiveFaultLadderKinds),
		shared.Uint32BE(v.InferTimeoutPauseFree),
		shared.Uint64BE(v.InferTimeoutPauseWindowBlocks),
		shared.Uint64BE(v.InferTimeoutPauseBlocks),
		shared.Uint64BE(v.WithdrawHoldMaxBlocks),
		shared.Uint64BE(v.PenaltyLockMaxBlocks),
	)
}
