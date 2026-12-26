package cmd

import (
	"math"
	"testing"

	"cosmossdk.io/collections"
	collcodec "cosmossdk.io/collections/codec"
	"cosmossdk.io/log"
	"cosmossdk.io/store/metrics"
	"cosmossdk.io/store/rootmulti"
	storetypes "cosmossdk.io/store/types"
	dbm "github.com/cosmos/cosmos-db"
	"github.com/cosmos/cosmos-sdk/types/kv"
	"github.com/stretchr/testify/require"

	shieldtypes "github.com/TrueOpen/node/x/shield/types"
	tasktypes "github.com/TrueOpen/node/x/task/types"
)

func TestHeldRowsReport(t *testing.T) {
	pair := collcodec.KeyToValueCodec(collections.PairKeyCodec(collections.Uint64Key, collections.Uint64Key))
	value := func(a, b uint64) []byte {
		raw, err := pair.Encode(collections.Join(a, b))
		require.NoError(t, err)
		return raw
	}
	key := func(prefix, rest []byte) []byte { return append(append([]byte(nil), prefix...), rest...) }
	rows := map[string][]kv.Pair{
		string(tasktypes.SweepRowHoldsKey): {
			{Key: key(tasktypes.SweepRowHoldsKey, append([]byte("withdraw\x00"), 1, 2)), Value: value(2, 700)},
			{Key: key(tasktypes.SweepRowHoldsKey, append([]byte("withdraw\x00"), 3)), Value: value(5, math.MaxUint64)},
		},
		string(shieldtypes.RefundHoldsPrefix): {
			{Key: key(shieldtypes.RefundHoldsPrefix, []byte{0, 0, 0, 0, 0, 0, 0, 9}), Value: value(1, 800)},
		},
		string(tasktypes.SweepFailureCountsKey): {
			{Key: key(tasktypes.SweepFailureCountsKey, []byte("withdraw")), Value: value(7, 90)},
		},
	}
	report, err := readHeldRows(func(_ string, prefix []byte) ([]kv.Pair, error) { return rows[string(prefix)], nil })
	require.NoError(t, err)
	require.Equal(t, heldRowsReport{
		Held: []heldRow{
			{Module: "task", Index: "withdraw", Key: "0102", Attempts: 2, RetryHeight: 700},
			{Module: "task", Index: "withdraw", Key: "03", Attempts: 5, Stopped: true},
			{Module: "shield", Index: "pending_refunds", Key: "9", Attempts: 1, RetryHeight: 800},
		},
		Failures: []failureCount{{"withdraw", 7, 90}},
	}, report)
}

// The rows are decoded from what a store really answers.
func TestDecodePairsReadsASubspaceAnswer(t *testing.T) {
	store := rootmulti.NewStore(dbm.NewMemDB(), log.NewNopLogger(), metrics.NewNoOpMetrics())
	key := storetypes.NewKVStoreKey("task")
	store.MountStoreWithDB(key, storetypes.StoreTypeIAVL, nil)
	require.NoError(t, store.LoadLatestVersion())
	store.GetCommitKVStore(key).Set([]byte("a1"), []byte("one"))
	store.GetCommitKVStore(key).Set([]byte("a2"), []byte("two"))
	store.GetCommitKVStore(key).Set([]byte("b"), []byte("other"))
	store.Commit()
	answer, err := store.Query(&storetypes.RequestQuery{Path: "/task/subspace", Data: []byte("a"), Height: 1})
	require.NoError(t, err)
	pairs, err := decodePairs(answer.Value)
	require.NoError(t, err)
	require.Equal(t, []kv.Pair{{Key: []byte("a1"), Value: []byte("one")}, {Key: []byte("a2"), Value: []byte("two")}}, pairs)
	pairs, err = decodePairs(nil)
	require.NoError(t, err)
	require.Empty(t, pairs)
	_, err = decodePairs([]byte{0x0a, 0x7f})
	require.Error(t, err)
}
