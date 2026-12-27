package types

import (
	"fmt"

	shared "github.com/TrueOpen/node/x/shared/types"
)

func (v VerificationParamsV1) penaltyFieldsUnset() bool {
	return v.ObjectiveFaultLadderKinds == 0 && v.InferTimeoutPauseFree == 0 && v.InferTimeoutPauseWindowBlocks == 0 &&
		v.InferTimeoutPauseBlocks == 0 && v.WithdrawHoldMaxBlocks == 0 && v.PenaltyLockMaxBlocks == 0
}

// validatePenalties refuses fields 232-237: this version has no rule that reads
// them.
func (v VerificationParamsV1) validatePenalties() error {
	if !v.penaltyFieldsUnset() {
		return fmt.Errorf("verification fields 232-237 are not supported")
	}
	return nil
}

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
