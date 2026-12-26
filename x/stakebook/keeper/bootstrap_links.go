package keeper

import (
	"context"
	"errors"
	"math"

	"cosmossdk.io/collections"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/stakebook/types"
)

// This file is where the bootstrap book meets the stakes of channels, gateways and
// validators. Those are written at the same time in channel_stake.go and
// operator_stake.go, which declare the same methods, so the two sides do not
// compile together until one of each pair is gone. Keep setChannelBootstrap of
// channel_stake.go, which also follows the quota, and addOperatorStake of
// operator_stake.go, which also follows the voting power. Keep
// replaceBootstrapByDeposit of this file.

// setChannelBootstrap writes the bootstrap part of a channel's stake.
func (k Keeper) setChannelBootstrap(ctx context.Context, channel string, amount uint64) error {
	row, err := k.ChannelStakes.Get(ctx, channel)
	if errors.Is(err, collections.ErrNotFound) {
		row, err = types.ChannelStake{ChannelAddress: channel, Real: shared.NewAmount(0)}, nil
	}
	if err != nil {
		return err
	}
	row.Bootstrap = shared.NewAmount(amount)
	return k.ChannelStakes.Set(ctx, channel, row)
}

// addOperatorStake books coins that are already in the module account as the own
// stake of a gateway or validator that has a stake row.
func (k Keeper) addOperatorStake(ctx context.Context, address string, role types.StakeRole, amount uint64) (real, bootstrap uint64, err error) {
	add := func(own *shared.Amount, lent shared.Amount) error {
		if real, err = shared.ParseAmount(*own); err != nil {
			return err
		}
		if real > math.MaxUint64-amount {
			return types.ErrBootstrapBook.Wrap("the stake overflows")
		}
		real += amount
		*own = shared.NewAmount(real)
		bootstrap, err = shared.ParseAmount(lent)
		return err
	}
	if role == types.StakeRole_STAKE_ROLE_GATEWAY {
		row, err := k.GatewayStakes.Get(ctx, address)
		if err != nil {
			return 0, 0, err
		}
		if err := add(&row.Real, row.Bootstrap); err != nil {
			return 0, 0, err
		}
		return real, bootstrap, k.GatewayStakes.Set(ctx, address, row)
	}
	row, err := k.ValidatorStakes.Get(ctx, address)
	if err != nil {
		return 0, 0, err
	}
	if err := add(&row.SelfReal, row.SelfBootstrap); err != nil {
		return 0, 0, err
	}
	return real, bootstrap, k.ValidatorStakes.Set(ctx, address, row)
}

// replaceBootstrapByDeposit is ReplaceBootstrapByDeposit for the channel stakes.
func (k Keeper) replaceBootstrapByDeposit(ctx context.Context, holder string, role types.StakeRole, deposited uint64) (uint64, error) {
	address, err := k.addressCodec.StringToBytes(holder)
	if err != nil {
		return 0, err
	}
	return k.ReplaceBootstrapByDeposit(ctx, address, uint32(role), deposited)
}
