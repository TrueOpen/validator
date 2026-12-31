package types

import (
	"fmt"

	shared "github.com/TrueOpen/node/x/shared/types"
)

// v1SeatWaitPauseMinimum keeps the wait at which dispatch starts again, half of the
// parameter, above zero.
const v1SeatWaitPauseMinimum = uint64(2)

// validateSeatWaitPause checks pause_after_seat_wait_blocks. No task waits longer than
// reference_window_blocks for its seats, so a value from there on would never apply.
func (v VerificationParamsV1) validateSeatWaitPause() error {
	n := v.PauseAfterSeatWaitBlocks
	if n == 0 {
		return nil
	}
	if !v.V1ProtocolEnabled {
		return fmt.Errorf("verification.pause_after_seat_wait_blocks requires the V1 protocol")
	}
	if n < v1SeatWaitPauseMinimum || n >= v.ReferenceWindowBlocks {
		return fmt.Errorf("verification.pause_after_seat_wait_blocks must be 0 or in [%d, reference_window_blocks)", v1SeatWaitPauseMinimum)
	}
	return nil
}

// seatWaitPauseCanonicalFields frames field 265 when it is set, led by its number and
// last.
func seatWaitPauseCanonicalFields(v VerificationParamsV1) []shared.CanonicalFieldV1 {
	if v.PauseAfterSeatWaitBlocks == 0 {
		return nil
	}
	return shared.RawCanonicalFieldsV1(shared.Uint32BE(265), shared.Uint64BE(v.PauseAfterSeatWaitBlocks))
}
