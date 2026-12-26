package keeper

import (
	"context"
	"errors"

	"cosmossdk.io/collections"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/stakebook/types"
)

// Raising the operator threshold does not reach back. A gateway or validator
// that met the threshold keeps the line it met, for as long as its own stake
// stays at or above that line. While that line is below the current threshold
// the operator can add stake or take out all of it, but not a part.
//
// GatewayStake and ValidatorStake have no field for the line, so OperatorFloors
// is not exported. An imported chain starts from the current threshold: an
// operator that was below it has to meet it.

// noteOperatorFloor brings the line of an operator up to date with its stake.
// Whoever writes a stake row without saveGateway or saveValidator calls it.
func (k Keeper) noteOperatorFloor(ctx context.Context, address string, role types.StakeRole, real, bootstrap uint64) error {
	params, err := k.Params.Get(ctx)
	if err != nil {
		return err
	}
	line, err := operatorThreshold(params)
	if err != nil {
		return err
	}
	stake, err := sumUnits(real, bootstrap)
	if err != nil {
		return err
	}
	key := collections.Join(address, uint32(role))
	floor, found, err := k.operatorFloor(ctx, address, role)
	if err != nil {
		return err
	}
	if found {
		line = min(line, floor)
	}
	switch {
	case stake == 0 || stake < line:
		if !found {
			return nil
		}
		return k.OperatorFloors.Remove(ctx, key)
	case found && line == floor:
		return nil
	}
	return k.OperatorFloors.Set(ctx, key, line)
}

func (s OperatorStore) operatorFloor(ctx context.Context, address string, role types.StakeRole) (uint64, bool, error) {
	floor, err := s.OperatorFloors.Get(ctx, collections.Join(address, uint32(role)))
	if errors.Is(err, collections.ErrNotFound) {
		return 0, false, nil
	}
	return floor, err == nil, err
}

// meetsThreshold compares the own stake, bootstrap funds included, with the
// current threshold or the lower line the operator met before it was raised.
func (k Keeper) meetsThreshold(ctx context.Context, address string, role types.StakeRole, real, bootstrap uint64) (bool, error) {
	params, err := k.Params.Get(ctx)
	if err != nil {
		return false, err
	}
	threshold, err := operatorThreshold(params)
	if err != nil {
		return false, err
	}
	stake, err := sumUnits(real, bootstrap)
	if err != nil || stake >= threshold {
		return err == nil, err
	}
	floor, found, err := k.operatorFloor(ctx, address, role)
	return found && stake >= floor, err
}

// leaveFloor checks a withdrawal of own real stake that leaves the given rest. An
// operator that goes below the current threshold gives up its earlier line.
func (k Keeper) leaveFloor(ctx context.Context, address string, role types.StakeRole, real, rest, bootstrap uint64) error {
	params, err := k.Params.Get(ctx)
	if err != nil {
		return err
	}
	threshold, err := operatorThreshold(params)
	if err != nil {
		return err
	}
	after, err := sumUnits(rest, bootstrap)
	if err != nil || after >= threshold {
		return err
	}
	before, err := sumUnits(real, bootstrap)
	if err != nil {
		return err
	}
	if before < threshold && rest > 0 {
		kept, err := k.meetsThreshold(ctx, address, role, real, bootstrap)
		if err != nil {
			return err
		}
		if kept {
			return types.ErrOperatorStake.Wrapf("the stake is below the raised threshold of %d uto1; add to it or take out all %d", threshold, real)
		}
	}
	return k.OperatorFloors.Remove(ctx, collections.Join(address, uint32(role)))
}

// importFloors gives every operator at or above the threshold that line.
func (s OperatorStore) importFloors(ctx context.Context, gs types.GenesisState) error {
	threshold, err := operatorThreshold(gs.Params)
	if err != nil {
		return err
	}
	set := func(address string, role types.StakeRole, real, bootstrap shared.Amount) error {
		own, err := shared.ParseAmount(real)
		if err != nil {
			return err
		}
		lent, err := shared.ParseAmount(bootstrap)
		if err != nil {
			return err
		}
		stake, err := sumUnits(own, lent)
		if err != nil || stake == 0 || stake < threshold {
			return err
		}
		return s.OperatorFloors.Set(ctx, collections.Join(address, uint32(role)), threshold)
	}
	for _, row := range gs.GatewayStakes {
		if err := set(row.GatewayAddress, types.StakeRole_STAKE_ROLE_GATEWAY, row.Real, row.Bootstrap); err != nil {
			return err
		}
	}
	for _, row := range gs.ValidatorStakes {
		if err := set(row.ValidatorAddress, types.StakeRole_STAKE_ROLE_VALIDATOR, row.SelfReal, row.SelfBootstrap); err != nil {
			return err
		}
	}
	return nil
}
