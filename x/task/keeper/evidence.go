package keeper

import (
	"bytes"
	"context"
	"slices"

	"cosmossdk.io/collections"
	errorsmod "cosmossdk.io/errors"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/TrueOpen/node/x/task/types"
)

// The evidence of an order is kept as long as something uses it, whatever its age, and for
// evidence_retention_blocks after that. The cleanup of a task looks at it again and again
// until then; the session of the order waits for its task.

const (
	evidenceUnpaid    = types.EvidenceUseV1_EVIDENCE_USE_V1_UNPAID
	evidenceRecheck   = types.EvidenceUseV1_EVIDENCE_USE_V1_RECHECK
	evidenceCause     = types.EvidenceUseV1_EVIDENCE_USE_V1_FREEZE_CAUSE
	evidenceReview    = types.EvidenceUseV1_EVIDENCE_USE_V1_REVIEW
	evidencePenalty   = types.EvidenceUseV1_EVIDENCE_USE_V1_PENALTY
	evidenceRetention = types.EvidenceUseV1_EVIDENCE_USE_V1_RETENTION
)

// evidenceUses lists what uses the evidence of an order, in ascending order.
func (k Keeper) evidenceUses(ctx context.Context, taskKey types.TaskKey) ([]types.EvidenceUseV1, error) {
	var uses []types.EvidenceUseV1
	unpaid, err := k.orderUnpaid(ctx, taskKey)
	if err != nil {
		return nil, err
	}
	if unpaid {
		uses = append(uses, evidenceUnpaid)
	}
	if needed, err := k.v1RecheckKeepsTask(ctx, taskKey); err != nil {
		return nil, err
	} else if needed {
		uses = append(uses, evidenceRecheck)
	}
	meta, err := k.V1.AuditMeta.Get(ctx, taskKey)
	if errIsNotFound(err) || (err == nil && meta.Worker == "") {
		return uses, nil
	}
	if err != nil {
		return nil, err
	}
	worker, err := k.v1WorkerKey(meta.Worker)
	if err != nil {
		return nil, err
	}
	freeze, _, err := k.workerFreeze(ctx, worker)
	if err != nil {
		return nil, err
	}
	if slices.ContainsFunc(allFreezeCauses(freeze), func(cause types.FreezeCauseV1) bool { return bytes.Equal(cause.TaskId, taskKey) }) {
		uses = append(uses, evidenceCause)
	}
	if meta.ReviewCaseId != 0 {
		review, err := k.Freeze.Review.Get(ctx, meta.ReviewCaseId)
		if err != nil && !errIsNotFound(err) {
			return nil, err
		}
		if err == nil && review.Status != reviewClosed {
			uses = append(uses, evidenceReview)
		}
	}
	if used, err := k.penaltyUses(ctx, worker, taskKey); err != nil {
		return nil, err
	} else if used {
		uses = append(uses, evidencePenalty)
	}
	return uses, nil
}

// orderUnpaid reports an order whose own pay is not at its end, or that of another one of
// its batch.
func (k Keeper) orderUnpaid(ctx context.Context, taskKey types.TaskKey) (bool, error) {
	_, _, key, found, err := k.workerBatchOfTask(ctx, taskKey)
	if err != nil {
		return false, err
	}
	if found {
		if funds, err := k.Freeze.FundsBatch.Has(ctx, key); err != nil || funds {
			return funds, err
		}
	}
	if on, err := k.settlementHoldsWorkerNet(ctx, taskKey); err != nil || !on {
		return false, err
	}
	money, found, err := k.orderMoneyOf(ctx, taskKey)
	if err != nil || !found {
		return false, err
	}
	ended, err := k.orderMoneyEnded(ctx, money)
	return err == nil && !ended, err
}

// penaltyUses reports an order that a pending penalty, an escalation, a hit that counts or is
// in use, or a gray review or watch of the Worker stands on.
func (k Keeper) penaltyUses(ctx context.Context, worker types.AddrKey, taskKey types.TaskKey) (bool, error) {
	named := func(ids [][]byte) bool {
		return slices.ContainsFunc(ids, func(id []byte) bool { return bytes.Equal(id, taskKey) })
	}
	effects, err := k.pendingPenalties(ctx, worker)
	if err != nil {
		return false, err
	}
	for _, effect := range effects {
		if bytes.Equal(effect.TriggerTaskId, taskKey) {
			return true, nil
		}
	}
	if escalation, active, err := k.v1Escalation(ctx, worker); err != nil || (active && bytes.Equal(escalation.OriginTaskId, taskKey)) {
		return err == nil, err
	}
	hits, err := k.hitsInUse(ctx, worker)
	if err != nil {
		return false, err
	}
	for _, hit := range hits {
		if bytes.Equal(hit.OriginTaskId, taskKey) || named(hit.ProbeTaskIds) {
			return true, nil
		}
	}
	found := false
	prefix := collections.NewPrefixedPairRange[types.AddrKey, types.Hash32Key](worker)
	if err := k.V1C2.GrayReview.Walk(ctx, prefix, func(_ collections.Pair[types.AddrKey, types.Hash32Key], review types.MinerGrayReviewState) (bool, error) {
		found = named(review.BadProbeTaskIds)
		return found, nil
	}); err != nil || found {
		return found, err
	}
	err = k.V1C2.GrayWatch.Walk(ctx, prefix, func(_ collections.Pair[types.AddrKey, types.Hash32Key], watch types.MinerGrayWatchState) (bool, error) {
		found = named(watch.BadProbeTaskIds)
		return found, nil
	})
	return found, err
}

// hitsInUse lists the hits of a Worker that count, or that a pending penalty or an open
// conviction case is for.
func (k Keeper) hitsInUse(ctx context.Context, worker types.AddrKey) ([]types.SporadicHitEntryV1, error) {
	state, err := k.V1C2.SporadicHits.Get(ctx, worker)
	if errIsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	used, err := k.incidentsInUse(ctx, worker)
	if err != nil {
		return nil, err
	}
	params, err := k.Params.Get(ctx)
	if err != nil {
		return nil, err
	}
	height, err := currentBlockHeight(ctx)
	if err != nil {
		return nil, err
	}
	window := params.Verification.CheatRollingWindowBlocks
	return slices.DeleteFunc(slices.Clone(state.Hits), func(hit types.SporadicHitEntryV1) bool {
		return !used[hit.IncidentId] && (hit.Consumed || (window != 0 && height-min(height, hit.Height) >= window))
	}), nil
}

// freezeKeepsTask reports an order whose rows stay under freeze_rule 1. When it finds
// nothing that uses them, the retention time begins; a new use ends it.
func (k Keeper) freezeKeepsTask(ctx context.Context, taskKey types.TaskKey) (bool, error) {
	if on, err := k.settlementHoldsWorkerNet(ctx, taskKey); err != nil || !on {
		return false, err
	}
	uses, err := k.evidenceUses(ctx, taskKey)
	if err != nil {
		return false, err
	}
	used := len(uses) != 0
	meta, err := k.V1.AuditMeta.Get(ctx, taskKey)
	if errIsNotFound(err) || (err == nil && meta.Worker == "") {
		return used, nil
	}
	if err != nil {
		return false, err
	}
	if used {
		if meta.EvidenceKeptUntilHeight == 0 {
			return true, nil
		}
		meta.EvidenceKeptUntilHeight = 0
		return true, k.V1.AuditMeta.Set(ctx, taskKey, meta)
	}
	height, err := currentBlockHeight(ctx)
	if err != nil || meta.EvidenceKeptUntilHeight != 0 {
		return height < meta.EvidenceKeptUntilHeight, err
	}
	core, err := k.TaskCore.Get(ctx, taskKey)
	if err != nil {
		return false, err
	}
	until, overflow := checkedHeightAdd(height, core.EvidenceRetentionBlocksSnapshot)
	if overflow {
		return false, errorsmod.Wrap(types.ErrInvariantBroken, "evidence retention overflows")
	}
	meta.EvidenceKeptUntilHeight = until
	return height < until, k.V1.AuditMeta.Set(ctx, taskKey, meta)
}

// EvidenceUse tells the holders of the evidence kept off the chain whether an order still
// needs it. An order that the chain has rows of is never without a use.
func (q *queryServer) EvidenceUse(ctx context.Context, req *types.QueryEvidenceUseRequest) (*types.QueryEvidenceUseResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "request is required")
	}
	taskKey, err := taskStoreKey(req.TaskId)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	uses, err := q.k.evidenceUses(ctx, taskKey)
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	if len(uses) == 0 {
		if has, err := q.k.TaskCore.Has(ctx, taskKey); err != nil {
			return nil, status.Error(codes.Internal, err.Error())
		} else if has {
			uses = append(uses, evidenceRetention)
		}
	}
	return &types.QueryEvidenceUseResponse{Uses: uses}, nil
}

// advancesInUse reports what the audit pool advanced for a period that a penalty can still
// have to repay: one that is pending, one that comes of a hit or an open case, or one that is
// executed and covers orders of the Worker that are not at their end.
func (k Keeper) advancesInUse(ctx context.Context, worker types.AddrKey, period uint64) (bool, error) {
	if pending, err := k.hasPendingPenalty(ctx, worker); err != nil || pending {
		return pending, err
	}
	params, err := k.Params.Get(ctx)
	if err != nil {
		return false, err
	}
	if escalation, active, err := k.v1Escalation(ctx, worker); err != nil || (active && escalation.TriggerPeriod <= period) {
		return err == nil, err
	}
	hits, err := k.hitsInUse(ctx, worker)
	if err != nil {
		return false, err
	}
	for _, hit := range hits {
		if first, err := k.hitPeriod(ctx, hit, params); err != nil || first <= period {
			return err == nil, err
		}
	}
	forfeited, err := k.Freeze.ForfeitedThrough.Get(ctx, worker)
	if errIsNotFound(err) {
		return false, nil
	}
	if err != nil || !slices.ContainsFunc(forfeited.Ranges, func(covered types.WorkerForfeitedRangeV1) bool {
		return covered.FirstSubsidyPeriod <= period && period <= covered.LastSubsidyPeriod
	}) {
		return false, err
	}
	if _, owed, err := k.openAdvances(ctx, worker, period, period); err != nil || owed == 0 {
		return false, err
	}
	if unpaid, err := v1AnyRow(ctx, k.Freeze.FundsBatch, collections.NewPrefixedPairRange[types.AddrKey, uint64](worker)); err != nil || unpaid {
		return unpaid, err
	}
	return v1AnyRow(ctx, k.Freeze.HeldPayByWorker, collections.NewPrefixedPairRange[types.AddrKey, types.Hash32Key](worker))
}
