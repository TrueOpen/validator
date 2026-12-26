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
// the operator files, which declare the same methods, so the sides do not
// compile together until this file is deleted: setChannelBootstrap there also
// follows the quota, addOperatorStake the voting power, and meetsThreshold the
// lower line of a holder that joined before a raise.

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

// meetsThreshold compares the own stake of a gateway or validator with the
// threshold for new work.
func (k Keeper) meetsThreshold(ctx context.Context, _ string, _ types.StakeRole, real, bootstrap uint64) (bool, error) {
	params, err := k.Params.Get(ctx)
	if err != nil {
		return false, err
	}
	average, err := shared.ParseAmount(params.SingleCardAverageBond)
	if err != nil {
		return false, err
	}
	if real > math.MaxUint64-bootstrap {
		return false, types.ErrBootstrapBook.Wrap("the stake overflows")
	}
	return real+bootstrap >= shared.SaturatingMulUint64(average, uint64(params.OperatorThresholdMultiple)), nil
}
