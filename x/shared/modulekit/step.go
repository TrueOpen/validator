package modulekit

import (
	"context"
	"fmt"

	sdk "github.com/cosmos/cosmos-sdk/types"
)

// Step is one piece of a module's block work.
type Step struct {
	Name string
	Run  func(context.Context) error
}

// RunSteps runs the steps in order, each in its own cache context. A step that
// returns an error or panics leaves no writes and no events, is reported to
// onFailure, and never stops the chain or the steps after it.
func RunSteps(ctx context.Context, steps []Step, onFailure func(ctx context.Context, step string, err error)) {
	for _, step := range steps {
		if err := runStep(ctx, step); err != nil {
			onFailure(ctx, step.Name, err)
		}
	}
}

func runStep(ctx context.Context, step Step) (err error) {
	cacheCtx, write := sdk.UnwrapSDKContext(ctx).CacheContext()
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("panic: %v", recovered)
		}
	}()
	if err := step.Run(cacheCtx); err != nil {
		return err
	}
	write()
	return nil
}
