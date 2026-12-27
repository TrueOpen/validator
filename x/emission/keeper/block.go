package keeper

import (
	"context"

	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/emission/types"
	"github.com/TrueOpen/node/x/shared/modulekit"
)

// BeginBlocker does nothing on a chain without the native token.
func (k Keeper) BeginBlocker(ctx context.Context) error {
	if !k.Enabled(ctx) {
		return nil
	}
	modulekit.RunSteps(ctx, []modulekit.Step{
		{Name: "sample model gates", Run: k.sampleModelGates},
		{Name: "close days", Run: k.closeDays},
		{Name: "process rewards", Run: k.processRewards},
		{Name: "prune eligibility", Run: k.pruneEligibility},
	}, func(ctx context.Context, step string, err error) {
		sdk.UnwrapSDKContext(ctx).Logger().Error("block step failed", "module", types.ModuleName, "step", step, "err", err)
	})
	return nil
}
