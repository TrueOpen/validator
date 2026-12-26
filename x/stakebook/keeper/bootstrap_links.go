package keeper

import (
	"context"
	"errors"

	"cosmossdk.io/collections"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/stakebook/types"
)

// setChannelBootstrap writes the bootstrap part of a channel's stake. The change
// that brings the channel quota replaces it with one that also follows the quota.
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

// noteSlotFloor brings the threshold line of a gateway or validator up to date
// after its bootstrap funds changed. A replacement calls it only once the real
// stake is booked too: in between, the operator looks poorer than it is and
// would lose the line for good.
func (k Keeper) noteSlotFloor(ctx context.Context, slot types.BootstrapSlot) error {
	switch slot.Role {
	case types.StakeRole_STAKE_ROLE_GATEWAY:
		book, err := k.loadGateway(ctx, slot.Address)
		if err != nil {
			return err
		}
		return k.noteOperatorFloor(ctx, slot.Address, slot.Role, book.real, book.bootstrap)
	case types.StakeRole_STAKE_ROLE_VALIDATOR:
		book, _, err := k.loadValidator(ctx, slot.Address)
		if err != nil {
			return err
		}
		return k.noteOperatorFloor(ctx, slot.Address, slot.Role, book.real, book.bootstrap)
	}
	return nil
}
