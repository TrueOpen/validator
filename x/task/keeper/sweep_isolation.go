package keeper

import (
	"context"
	"math"
	"strconv"

	"cosmossdk.io/collections"
	collcodec "cosmossdk.io/collections/codec"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/task/types"
)

// The part of the row isolation of v0.6.19 that an upgrade step needs to hold a
// record it cannot use. Names, keys and values are those of v0.6.19, which takes
// the rows over. Nothing here is written while every record can be used.

const EventTypeSweepRowHeld = "task_sweep_row_held"

type (
	sweepRowHoldKey = collections.Pair[string, []byte]
	uint64Pair      = collections.Pair[uint64, uint64]
)

type sweepIsolationStores struct {
	// RowHolds is (index name, index key) -> (attempts, retry height).
	RowHolds collections.Map[sweepRowHoldKey, uint64Pair]
	// FailureCounts is index name -> (failures, height of the last).
	FailureCounts collections.Map[string, uint64Pair]
}

var (
	sweepHoldKeyCodec   = collections.PairKeyCodec(collections.StringKey, collections.BytesKey)
	sweepHoldValueCodec = collcodec.KeyToValueCodec(collections.PairKeyCodec(collections.Uint64Key, collections.Uint64Key))
)

func newSweepIsolationStores(sb *collections.SchemaBuilder) sweepIsolationStores {
	return sweepIsolationStores{
		RowHolds: collections.NewMap(sb, types.SweepRowHoldsKey, "sweep_row_holds",
			sweepHoldKeyCodec, sweepHoldValueCodec),
		FailureCounts: collections.NewMap(sb, types.SweepFailureCountsKey, "sweep_failure_counts", collections.StringKey, sweepHoldValueCodec),
	}
}

func encodeSweepKey[K, V any](index collections.Map[K, V], key K) ([]byte, error) {
	keyCodec := index.KeyCodec()
	raw := make([]byte, keyCodec.Size(key))
	_, err := keyCodec.Encode(raw, key)
	return raw, err
}

// reportSweepRow counts, logs and announces a row that failed and was put off.
// attempts is 0 for an index that moves the row and does not count its attempts;
// retry is 0 for a row whose own queue decides when it comes back.
func (k Keeper) reportSweepRow(ctx context.Context, index, key string, attempts, height, retry uint64, cause error) error {
	failures, _, err := k.countSweepFailure(ctx, index, height)
	if err != nil {
		return err
	}
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	sdkCtx.Logger().Error("a due row failed and was put off so that the block can proceed",
		"index", index, "key", key, "attempts", attempts, "height", height, "retry_height", retry,
		"stopped", retry == math.MaxUint64, "index_failures", failures, "error", cause.Error())
	sdkCtx.EventManager().EmitEvent(sdk.NewEvent(EventTypeSweepRowHeld,
		sdk.NewAttribute("index", index),
		sdk.NewAttribute("key", key),
		sdk.NewAttribute("attempts", strconv.FormatUint(attempts, 10)),
		sdk.NewAttribute("height", strconv.FormatUint(height, 10)),
		sdk.NewAttribute("retry_height", strconv.FormatUint(retry, 10)),
		sdk.NewAttribute("stopped", strconv.FormatBool(retry == math.MaxUint64)),
		sdk.NewAttribute("index_failures", strconv.FormatUint(failures, 10)),
		sdk.NewAttribute("error", cause.Error()),
	))
	return nil
}

// countSweepFailure returns the failures of name so far and whether the one at
// height does not follow one in the block before.
func (k Keeper) countSweepFailure(ctx context.Context, name string, height uint64) (failures uint64, first bool, err error) {
	previous, err := k.Sweep.FailureCounts.Get(ctx, name)
	if errIsNotFound(err) {
		previous, err = collections.Join(uint64(0), uint64(0)), nil
	}
	if err != nil {
		return 0, false, err
	}
	failures = previous.K1() + 1
	return failures, previous.K1() == 0 || previous.K2()+1 < height,
		k.Sweep.FailureCounts.Set(ctx, name, collections.Join(failures, height))
}
