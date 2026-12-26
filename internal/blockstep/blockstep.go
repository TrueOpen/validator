// Package blockstep runs one unit of block work so that its failure stays its
// own: nothing it wrote is kept and the caller decides what happens next.
package blockstep

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"runtime/debug"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
)

// ErrPanic is in every error that was a panic. A caller that writes the reason of
// a failure into the state tests for it, because the text of a panic is not made
// for that.
var ErrPanic = errors.New("panic")

// Run calls step on a cache of ctx and writes the cache only when step
// succeeds. A panic of the step's own code becomes an error.
func Run(ctx context.Context, step func(context.Context) error) error {
	cacheCtx, write := sdk.UnwrapSDKContext(ctx).CacheContext()
	if err := Call(sdk.WrapSDKContext(cacheCtx), step); err != nil {
		return err
	}
	write()
	return nil
}

// Call runs step on ctx itself, which must be a cache the caller drops when Call
// returns an error. Only the panic handling of Run is added.
func Call(ctx context.Context, step func(context.Context) error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = stepPanic(r)
			sdk.UnwrapSDKContext(ctx).Logger().Error("block step panicked", "error", err.Error(), "stack", string(debug.Stack()))
		}
	}()
	return step(ctx)
}

// stepPanic turns a panic that every node meets alike into an error: a runtime
// error, a message, or an integer overflow. It panics again with anything else.
// The gas meter's panics are not failures of the step, and the store reports a
// failed read by panicking with an error: that is a fault of this node alone,
// and skipping the step here would make its state differ from the others'.
func stepPanic(r any) error {
	switch value := r.(type) {
	case runtime.Error:
		return fmt.Errorf("%w: %w", ErrPanic, value)
	case string:
		return fmt.Errorf("%w: %s", ErrPanic, value)
	case error:
		if errors.Is(value, math.ErrIntOverflow) {
			return fmt.Errorf("%w: %w", ErrPanic, value)
		}
	}
	panic(r)
}
