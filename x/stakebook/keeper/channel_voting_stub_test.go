package keeper

import (
	"context"
	"fmt"

	sdk "github.com/cosmos/cosmos-sdk/types"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/stakebook/types"
)

// Stand-ins for the voting snapshots. Delete this file when the real methods
// arrive; the package does not compile with both, and the tests need no change.

func (k Keeper) onRealStakeChanged(_ context.Context, holder sdk.AccAddress, source types.VotingPowerSource, validator string, power uint64, shares string) error {
	host, ok := k.hubKeeper.(*fakeHost)
	if !ok {
		return nil
	}
	if source != types.VotingPowerSource_VOTING_POWER_SOURCE_CHANNEL || validator != "" || shares != "" {
		return fmt.Errorf("unexpected source %s, validator %q, shares %q", source, validator, shares)
	}
	if host.power[holder.String()] == power {
		return fmt.Errorf("the real stake of %s did not change", holder)
	}
	host.power[holder.String()] = power
	return nil
}

func (k Keeper) CheckVotingPower(ctx context.Context) error {
	host := k.hubKeeper.(*fakeHost)
	staked := map[string]uint64{}
	if err := k.ChannelStakes.Walk(ctx, nil, func(channel string, stake types.ChannelStake) (bool, error) {
		holder, err := k.addressCodec.StringToBytes(channel)
		if err != nil {
			return true, err
		}
		staked[sdk.AccAddress(holder).String()], err = shared.ParseAmount(stake.Real)
		return err != nil, err
	}); err != nil {
		return err
	}
	for holder, power := range host.power {
		if staked[holder] != power {
			return fmt.Errorf("%s: recorded %d, staked %d", holder, power, staked[holder])
		}
	}
	for holder, real := range staked {
		if host.power[holder] != real {
			return fmt.Errorf("%s: recorded %d, staked %d", holder, host.power[holder], real)
		}
	}
	return nil
}
