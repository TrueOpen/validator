package keeper

import (
	"context"
	"fmt"

	"cosmossdk.io/collections"

	"github.com/TrueOpen/node/x/emission/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// setNew writes a row of a genesis file and refuses a second one with its key.
func setNew[K, V any](ctx context.Context, list string, rows collections.Map[K, V], key K, value V) error {
	if exists, err := rows.Has(ctx, key); err != nil {
		return err
	} else if exists {
		return fmt.Errorf("%s: duplicate key", list)
	}
	return rows.Set(ctx, key, value)
}

func (s EligibilityStore) importEligibility(ctx context.Context, gs types.GenesisState) error {
	for _, row := range gs.DayDispatchFlows {
		amount, err := shared.ParseAmount(row.Amount)
		if err != nil {
			return err
		}
		if err := s.addWorkerDayFlow(ctx, row.Day, row.WorkerAddress, modelKey(row.ModelId, row.ProfileVersion), 0, amount); err != nil {
			return err
		}
	}
	for _, row := range gs.NodeWeightShares {
		key := collections.Join3(row.Day, row.WorkerAddress, modelKey(row.ModelId, row.ProfileVersion))
		if err := setNew(ctx, "node_weight_shares", s.WorkerShares, key, row.SharePpb); err != nil {
			return err
		}
	}
	for _, row := range gs.DayModelPoolWeights {
		key := collections.Join(row.Day, modelKey(row.ModelId, row.ProfileVersion))
		if err := setNew(ctx, "day_model_pool_weights", s.ShareTotals, key, row.TotalWeight); err != nil {
			return err
		}
	}
	for _, row := range gs.NodeDayBonds {
		bond, err := shared.ParseAmount(row.Bond)
		if err != nil {
			return err
		}
		if err := setNew(ctx, "node_day_bonds", s.WorkerBonds, collections.Join(row.Day, row.WorkerAddress), bond); err != nil {
			return err
		}
	}
	for _, row := range gs.DayNodeQuotas {
		if err := setNew(ctx, "day_node_quotas", s.DayQuotaBps, row.Day, row.ValueBpsOfBond); err != nil {
			return err
		}
	}
	return nil
}

func (s EligibilityStore) exportEligibility(ctx context.Context, gs *types.GenesisState) error {
	if err := s.WorkerShares.Walk(ctx, nil, func(key workerShareKey, share uint64) (bool, error) {
		gs.NodeWeightShares = append(gs.NodeWeightShares, types.NodeWeightShare{
			Day: key.K1(), WorkerAddress: key.K2(), ModelId: key.K3().K1(), ProfileVersion: key.K3().K2(), SharePpb: share,
		})
		return false, nil
	}); err != nil {
		return err
	}
	if err := s.ShareTotals.Walk(ctx, nil, func(key collections.Pair[uint64, ModelKey], total uint64) (bool, error) {
		gs.DayModelPoolWeights = append(gs.DayModelPoolWeights, types.DayModelPoolWeight{
			Day: key.K1(), ModelId: key.K2().K1(), ProfileVersion: key.K2().K2(), TotalWeight: total,
		})
		return false, nil
	}); err != nil {
		return err
	}
	if err := s.WorkerBonds.Walk(ctx, nil, func(key collections.Pair[uint64, string], bond uint64) (bool, error) {
		gs.NodeDayBonds = append(gs.NodeDayBonds, types.NodeDayBond{Day: key.K1(), WorkerAddress: key.K2(), Bond: shared.NewAmount(bond)})
		return false, nil
	}); err != nil {
		return err
	}
	return s.DayQuotaBps.Walk(ctx, nil, func(day uint64, bps uint32) (bool, error) {
		gs.DayNodeQuotas = append(gs.DayNodeQuotas, types.DayNodeQuota{Day: day, ValueBpsOfBond: bps})
		return false, nil
	})
}
