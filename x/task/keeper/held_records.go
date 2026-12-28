package keeper

import (
	"context"
	"encoding/hex"
	"fmt"
	"math"

	"cosmossdk.io/collections"
	storetypes "cosmossdk.io/store/types"
	sdk "github.com/cosmos/cosmos-sdk/types"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	"github.com/TrueOpen/node/x/task/types"
)

// heldRecordKey finds the collection and raw key of one record.
type heldRecordKey struct {
	collection string
	raw        []byte
}

// HoldStageDutyRecords holds the records that a recount of the stage duties
// passed over, in place of those the recount before held. No queue tries them
// again; the next recount does.
func (k Keeper) HoldStageDutyRecords(ctx context.Context, skipped []hubtypes.SkippedRecord) error {
	for _, name := range []string{k.TaskCandidateFact.GetName(), k.TaskStageHandraiseUnion.GetName(), hubtypes.CortexNodeRecords} {
		if err := k.Sweep.RowHolds.Clear(ctx, collections.NewPrefixedPairRange[string, []byte](name)); err != nil {
			return err
		}
	}
	height := uint64(sdk.UnwrapSDKContext(ctx).BlockHeight())
	for _, record := range skipped {
		const attempts, retry = 1, math.MaxUint64
		if err := k.Sweep.RowHolds.Set(ctx, collections.Join(record.Collection, record.Key), collections.Join[uint64, uint64](attempts, retry)); err != nil {
			return err
		}
		if err := k.reportSweepRow(ctx, record.Collection, hex.EncodeToString(record.Key), attempts, height, retry, record.Cause); err != nil {
			return err
		}
	}
	return nil
}

// IsRecordHeld tells whether the record itself is held.
func (k Keeper) IsRecordHeld(ctx context.Context, record hubtypes.SkippedRecord) (bool, error) {
	return k.Sweep.RowHolds.Has(ctx, collections.Join(record.Collection, record.Key))
}

func appendSkipped[K, V any](skipped []hubtypes.SkippedRecord, records collections.Map[K, V], key K, cause error) ([]hubtypes.SkippedRecord, error) {
	raw, err := encodeSweepKey(records, key)
	return append(skipped, hubtypes.SkippedRecord{Collection: records.GetName(), Key: raw, Cause: cause}), err
}

// SetHeldRecordsAside removes from ctx what the held rows leave behind: a held
// record that cannot be read, the records of a held session, task or ticket that
// cannot be read, and a held index row whose record does not exist. It returns their names. A consistency
// check that passes afterwards has found nothing else.
//
// ctx must be a cache that is thrown away.
func (k Keeper) SetHeldRecordsAside(ctx context.Context) ([]string, error) {
	// hasRecord is, per identifier of a held row, whether a record of it can be read.
	hasRecord := make(map[[types.Hash32Len]byte]bool)
	collectionByName := make(map[string]collections.Collection)
	working := map[string]bool{
		k.Sweep.RowHolds.GetName(): true, k.Sweep.FailureCounts.GetName(): true,
		k.Sweep.ScanCursors.GetName(): true, k.Sweep.FailedRetries.GetName(): true,
	}
	for _, collection := range k.Schema.ListCollections() {
		collectionByName[collection.GetName()] = collection
	}

	type heldRow struct {
		heldRecordKey
		id [types.Hash32Len]byte
	}
	var (
		rows    []heldRow
		records []heldRecordKey
	)
	if err := k.Sweep.RowHolds.Walk(ctx, nil, func(key sweepRowHoldKey, _ uint64Pair) (bool, error) {
		index, found := collectionByName[key.K1()]
		if found && !isIndex(index) {
			records = append(records, heldRecordKey{key.K1(), append(append([]byte(nil), index.GetPrefix()...), key.K2()...)})
			return false, nil
		}
		// Every index with an identifier starts with the height of the row.
		const heightLen = 8
		if !found || len(key.K2()) < heightLen+types.Hash32Len {
			return false, nil
		}
		raw := append(append([]byte(nil), index.GetPrefix()...), key.K2()...)
		first := [types.Hash32Len]byte(key.K2()[heightLen:])
		last := [types.Hash32Len]byte(key.K2()[len(key.K2())-types.Hash32Len:])
		hasRecord[first], hasRecord[last] = false, false
		if first == last {
			rows = append(rows, heldRow{heldRecordKey{key.K1(), raw}, first})
		}
		return false, nil
	}); err != nil {
		return nil, err
	}
	if err := k.Sweep.UnrefundedTasks.Walk(ctx, nil, func(key types.DeadlineIndexKey) (bool, error) {
		if len(key.K2()) == types.Hash32Len {
			hasRecord[[types.Hash32Len]byte(key.K2())] = false
		}
		return false, nil
	}); err != nil {
		return nil, err
	}
	store := k.storeService.OpenKVStore(ctx)
	var aside []heldRecordKey
	for _, record := range records {
		value, err := store.Get(record.raw)
		if err != nil {
			return nil, err
		}
		if value == nil || k.recordIsReadable(collectionByName[record.collection], value) {
			continue
		}
		if err := store.Delete(record.raw); err != nil {
			return nil, err
		}
		aside = append(aside, record)
	}
	for _, collection := range k.Schema.ListCollections() {
		if len(hasRecord) == 0 {
			break
		}
		if working[collection.GetName()] || isIndex(collection) {
			continue
		}
		prefix := collection.GetPrefix()
		iter, err := store.Iterator(prefix, storetypes.PrefixEndBytes(prefix))
		if err != nil {
			return nil, err
		}
		for ; iter.Valid(); iter.Next() {
			raw := iter.Key()
			for at := len(prefix); at+types.Hash32Len <= len(raw); at++ {
				id := [types.Hash32Len]byte(raw[at:])
				if _, held := hasRecord[id]; !held {
					continue
				}
				if k.recordIsReadable(collection, iter.Value()) {
					hasRecord[id] = true
				} else {
					aside = append(aside, heldRecordKey{collection.GetName(), append([]byte(nil), raw...)})
				}
				break
			}
		}
		if err := iter.Close(); err != nil {
			return nil, err
		}
	}
	for _, row := range rows {
		if !hasRecord[row.id] {
			aside = append(aside, row.heldRecordKey)
		}
	}

	names := make([]string, 0, len(aside))
	for _, record := range aside {
		if err := store.Delete(record.raw); err != nil {
			return nil, err
		}
		names = append(names, fmt.Sprintf("%s/%x", record.collection, record.raw[len(collectionByName[record.collection].GetPrefix()):]))
	}
	return names, nil
}

// isIndex tells whether the rows of a collection are keys without a record.
func isIndex(collection collections.Collection) bool {
	return collection.ValueCodec().ValueType() == (collections.NoValue{}).ValueType()
}

func (k Keeper) recordIsReadable(collection collections.Collection, value []byte) bool {
	var err error
	switch collection.GetName() {
	case k.Stream.GetName():
		err = readable(k.Stream, value, k.ProjectStreamStore)
	case k.TaskCandidateFact.GetName():
		err = readable(k.TaskCandidateFact, value, k.ProjectTaskCandidateFactStore)
	default:
		_, err = collection.ValueCodec().Decode(value)
	}
	return err == nil
}

func readable[K, V, S any](records collections.Map[K, V], value []byte, project func(V) (S, error)) error {
	stored, err := records.ValueCodec().Decode(value)
	if err == nil {
		_, err = project(stored)
	}
	return err
}
