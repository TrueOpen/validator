package app

import (
	"fmt"
	"slices"

	sdk "github.com/cosmos/cosmos-sdk/types"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
)

// The Hub keeps pending_stage_duty_count per Cortex operator; Task decides what
// it counts. Each accepted hand-raise acquires one duty, and the assignment,
// the panel draw or round close, or task cleanup releases it. The count is
// therefore derived from Task state, and these helpers rebuild or check it
// from that state with one rule.

// recountPendingStageDuties settles every pending_stage_duty_count to the
// hand-raises Task holds for that operator. It returns the operators whose count
// changed and the records it passed over because they cannot be used.
func (app *App) recountPendingStageDuties(ctx sdk.Context) (changed []string, skipped []hubtypes.SkippedRecord, err error) {
	holds, skipped, err := app.TaskKeeper.PendingStageDutyHolds(ctx)
	if err != nil {
		return nil, nil, err
	}
	changed, skippedNodes, err := app.HubKeeper.ReconcilePendingStageDutyCounts(ctx, holds)
	return changed, append(skipped, skippedNodes...), err
}

func skippedRecordName(record hubtypes.SkippedRecord) string {
	return fmt.Sprintf("%s/%x", record.Collection, record.Key)
}

// reconcilePendingStageDuties recounts the pending stage duties and logs the
// operators whose count it changed. The records it passed over go to hold;
// without hold, as in a genesis, there must be none.
func (app *App) reconcilePendingStageDuties(ctx sdk.Context, reason string, hold func([]hubtypes.SkippedRecord) error) error {
	changed, skipped, err := app.recountPendingStageDuties(ctx)
	if err != nil {
		return err
	}
	if hold != nil {
		if err := hold(skipped); err != nil {
			return err
		}
	} else if len(skipped) != 0 {
		return fmt.Errorf("%s: %w", skippedRecordName(skipped[0]), skipped[0].Cause)
	}
	if len(changed) != 0 {
		ctx.Logger().Info("pending stage duty counts recounted", "reason", reason, "operators", changed)
	}
	return nil
}

// ensurePendingStageDutyCounts refuses state whose pending_stage_duty_count
// the hand-raises Task holds cannot explain, or that has a record the recount
// cannot use and the chain does not hold. setAside names the records that are
// unreadable and belong to a held row. It recounts in a discarded cache, so the
// check and the repair cannot disagree.
func (app *App) ensurePendingStageDutyCounts(ctx sdk.Context, setAside func() ([]string, error)) error {
	cache, _ := ctx.CacheContext()
	changed, skipped, err := app.recountPendingStageDuties(cache)
	if err != nil {
		return err
	}
	if len(changed) != 0 {
		return fmt.Errorf("pending_stage_duty_count of %d Cortex operators does not match the hand-raises Task holds (first: %s)", len(changed), changed[0])
	}
	for _, record := range skipped {
		held, err := app.TaskKeeper.IsRecordHeld(ctx, record)
		if err != nil {
			return err
		}
		if !held {
			names, err := setAside()
			if err != nil {
				return err
			}
			held = slices.Contains(names, skippedRecordName(record))
		}
		if !held {
			return fmt.Errorf("stage duties cannot be counted: %s: %w", skippedRecordName(record), record.Cause)
		}
	}
	if len(skipped) != 0 {
		ctx.Logger().Error("the stage duties were checked without records that are held",
			"held_records", len(skipped), "first", skippedRecordName(skipped[0]))
	}
	return nil
}
