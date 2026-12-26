package keeper

import (
	"bytes"
	"context"
	"errors"
	"strconv"

	"cosmossdk.io/collections"
	collcodec "cosmossdk.io/collections/codec"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/internal/blockstep"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/shield/types"
)

// A queued refund that cannot be turned into a note stays in PendingRefunds with
// its amount still counted, and the refunds behind it go on. It is tried again
// for as long as it fails: after refundRetryBlocks, doubled every time up to
// 57600 blocks. A block spends no more than its insert limit on all of them.
const (
	refundRetryBlocks         = uint64(7200)
	maxRefundBackoffDoublings = 3
	// maxHeldRefundsScanned bounds how many held refunds one block passes over.
	// The next block goes on from there.
	maxHeldRefundsScanned = 100
	// A tree failure that lasts is reported in its first block and then once in
	// this many.
	refundFailureReportInterval = 600

	EventTypeShieldRefundDeferred  = "shield_refund_deferred"
	EventTypeShieldRefundScanLimit = "shield_held_refunds_exceed_scan"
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
	cursor, err := k.RefundScanCursor.Get(ctx)
	if err != nil && !errors.Is(err, collections.ErrNotFound) {
		return nil, nil, err
	}
	resumed := err == nil
	rows := new(collections.Range[uint64])
	if resumed {
		rows = rows.StartExclusive(cursor)
	}
	iter, err := k.PendingRefunds.Iterate(ctx, rows)
	if err != nil {
		return nil, nil, err
	}
	defer iter.Close()
	held := 0
	for ; iter.Valid() && uint64(len(batch)+len(failures)) < limit && held < maxHeldRefundsScanned; iter.Next() {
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
			cursor = queueID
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
	switch taken := len(batch) + len(failures); {
	case held == maxHeldRefundsScanned && taken == 0:
		err = k.RefundScanCursor.Set(ctx, cursor)
		if err == nil {
			err = k.reportRefundScanLimit(ctx, height)
		}
	case resumed && held < maxHeldRefundsScanned && uint64(taken) < limit:
		// The end of the queue: the next block starts from the front.
		err = k.RefundScanCursor.Remove(ctx)
	}
	if err != nil {
		return nil, nil, err
	}
	for _, failed := range failures {
		retry, overflow := shared.CheckedAddUint64(height, refundRetryBlocks<<min(failed.attempts-1, maxRefundBackoffDoublings))
		if overflow {
			return nil, nil, types.ErrInvariantBroken.Wrap("refund retry height overflow")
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

// DecodeRefundHold reads a raw row of the RefundHolds store, for operators.
func DecodeRefundHold(key, value []byte) (queueID, attempts, retry uint64, err error) {
	key, ok := bytes.CutPrefix(key, types.RefundHoldsPrefix)
	if !ok {
		return 0, 0, 0, errors.New("not a refund hold")
	}
	if _, queueID, err = collections.Uint64Key.Decode(key); err != nil {
		return 0, 0, 0, err
	}
	hold, err := refundHoldCodec.Decode(value)
	if err != nil {
		return 0, 0, 0, err
	}
	return queueID, hold.K1(), hold.K2(), nil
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
		sdk.NewAttribute("failures", strconv.FormatUint(failures, 10)),
		sdk.NewAttribute("error", cause.Error()),
	))
	return nil
}

// reportRefundScanLimit announces that more refunds are held than one block
// passes over: the first time, and then once per interval.
func (k Keeper) reportRefundScanLimit(ctx context.Context, height uint64) error {
	stops, err := k.RefundScanStops.Get(ctx)
	if err != nil && !errors.Is(err, collections.ErrNotFound) {
		return err
	}
	stops++
	if err := k.RefundScanStops.Set(ctx, stops); err != nil || stops%refundFailureReportInterval != 1 {
		return err
	}
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	sdkCtx.Logger().Error("many shield refunds are held; the queue is slowed down", "height", height, "stops", stops)
	sdkCtx.EventManager().EmitEvent(sdk.NewEvent(EventTypeShieldRefundScanLimit,
		sdk.NewAttribute("height", strconv.FormatUint(height, 10)),
		sdk.NewAttribute("stops", strconv.FormatUint(stops, 10)),
	))
	return nil
}

// ReleaseRefundHolds makes every held refund due again. The upgrade that fixes
// the cause of a hold calls it.
func (k Keeper) ReleaseRefundHolds(ctx context.Context) error {
	return k.RefundHolds.Clear(ctx, nil)
}
