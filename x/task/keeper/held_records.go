package keeper

import (
	"context"
	"fmt"

	"cosmossdk.io/collections"
	storetypes "cosmossdk.io/store/types"

	"github.com/TrueOpen/node/x/task/types"
)

// heldRecordKey finds the collection and raw key of one record.
type heldRecordKey struct {
	collection string
	raw        []byte
}

// SetHeldRecordsAside removes from ctx what the held rows leave behind: the
// records of a held session, task or ticket that cannot be read, and a held
// index row whose record does not exist. It returns their names. A consistency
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
	var rows []heldRow
	if err := k.Sweep.RowHolds.Walk(ctx, nil, func(key sweepRowHoldKey, _ uint64Pair) (bool, error) {
		index, found := collectionByName[key.K1()]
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
	if len(hasRecord) == 0 {
		return nil, nil
	}

	store := k.storeService.OpenKVStore(ctx)
	var aside []heldRecordKey
	for _, collection := range k.Schema.ListCollections() {
		if working[collection.GetName()] || collection.ValueCodec().ValueType() == (collections.NoValue{}).ValueType() {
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

func (k Keeper) recordIsReadable(collection collections.Collection, value []byte) bool {
	if collection.GetName() == k.Stream.GetName() {
		stored, err := k.Stream.ValueCodec().Decode(value)
		if err != nil {
			return false
		}
		_, err = k.ProjectStreamStore(stored)
		return err == nil
	}
	_, err := collection.ValueCodec().Decode(value)
	return err == nil
}
