package keeper

import (
	"context"

	"github.com/TrueOpen/node/x/hub/types"
)

// EconomicsOnForTest runs the check every schema version 4 rule starts with.
func (k Keeper) EconomicsOnForTest(ctx context.Context) (bool, error) {
	_, enabled, err := k.economicsParams(ctx)
	return enabled, err
}

// PutModelStatusForTest moves a model straight to a status through the run-time
// writer, without the rules of who may do it.
func (k Keeper) PutModelStatusForTest(ctx context.Context, modelID []byte, status types.ModelProfileStatus, source types.ModelStatusSource) error {
	model, err := k.GetModel(ctx, modelID)
	if err != nil {
		return err
	}
	model.Status, model.StatusSource = status, source
	return k.setModelState(ctx, model)
}
