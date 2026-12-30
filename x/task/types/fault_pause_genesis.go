package types

import (
	"bytes"
	"fmt"

	shared "github.com/TrueOpen/node/x/shared/types"
)

// Validate checks the pauses of a genesis. They need no rule: one that is taken out of the
// parameters leaves its rows until they end.
func (g FaultPauseGenesisState) Validate() error {
	var last []byte
	for i, row := range g.Pauses {
		raw, err := shared.CanonicalBech32Address("operator_address", row.OperatorAddress)
		if err != nil {
			return fmt.Errorf("fault_pauses[%d]: %w", i, err)
		}
		if !row.Kind.defined() {
			return fmt.Errorf("fault_pauses[%d] has no kind", i)
		}
		key := append(bytes.Clone(raw), byte(row.Kind))
		if i > 0 && bytes.Compare(last, key) >= 0 {
			return fmt.Errorf("fault_pauses must be ascending by operator_address and kind")
		}
		last = key
		if err := row.validate(); err != nil {
			return fmt.Errorf("fault_pauses[%d]: %w", i, err)
		}
	}
	return nil
}

func (row FaultPauseState) validate() error {
	if len(row.Entries) == 0 && row.RepeatUntilHeight == 0 {
		return fmt.Errorf("the row is empty")
	}
	for _, faults := range [][]FaultPauseEntryV1{row.Entries, row.PausedBy} {
		height := uint64(1)
		for _, fault := range faults {
			if fault.Height < height || !shared.IsBlockHeightV1(fault.Height) || len(fault.TaskId) != Hash32Len {
				return fmt.Errorf("the faults must be ascending by height, each with its order")
			}
			height = fault.Height
			if row.Kind != FaultPauseKindV1_FAULT_PAUSE_KIND_V1_INFER_TIMEOUT {
				if fault.GatewayAddress != "" {
					return fmt.Errorf("the kind names no gateway")
				}
			} else if _, err := shared.CanonicalBech32Address("gateway_address", fault.GatewayAddress); err != nil {
				return err
			}
		}
	}
	if (row.PreviousPauseBlocks == 0) != (row.PreviousRepeatUntilHeight == 0) || row.PreviousPauseBlocks > faultPauseBlocksMaximum ||
		(row.PreviousRepeatUntilHeight != 0 && !shared.IsBlockHeightV1(row.PreviousRepeatUntilHeight)) {
		return fmt.Errorf("the pause before the last is malformed")
	}
	if (row.LastPauseBlocks == 0) != (row.RepeatUntilHeight == 0) || row.LastPauseBlocks > faultPauseBlocksMaximum {
		return fmt.Errorf("the last pause is malformed")
	}
	if row.RepeatUntilHeight != 0 && !shared.IsBlockHeightV1(row.RepeatUntilHeight) {
		return fmt.Errorf("repeat_until_height is not a height")
	}
	if len(row.PausedBy) == 0 {
		// Never paused, or the pause was undone and the one before it is the last.
		if row.PausedUntilHeight != 0 || row.PausedHeight != 0 || row.PreviousPauseBlocks != 0 {
			return fmt.Errorf("the pause names no fault")
		}
		return nil
	}
	if row.PausedHeight == 0 || row.LastPauseBlocks == 0 || row.PausedHeight >= row.RepeatUntilHeight ||
		row.LastPauseBlocks >= row.RepeatUntilHeight-row.PausedHeight || row.PausedBy[len(row.PausedBy)-1].Height > row.PausedHeight ||
		(row.PausedUntilHeight != 0 && (row.PausedUntilHeight != row.PausedHeight+row.LastPauseBlocks || len(row.Entries) != 0)) {
		return fmt.Errorf("the pause is malformed")
	}
	return nil
}
