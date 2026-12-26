package keeper

import (
	"context"

	sdk "github.com/cosmos/cosmos-sdk/types"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/stakebook/types"
)

// Stand-ins for the parts of this keeper that other files bring: the bootstrap
// book and the voting snapshots. Delete each when the real one arrives; the
// package does not compile with both.

func (k Keeper) ReplaceBootstrapByDeposit(ctx context.Context, holder sdk.AccAddress, role uint32, deposited uint64) (uint64, error) {
	return k.takeStubBootstrap(ctx, holder, role, deposited)
}

func (k Keeper) freezeBootstrap(ctx context.Context, holder sdk.AccAddress, role uint32, amount uint64) (uint64, error) {
	return k.takeStubBootstrap(ctx, holder, role, amount)
}

func (k Keeper) UsableBootstrapOf(ctx context.Context, holder sdk.AccAddress, role uint32) (uint64, error) {
	if host, ok := k.hubKeeper.(*operatorHost); ok && host.expired {
		return 0, nil
	}
	return k.operatorBootstrapHeld(ctx, holder.String(), types.StakeRole(role))
}

func (k Keeper) barFromBootstrap(ctx context.Context, holder sdk.AccAddress, reason string) error {
	if host, ok := k.hubKeeper.(*operatorHost); ok {
		host.barred[holder.String()] = reason
	}
	_, err := k.takeStubBootstrap(ctx, holder, uint32(types.StakeRole_STAKE_ROLE_VALIDATOR), ^uint64(0))
	return err
}

func (k Keeper) takeStubBootstrap(ctx context.Context, holder sdk.AccAddress, role uint32, amount uint64) (uint64, error) {
	if types.StakeRole(role) == types.StakeRole_STAKE_ROLE_GATEWAY {
		row, err := k.GatewayStakes.Get(ctx, holder.String())
		if err != nil {
			return 0, err
		}
		held, _ := shared.ParseAmount(row.Bootstrap)
		used := min(held, amount)
		row.Bootstrap = shared.NewAmount(held - used)
		return used, k.GatewayStakes.Set(ctx, holder.String(), row)
	}
	row, err := k.ValidatorStakes.Get(ctx, holder.String())
	if err != nil {
		return 0, err
	}
	held, _ := shared.ParseAmount(row.SelfBootstrap)
	used := min(held, amount)
	row.SelfBootstrap = shared.NewAmount(held - used)
	return used, k.ValidatorStakes.Set(ctx, holder.String(), row)
}

type stakeReport struct {
	power  uint64
	shares string
}

func (k Keeper) onRealStakeChanged(_ context.Context, holder sdk.AccAddress, source types.VotingPowerSource, validator string, power uint64, shares string) error {
	if host, ok := k.hubKeeper.(*operatorHost); ok {
		host.reports[holder.String()+"/"+source.String()+"/"+validator] = stakeReport{power, shares}
	}
	return nil
}
