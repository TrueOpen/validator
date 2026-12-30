package keeper

import (
	"context"
)

// MigratePreviousKeyEnding fills previous_key_revoked in the rows written
// before the field existed. A Builder's previous key is recorded as revoked; a
// Cortex node's is when its retirement height is not an epoch start, where an
// ordinary rotation retires a key.
func (k Keeper) MigratePreviousKeyEnding(ctx context.Context) error {
	length, err := k.epochLengthBlocks(ctx)
	if err != nil {
		return err
	}
	builders, err := k.exportBuilders(ctx)
	if err != nil {
		return err
	}
	for _, state := range builders {
		if state.GetPreviousServiceAuthorizationNonce() == 0 || state.PreviousKeyRevoked {
			continue
		}
		state.PreviousKeyRevoked = true
		if err := k.StoreBuilder(ctx, state.BuilderAddress, state); err != nil {
			return err
		}
	}
	nodes, err := k.exportCortexNodes(ctx)
	if err != nil {
		return err
	}
	for _, state := range nodes {
		if state.GetPreviousServiceAuthorizationNonce() == 0 || state.PreviousKeyRevoked {
			continue
		}
		retired := state.GetPreviousRetiredHeight()
		start, _, err := epochHeightRange(epochForHeight(retired, length), length)
		if err != nil {
			return err
		}
		if start == retired {
			continue
		}
		state.PreviousKeyRevoked = true
		if err := k.StoreCortexNode(ctx, state.OperatorAddress, state); err != nil {
			return err
		}
	}
	return nil
}
