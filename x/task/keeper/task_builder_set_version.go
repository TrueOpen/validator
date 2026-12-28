package keeper

import (
	"bytes"
	"context"
	"errors"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/task/types"
)

// keepTaskBuilderSetVersion stores the version of a task's Builder set with the
// task, for its terminal summary.
func (k Keeper) keepTaskBuilderSetVersion(ctx context.Context, taskKey types.TaskKey, selection types.TaskBuilderSelectionState) error {
	set, err := k.hubKeeper.GetBuilderSetByID(sdk.UnwrapSDKContext(ctx), selection.BuilderSetId)
	if err != nil || !bytes.Equal(set.BuilderSetHash, selection.BuilderSetHash) {
		// Informational only. The summary has version 0 then.
		return nil
	}
	return k.TaskBuilderSetVersion.Set(ctx, taskKey, set.BuilderSetVersion)
}

// taskBuilderSetVersion returns the version kept with the task, or else the one
// the hub has. It is 0 if neither has it: the id and hash in the summary identify
// the set.
func (k Keeper) taskBuilderSetVersion(ctx context.Context, taskKey types.TaskKey, selection types.TaskBuilderSelectionState) (uint64, error) {
	version, err := k.TaskBuilderSetVersion.Get(ctx, taskKey)
	if err == nil || !errors.Is(err, collections.ErrNotFound) {
		return version, err
	}
	if err := k.keepTaskBuilderSetVersion(ctx, taskKey, selection); err != nil {
		return 0, err
	}
	version, err = k.TaskBuilderSetVersion.Get(ctx, taskKey)
	if errors.Is(err, collections.ErrNotFound) {
		return 0, nil
	}
	return version, err
}
