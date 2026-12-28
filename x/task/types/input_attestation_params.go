package types

import (
	"fmt"

	"github.com/TrueOpen/wire/dispatch"

	shared "github.com/TrueOpen/node/x/shared/types"
)

// DispatchParamsV1 32: from which height an order is dispatched with an input
// attestation. The empty list, the value of every existing parameter body, keeps
// the earlier rule and hash.
const (
	MaxInputAttestationRows = 64
	// inputAttestationClosingRows are the last rows of a full list. They only
	// have mode 0, so that the list can always return to it.
	inputAttestationClosingRows = 4
)

// validateInputAttestationSchedule checks the list on its own; that governance
// only appends to it is CheckInputAttestationAppend.
func (p DispatchParamsV1) validateInputAttestationSchedule() error {
	rows := p.InputAttestationSchedule
	if len(rows) > MaxInputAttestationRows {
		return fmt.Errorf("dispatch.input_attestation_schedule exceeds %d rows", MaxInputAttestationRows)
	}
	var height uint64
	mode := dispatch.InputAttestationOff
	for i, row := range rows {
		if row == nil || row.EffectiveHeight <= height || !shared.IsBlockHeightV1(row.EffectiveHeight) {
			return fmt.Errorf("dispatch.input_attestation_schedule[%d] must start at a block height above the row before it", i)
		}
		if row.Mode > dispatch.InputAttestationRequired || row.Mode > mode+1 {
			return fmt.Errorf("dispatch.input_attestation_schedule[%d] must raise the mode by one at most", i)
		}
		if i >= MaxInputAttestationRows-inputAttestationClosingRows && row.Mode != dispatch.InputAttestationOff {
			return fmt.Errorf("dispatch.input_attestation_schedule[%d] must have mode 0", i)
		}
		// No rule reads these two yet.
		if row.Mode == dispatch.InputAttestationRequired {
			return fmt.Errorf("dispatch.input_attestation_schedule[%d]: mode 2 is not supported", i)
		}
		if row.MaxUnwitnessedSkips != 0 {
			return fmt.Errorf("dispatch.input_attestation_schedule[%d]: max_unwitnessed_skips is not supported", i)
		}
		if !shared.IsBlockHeightV1(row.AttestedRecordLagBlocks) || !shared.IsBlockHeightV1(row.DispatchWalkMaxBlocks) {
			return fmt.Errorf("dispatch.input_attestation_schedule[%d] has a block count out of range", i)
		}
		height, mode = row.EffectiveHeight, row.Mode
	}
	return nil
}

// CheckInputAttestationAppend holds an update to published rows that stay as they
// are and new rows that start at or after earliest.
func CheckInputAttestationAppend(current, next []*InputAttestationRowV1, earliest uint64) error {
	if len(next) < len(current) {
		return fmt.Errorf("dispatch.input_attestation_schedule: a published row cannot be removed")
	}
	for i, row := range current {
		if !row.Equal(next[i]) {
			return fmt.Errorf("dispatch.input_attestation_schedule[%d]: a published row cannot change", i)
		}
	}
	for i, row := range next[len(current):] {
		if row == nil || row.EffectiveHeight < earliest {
			return fmt.Errorf("dispatch.input_attestation_schedule[%d] must start at height %d or later", len(current)+i, earliest)
		}
	}
	return nil
}

// InputAttestationRowFor returns the row of an order and the height that selected
// it.
func (p DispatchParamsV1) InputAttestationRowFor(earliestSubmitHeight, boundChangeHeight uint64) (dispatch.InputAttestationRow, uint64) {
	rows := make([]dispatch.InputAttestationRow, 0, len(p.InputAttestationSchedule))
	for _, row := range p.InputAttestationSchedule {
		rows = append(rows, dispatch.InputAttestationRow{
			EffectiveHeight: row.EffectiveHeight, Mode: row.Mode, MaxUnwitnessedSkips: row.MaxUnwitnessedSkips,
			AttestedRecordLagBlocks: row.AttestedRecordLagBlocks, DispatchWalkMaxBlocks: row.DispatchWalkMaxBlocks,
		})
	}
	height := dispatch.InputAttestationRuleHeight(earliestSubmitHeight, boundChangeHeight)
	return dispatch.InputAttestationRowAt(rows, height), height
}

// inputAttestationCanonicalFields frames field 32 after field 31, and nothing
// while the list is empty.
func inputAttestationCanonicalFields(p DispatchParamsV1) []shared.CanonicalFieldV1 {
	if len(p.InputAttestationSchedule) == 0 {
		return nil
	}
	rows := make([]shared.CanonicalFieldV1, len(p.InputAttestationSchedule))
	for i, row := range p.InputAttestationSchedule {
		rows[i] = shared.NestedCanonicalFieldV1(shared.NewCanonicalFrameBuilderV1().Raw(
			shared.Uint64BE(row.GetEffectiveHeight()), shared.Uint32BE(row.GetMode()), shared.Uint32BE(row.GetMaxUnwitnessedSkips()),
			shared.Uint64BE(row.GetAttestedRecordLagBlocks()), shared.Uint64BE(row.GetDispatchWalkMaxBlocks()),
		).Build())
	}
	return []shared.CanonicalFieldV1{shared.NestedCanonicalFieldV1(shared.CanonicalRepeatedFieldsV1(rows))}
}

// validateInputAttestation checks the three attestation values of an assignment.
func (s TaskAssignmentState) validateInputAttestation() error {
	switch {
	case s.AttestationRuleHeight == 0 && (s.InputAttested || s.TicketIssueHeight != 0):
		return fmt.Errorf("input attestation without its rule height")
	case s.InputAttested && s.TicketIssueHeight == 0:
		return fmt.Errorf("input_attested without ticket_issue_height")
	case s.TicketIssueHeight > s.RecordHeight:
		return fmt.Errorf("ticket_issue_height is above record_height")
	}
	return nil
}
