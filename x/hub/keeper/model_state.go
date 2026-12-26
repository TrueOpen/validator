package keeper

import (
	"context"
	"fmt"

	"github.com/TrueOpen/node/x/hub/types"
)

// setModelState is the one writer of a model at run time. From schema version 4
// on it also keeps the time the current status began.
func (k Keeper) setModelState(ctx context.Context, state types.ModelState) error {
	if _, enabled, err := k.economicsParams(ctx); err != nil {
		return err
	} else if enabled {
		prior, exists, err := k.loadModel(ctx, state.ModelId)
		if err != nil {
			return err
		}
		if exists && prior.Status == state.Status {
			state.StatusSinceTime = prior.StatusSinceTime
		} else {
			state.StatusSinceTime = blockSeconds(ctx)
		}
	}
	return k.importModelState(ctx, state)
}

// importModelState writes the row as given.
func (k Keeper) importModelState(ctx context.Context, state types.ModelState) error {
	if err := state.Validate(); err != nil {
		return fmt.Errorf("validate model state: %w", err)
	}
	if err := k.Model.Set(ctx, state.ModelId, state); err != nil {
		return fmt.Errorf("set model state: %w", err)
	}
	return nil
}

func (k Keeper) setProfileState(ctx context.Context, state types.ProfileState) error {
	if err := state.Validate(); err != nil {
		return fmt.Errorf("validate profile state: %w", err)
	}
	if err := k.Profile.Set(ctx, types.NewProfileStateKey(state.ModelId, state.ProfileVersion), state); err != nil {
		return fmt.Errorf("set profile state: %w", err)
	}
	return nil
}
