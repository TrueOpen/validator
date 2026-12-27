package types

import (
	"fmt"

	shared "github.com/TrueOpen/node/x/shared/types"
)

// DispatchParamsV1 24 and 25: how long an accept is good for, and how long
// after that the accepted Worker may record the order itself. No Default* value
// changes: genesis or governance sets them. The recommended values need a
// record deadline of at least 360 blocks.
const (
	RecommendedAcceptExpiryBlocks       = uint64(120)
	RecommendedWorkerRecordWindowBlocks = uint64(240)
)

// AcceptWindowOn reports whether an accept that carries accept_height expires
// before the record deadline.
func (p DispatchParamsV1) AcceptWindowOn() bool { return p.AcceptExpiryBlocks != 0 }

func (p DispatchParamsV1) acceptWindowFieldsUnset() bool {
	return p.AcceptExpiryBlocks == 0 && p.WorkerRecordWindowBlocks == 0
}

// validateAcceptWindow checks fields 24 and 25: both zero or both positive, and
// both windows inside the record deadline. That the Session withdrawal and
// change delays exceed the record deadline is checked for every body.
func (p DispatchParamsV1) validateAcceptWindow() error {
	if p.acceptWindowFieldsUnset() {
		return nil
	}
	if p.AcceptExpiryBlocks == 0 || p.WorkerRecordWindowBlocks == 0 {
		return fmt.Errorf("dispatch.accept_expiry_blocks and dispatch.worker_record_window_blocks must both be zero or both be positive")
	}
	sum, overflow := shared.CheckedSumUint64(p.AcceptExpiryBlocks, p.WorkerRecordWindowBlocks)
	if overflow || sum > p.RecordDeadlineBlocks {
		return fmt.Errorf("dispatch.accept_expiry_blocks and dispatch.worker_record_window_blocks must not exceed dispatch.record_deadline_blocks together")
	}
	return nil
}

// refuseAcceptWindow keeps the rule off in every body that governance or
// genesis proposes: a Worker that recorded an order also needs a way to submit
// its receipt, and this version has none for every task class.
func (p DispatchParamsV1) refuseAcceptWindow() error {
	if p.acceptWindowFieldsUnset() {
		return nil
	}
	return fmt.Errorf("dispatch.accept_expiry_blocks and dispatch.worker_record_window_blocks must be zero until a Worker can submit its own receipt")
}

// acceptWindowCanonicalFields frames fields 24 and 25 after field 23, and
// nothing while both are unset.
func acceptWindowCanonicalFields(p DispatchParamsV1) []shared.CanonicalFieldV1 {
	if p.acceptWindowFieldsUnset() {
		return nil
	}
	return shared.RawCanonicalFieldsV1(shared.Uint64BE(p.AcceptExpiryBlocks), shared.Uint64BE(p.WorkerRecordWindowBlocks))
}

// AcceptExpiryHeight is the last height at which a Task Builder may record an
// accept: min(accept_height + accept_expiry_blocks, record deadline). An accept
// without accept_height, and every accept of a Session frozen without the rule,
// is good until the record deadline.
func (p DispatchParamsV1) AcceptExpiryHeight(acceptHeight, recordDeadline uint64) uint64 {
	if !p.AcceptWindowOn() || acceptHeight == 0 {
		return recordDeadline
	}
	expiry, overflow := shared.CheckedHeightAddV1(acceptHeight, p.AcceptExpiryBlocks)
	if overflow {
		return recordDeadline
	}
	return min(expiry, recordDeadline)
}
