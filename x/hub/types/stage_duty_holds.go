package types

import "math"

// StageDutyHolds is what the Task records say about the pending stage duties.
// When every record can be read only Counted is set, and it is exact.
type StageDutyHolds struct {
	// Counted is, per operator, the duties read from the records.
	Counted map[string]uint32
	// Possible is, per operator, the hand-raises of stages whose record cannot
	// be read. Each may or may not hold a duty.
	Possible map[string]uint32
	// Unattributed is the number of hand-raises that cannot be read. Each may
	// hold a duty of any operator.
	Unattributed uint32
}

// Settle returns the count an operator should have. A count that the records can
// explain is kept: one that is too low would refuse a later release of a duty,
// so a count is lowered only as far as the unreadable records allow.
func (h StageDutyHolds) Settle(operator string, count uint32) uint32 {
	low := h.Counted[operator]
	high := uint32(min(uint64(low)+uint64(h.Possible[operator])+uint64(h.Unattributed), math.MaxUint32))
	return min(max(count, low), high)
}

// CortexNodeRecords names the Cortex identities in a SkippedRecord.
const CortexNodeRecords = "hub_cortex_node"

// SkippedRecord is a record that a step over all records passed over.
type SkippedRecord struct {
	// Collection and Key name the record; Key is its encoded key.
	Collection string
	Key        []byte
	Cause      error
}
