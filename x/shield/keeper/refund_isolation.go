package keeper

import (
	"bytes"
	"context"
	"errors"
	"math"
	"strconv"

	"cosmossdk.io/collections"
	collcodec "cosmossdk.io/collections/codec"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/shared/blockstep"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/shield/types"
)

// A queued refund that cannot be turned into a note stays in PendingRefunds with
// its amount still counted, and the refunds behind it go on. It is tried again
// after refundRetryBlocks, doubled every time, and no more after
// maxRefundAttempts, until ReleaseRefundHolds.
const (
	maxRefundAttempts = 5
	refundRetryBlocks = uint64(7200)
	// maxHeldRefundsScanned bounds how many held refunds one block passes over.
	maxHeldRefundsScanned = 1000
	// A tree failure that lasts is reported in its first block and then once in
	// this many.
	refundFailureReportInterval = 600

	EventTypeShieldRefundDeferred = "shield_refund_deferred"
)

var refundHoldCodec = collcodec.KeyToValueCodec(collections.PairKeyCodec(collections.Uint64Key, collections.Uint64Key))

// nextRefundBatch returns the first refunds that are not held, at most limit,
// with their leaves. It holds the ones that have no valid leaf.
func (k Keeper) nextRefundBatch(ctx context.Context, height, limit uint64) ([]types.ShieldPendingRefundV1, []leafInsertItem, error) {
	type failure struct {
		queueID, attempts uint64
		cause             error
	}
	var (
		batch    []types.ShieldPendingRefundV1
		items    []leafInsertItem
		failures []failure
	)
	iter, err := k.PendingRefunds.Iterate(ctx, nil)
	if err != nil {
		return nil, nil, err
	}
	defer iter.Close()
	for held := 0; iter.Valid() && uint64(len(batch)+len(failures)) < limit && held <= maxHeldRefundsScanned; iter.Next() {
		queueID, err := iter.Key()
		if err != nil {
			return nil, nil, err
		}
		hold, err := k.RefundHolds.Get(ctx, queueID)
		if err != nil && !errors.Is(err, collections.ErrNotFound) {
			return nil, nil, err
		}
		if err == nil && hold.K2() > height {
			held++
			continue
		}
		var (
			refund types.ShieldPendingRefundV1
			item   leafInsertItem
		)
		if err := blockstep.Run(ctx, func(ctx context.Context) (err error) {
			if refund, err = iter.Value(); err != nil {
				return err
			}
			item, err = refundLeaf(sdk.UnwrapSDKContext(ctx).ChainID(), queueID, refund)
			return err
		}); err != nil {
			failures = append(failures, failure{queueID, hold.K1() + 1, err})
			continue
		}
		batch, items = append(batch, refund), append(items, item)
	}
	for _, failed := range failures {
		retry := uint64(math.MaxUint64)
		if failed.attempts < maxRefundAttempts {
			var overflow bool
			if retry, overflow = shared.CheckedAddUint64(height, refundRetryBlocks<<(failed.attempts-1)); overflow {
				return nil, nil, types.ErrInvariantBroken.Wrap("refund retry height overflow")
			}
		}
		if err := k.RefundHolds.Set(ctx, failed.queueID, collections.Join(failed.attempts, retry)); err != nil {
			return nil, nil, err
		}
		if err := k.reportRefundFailure(ctx, height, strconv.FormatUint(failed.queueID, 10), failed.attempts, retry, failed.cause); err != nil {
			return nil, nil, err
		}
	}
	return batch, items, nil
}

func refundLeaf(chainID string, queueID uint64, refund types.ShieldPendingRefundV1) (leafInsertItem, error) {
	amount, err := shared.ParseAmount(refund.Amount)
	if err != nil || amount == 0 || refund.QueueId != queueID {
		return leafInsertItem{}, types.ErrInvariantBroken.Wrapf("invalid pending refund for queue_id %d", queueID)
	}
	_, salt, err := types.ShieldRefundSaltV1(chainID, refund.SessionId, refund.PayoutSeq)
	if err != nil {
		return leafInsertItem{}, err
	}
	commitment, err := types.DeriveNoteCommitment(amount, refund.RefundOwnerBinding, salt)
	if err != nil {
		return leafInsertItem{}, err
	}
	if err := validateLeafCommitment(commitment); err != nil {
		return leafInsertItem{}, err
	}
	return leafInsertItem{
		commitment:    commitment,
		encryptedMemo: refund.EncryptedMemo,
		provenance: &types.ShieldRefundProvenanceV1{
			SessionId: bytes.Clone(refund.SessionId),
			PayoutSeq: refund.PayoutSeq,
		},
	}, nil
}

// reportRefundFailure counts a failure and announces it. attempts is 0 for one
// that belongs to no single refund: those are announced once per interval.
func (k Keeper) reportRefundFailure(ctx context.Context, height uint64, subject string, attempts, retry uint64, cause error) error {
	previous, err := k.RefundFailures.Get(ctx)
	if errors.Is(err, collections.ErrNotFound) {
		previous, err = collections.Join(uint64(0), uint64(0)), nil
	}
	if err != nil {
		return err
	}
	failures := previous.K1() + 1
	if err := k.RefundFailures.Set(ctx, collections.Join(failures, height)); err != nil {
		return err
	}
	if attempts == 0 && previous.K1() != 0 && previous.K2()+1 >= height && failures%refundFailureReportInterval != 0 {
		return nil
	}
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	sdkCtx.Logger().Error("shield refund put off; it stays queued",
		"refund", subject, "attempts", attempts, "height", height, "retry_height", retry, "failures", failures, "error", cause.Error())
	sdkCtx.EventManager().EmitEvent(sdk.NewEvent(EventTypeShieldRefundDeferred,
		sdk.NewAttribute("refund", subject),
		sdk.NewAttribute("attempts", strconv.FormatUint(attempts, 10)),
		sdk.NewAttribute("height", strconv.FormatUint(height, 10)),
		sdk.NewAttribute("retry_height", strconv.FormatUint(retry, 10)),
		sdk.NewAttribute("stopped", strconv.FormatBool(retry == math.MaxUint64)),
		sdk.NewAttribute("failures", strconv.FormatUint(failures, 10)),
		sdk.NewAttribute("error", cause.Error()),
	))
	return nil
}

// ReleaseRefundHolds makes every held refund due again. The upgrade that fixes
// the cause of a hold calls it.
func (k Keeper) ReleaseRefundHolds(ctx context.Context) error {
	return k.RefundHolds.Clear(ctx, nil)
}
