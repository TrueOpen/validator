package keeper

import (
	"context"

	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/shared/modulekit"
	"github.com/TrueOpen/node/x/stakebook/types"
)

// EndBlocker does nothing on a chain without the native token.
func (k Keeper) EndBlocker(ctx context.Context) error {
	if !k.Enabled(ctx) {
		return nil
	}
	modulekit.RunSteps(ctx, append([]modulekit.Step{
		{Name: "expire bootstrap", Run: k.expireBootstrap},
		{Name: "prune channel usage", Run: k.pruneChannelUsage},
		{Name: "prune voting checkpoints", Run: k.pruneVotingCheckpoints},
	}, append(k.operatorSteps(), modulekit.Step{Name: "activate stake voting", Run: k.activateStakeVoting})...), func(ctx context.Context, step string, err error) {
		sdk.UnwrapSDKContext(ctx).Logger().Error("block step failed", "module", types.ModuleName, "step", step, "err", err)
	})
	return nil
}
