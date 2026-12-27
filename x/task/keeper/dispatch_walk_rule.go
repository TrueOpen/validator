package keeper

import (
	"context"
	"fmt"

	errorsmod "cosmossdk.io/errors"

	"github.com/TrueOpen/node/x/task/types"
)

// Walk rules of a dispatch record. Under dispatchWalkContinues a new round goes
// on after the last rank of the round before it. Under dispatchWalkFromStart it
// starts at rank 0 again and passes over the members already asked. A Builder
// that does not know the field walks by the first rule and states nothing.
const (
	dispatchWalkUnstated  uint32 = 0
	dispatchWalkContinues uint32 = 1
	dispatchWalkFromStart uint32 = 2
)

// fullWalkNoticeBlocks is how far ahead full_walk_height is set, and how close it
// is once it can no longer be moved. It is longer than the longest order lifetime
// and leaves Builders and Workers time to read the height.
const fullWalkNoticeBlocks = uint64(28_800)

// dispatchWalkRule is the rule of an order. fullWalkHeight comes from the current
// parameters, never from those a Session or a Task froze: a Session opened before
// the height was set would otherwise keep the earlier rule for its whole life.
func dispatchWalkRule(fullWalkHeight, earliestSubmitHeight uint64) uint32 {
	if fullWalkHeight != 0 && earliestSubmitHeight >= fullWalkHeight {
		return dispatchWalkFromStart
	}
	return dispatchWalkContinues
}

// currentFullWalkHeight reads the height for a caller whose own parameters may be
// frozen ones.
func (k Keeper) currentFullWalkHeight(ctx context.Context) (uint64, error) {
	params, err := k.Params.Get(withoutGas(ctx))
	return params.Dispatch.FullWalkHeight, err
}

// checkFullWalkHeight lets governance set, move or clear the height only with
// notice, so that no order is walked under one rule and judged under the other.
func checkFullWalkHeight(current, next, height uint64) error {
	if next == current {
		return nil
	}
	if current != 0 && current <= height+fullWalkNoticeBlocks {
		return errorsmod.Wrapf(types.ErrTaskParamsRuntimeImmutable, "dispatch.full_walk_height %d is reached or less than %d blocks ahead", current, fullWalkNoticeBlocks+1)
	}
	if next != 0 && next < height+fullWalkNoticeBlocks {
		return errorsmod.Wrapf(types.ErrInvariantBroken, "dispatch.full_walk_height must be at least %d blocks ahead", fullWalkNoticeBlocks)
	}
	return nil
}

// validateDispatchWalk checks that the Builder signed the rule its order is
// under. Under dispatchWalkFromStart a round also ends at its first voided or
// revoked attempt.
func validateDispatchWalk(record *types.DispatchRecordV1, rule uint32) error {
	if record.WalkRule != rule && (rule != dispatchWalkContinues || record.WalkRule != dispatchWalkUnstated) {
		return fmt.Errorf("record states walk rule %d, the order is under rule %d", record.WalkRule, rule)
	}
	if rule != dispatchWalkFromStart {
		return nil
	}
	for _, round := range record.Rounds {
		for _, attempt := range round.Attempts[:len(round.Attempts)-1] {
			if attempt.Outcome == types.DispatchAttemptOutcomeV1_DISPATCH_ATTEMPT_OUTCOME_V1_VOIDED || attempt.Outcome == types.DispatchAttemptOutcomeV1_DISPATCH_ATTEMPT_OUTCOME_V1_REVOKED {
				return fmt.Errorf("a round goes on after a voided attempt")
			}
		}
	}
	return nil
}
