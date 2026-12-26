package modulekit

import (
	"context"

	"github.com/TrueOpen/node/internal/blockstep"
)

// Step is one piece of a module's block work.
type Step struct {
	Name string
	Run  func(context.Context) error
}

// RunSteps runs the steps in order, each through blockstep.Run. A step that fails
// leaves no writes and no events, is reported to onFailure and does not stop the
// steps after it. A panic that may be a fault of this node alone is passed on.
func RunSteps(ctx context.Context, steps []Step, onFailure func(ctx context.Context, step string, err error)) {
	for _, step := range steps {
		if err := blockstep.Run(ctx, step.Run); err != nil {
			onFailure(ctx, step.Name, err)
		}
	}
}
