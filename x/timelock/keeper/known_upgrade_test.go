package keeper

import (
	"context"
	"testing"

	upgradetypes "cosmossdk.io/x/upgrade/types"
	"github.com/cosmos/cosmos-sdk/types/module"
	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/timelock/types"
)

func TestAnUpgradeTheBinaryHasIsNotQueued(t *testing.T) {
	f := newLane(t, 4)
	keep := func(_ context.Context, _ upgradetypes.Plan, versions module.VersionMap) (module.VersionMap, error) {
		return versions, nil
	}
	require.NoError(t, f.upgrades.ScheduleUpgrade(f.ctx, upgradetypes.Plan{Name: "old", Height: f.ctx.BlockHeight() + 5}))
	f.carryOut()
	f.upgrades.SetUpgradeHandler("known", keep)

	for _, name := range []string{"old", "known"} {
		_, err := f.tryQueue(spend("good", 1), ordinary(name, 1_000_000))
		require.ErrorIs(t, err, types.ErrInvalidOperation, name)
		require.ErrorContains(t, err, "message 1", name)
	}

	// A node that changed its binary early runs the due operation like all others.
	upgrade := f.queue(ordinary("next", 1_000_000))
	f.upgrades.SetUpgradeHandler("next", keep)
	f.advance(48*hour, 100)
	require.Equal(t, executed, f.status(upgrade))
	require.Equal(t, "next", f.plan().Name)
}
