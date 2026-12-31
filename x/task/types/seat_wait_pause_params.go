package types

import (
	"fmt"

	shared "github.com/TrueOpen/node/x/shared/types"
)

// validateSeatWaitPause checks pause_after_seat_wait_blocks and
// resume_at_seat_wait_blocks. No task waits longer than reference_window_blocks for its
// seats, so a pause from there on would never apply.
func (v VerificationParamsV1) validateSeatWaitPause() error {
	pause, resume := v.PauseAfterSeatWaitBlocks, v.ResumeAtSeatWaitBlocks
	if pause == 0 {
		if resume != 0 {
			return fmt.Errorf("verification.resume_at_seat_wait_blocks requires pause_after_seat_wait_blocks")
		}
		return nil
	}
	if !v.V1ProtocolEnabled {
		return fmt.Errorf("verification.pause_after_seat_wait_blocks requires the V1 protocol")
	}
	if resume == 0 || resume >= pause {
		return fmt.Errorf("verification.resume_at_seat_wait_blocks must be in [1, pause_after_seat_wait_blocks)")
	}
	if pause >= v.ReferenceWindowBlocks {
		return fmt.Errorf("verification.pause_after_seat_wait_blocks must be 0 or below reference_window_blocks")
	}
	return nil
}

// seatWaitPauseCanonicalFields frames fields 265 and 266 when a pause by waiting time is
// set, led by the number 265 and last.
func seatWaitPauseCanonicalFields(v VerificationParamsV1) []shared.CanonicalFieldV1 {
	if v.PauseAfterSeatWaitBlocks == 0 && v.ResumeAtSeatWaitBlocks == 0 {
		return nil
	}
	return shared.RawCanonicalFieldsV1(shared.Uint32BE(265), shared.Uint64BE(v.PauseAfterSeatWaitBlocks), shared.Uint64BE(v.ResumeAtSeatWaitBlocks))
}
