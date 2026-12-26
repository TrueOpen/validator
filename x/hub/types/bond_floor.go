package types

import (
	"fmt"
	"sort"

	shared "github.com/TrueOpen/node/x/shared/types"
)

// AddBondFloorSnapshots adds a row for each tier whose floor held reaches and
// that has no row yet. Existing rows never change.
func AddBondFloorSnapshots(rows []BondFloorSnapshotV1, floors []WorkerBondFloorV1, held, height uint64) ([]BondFloorSnapshotV1, error) {
	added := false
	for _, floor := range floors {
		amount, err := shared.ParseAmount(floor.MinBond)
		if err != nil {
			return nil, fmt.Errorf("worker bond floor of tier %d: %w", floor.ResourceTier, err)
		}
		if amount == 0 || held < amount || height == 0 || hasBondFloorSnapshot(rows, floor.ResourceTier) {
			continue
		}
		if !added {
			rows, added = append([]BondFloorSnapshotV1(nil), rows...), true
		}
		rows = append(rows, BondFloorSnapshotV1{ResourceTier: floor.ResourceTier, MinBond: floor.MinBond, SnapshotHeight: height})
	}
	if added {
		sort.Slice(rows, func(i, j int) bool { return rows[i].ResourceTier < rows[j].ResourceTier })
	}
	return rows, nil
}

func hasBondFloorSnapshot(rows []BondFloorSnapshotV1, tier uint32) bool {
	for _, row := range rows {
		if row.ResourceTier == tier {
			return true
		}
	}
	return false
}

func validateBondFloorSnapshots(rows []BondFloorSnapshotV1) error {
	for index, row := range rows {
		if amount, err := shared.ParseAmount(row.MinBond); err != nil || amount == 0 || row.SnapshotHeight == 0 {
			return fmt.Errorf("bond floor snapshot of tier %d is incomplete", row.ResourceTier)
		}
		if index > 0 && rows[index-1].ResourceTier >= row.ResourceTier {
			return fmt.Errorf("bond floor snapshots must ascend by tier")
		}
	}
	return nil
}

// BondFloorFor is the bond floor of a tier for the operator of this snapshot:
// the floor in force, or the one it joined under when that is lower.
func (s ServiceBondSnapshot) BondFloorFor(terms WorkerQuotaTerms, tier uint32) uint64 {
	floor := terms.BondFloor(tier)
	for _, row := range s.BondFloorSnapshots {
		if row.ResourceTier != tier {
			continue
		}
		if joined, err := shared.ParseAmount(row.MinBond); err == nil {
			floor = min(floor, joined)
		}
	}
	return floor
}
