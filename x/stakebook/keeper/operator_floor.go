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
// A genesis file that is written by hand must list the line of every operator that
// is to keep it: import adds no rows of its own.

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

func (s OperatorStore) importFloors(ctx context.Context, rows []types.OperatorFloor) error {
	for i, row := range rows {
		if row.Role != types.StakeRole_STAKE_ROLE_GATEWAY && row.Role != types.StakeRole_STAKE_ROLE_VALIDATOR {
			return types.ErrOperatorBook.Wrapf("operator_floors[%d]: role %d has no threshold", i, row.Role)
		}
		floor, err := shared.ParseAmount(row.Amount)
		if err != nil {
			return types.ErrOperatorBook.Wrapf("operator_floors[%d]: %v", i, err)
		}
		key := collections.Join(row.Address, uint32(row.Role))
		if found, err := s.OperatorFloors.Has(ctx, key); err != nil {
			return err
		} else if found {
			return types.ErrOperatorBook.Wrapf("operator_floors[%d]: duplicate row", i)
		}
		if err := s.OperatorFloors.Set(ctx, key, floor); err != nil {
			return err
		}
	}
	return nil
}

func (s OperatorStore) exportFloors(ctx context.Context) (rows []types.OperatorFloor, err error) {
	err = s.OperatorFloors.Walk(ctx, nil, func(key roleKey, floor uint64) (bool, error) {
		rows = append(rows, types.OperatorFloor{Address: key.K1(), Role: types.StakeRole(key.K2()), Amount: shared.NewAmount(floor)})
		return false, nil
	})
	return rows, err
}
