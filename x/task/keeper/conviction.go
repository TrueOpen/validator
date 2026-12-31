package keeper

import (
	"context"
	"math"
	"slices"

	"cosmossdk.io/collections"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/TrueOpen/node/x/task/types"
)

// Sporadic hits under freeze_rule 1. Enough of them confirm a cheat only when a hard reject
// is among what they stand for. With gray results alone a CONVICTION case is opened:
//
//	enough hits, all gray ─► OPEN ─(the reviewers, or the time limit)─► CLOSED
//
// The case freezes nothing. While it is open every new order of the Worker is audited
// (watchDispatch). Convicted, it is a penalty as any other; at the time limit it is
// dismissed. The hits it was opened for are used up either way.

const (
	convictionReview = types.SettlementReviewKindV1_SETTLEMENT_REVIEW_KIND_V1_CONVICTION

	convict = types.ConvictionReviewDecisionV1_CONVICTION_REVIEW_DECISION_V1_CONVICT
	dismiss = types.ConvictionReviewDecisionV1_CONVICTION_REVIEW_DECISION_V1_DISMISS
)

// openConviction opens the case for the hits of a Worker that are not used up yet. The
// caller stores the hits.
func (k Keeper) openConviction(ctx context.Context, params types.TaskParamsV1, worker types.AddrKey, state *types.MinerSporadicHitState, modelID []byte, height uint64) error {
	clock, err := k.freezeClock(ctx)
	if err != nil {
		return err
	}
	id, err := nextNumber(ctx, k.Freeze.NextCase)
	if err != nil {
		return err
	}
	v := params.Verification
	review := types.SettlementReviewCaseState{
		CaseId: id, Kind: convictionReview, Worker: state.Worker, Status: reviewOpen, IncidentIds: useUpHits(state, id),
		ModelId: v1CloneBytes(modelID), OpenedHeight: height, Started: &clock, ReviewSeconds: v.SettlementReviewSeconds,
		WarningSeconds: v.SettlementReviewWarningSeconds, OutageCreditMaxSeconds: v.FreezeOutageCreditMaxSeconds,
		OpenReserved: *noOrders(), OpenSettled: *noOrders(), OpenUnproven: *noOrders(),
	}
	if err := k.Freeze.WorkerReview.Set(ctx, collections.Join(worker, id)); err != nil {
		return err
	}
	if err := emitTypedEvent(ctx, &types.EventSettlementReviewOpened{
		CaseId: id, Kind: review.Kind, Worker: review.Worker, Height: height, ReviewSeconds: review.ReviewSeconds,
		OpenReserved: review.OpenReserved, OpenSettled: review.OpenSettled, OpenUnproven: review.OpenUnproven,
	}); err != nil {
		return err
	}
	return k.saveReview(ctx, worker, &review, height)
}

// useUpHits marks the hits that count as used, by a case if there is one, and returns
// their incidents in ascending order.
func useUpHits(state *types.MinerSporadicHitState, caseID uint64) []uint64 {
	var ids []uint64
	for i := range state.Hits {
		if hit := &state.Hits[i]; !hit.Consumed {
			hit.Consumed, hit.ReviewCaseId = true, caseID
			ids = append(ids, hit.IncidentId)
		}
	}
	slices.Sort(ids)
	return ids
}

// hitsOf returns the hits of a Worker with these incidents. Those of a case or a penalty
// stay while it is open; later they can be gone.
func (k Keeper) hitsOf(ctx context.Context, address string, incidents []uint64) ([]types.SporadicHitEntryV1, error) {
	worker, err := k.v1WorkerKey(address)
	if err != nil {
		return nil, err
	}
	state, err := k.V1C2.SporadicHits.Get(ctx, worker)
	if err != nil && !errIsNotFound(err) {
		return nil, err
	}
	return slices.DeleteFunc(state.Hits, func(hit types.SporadicHitEntryV1) bool {
		return !slices.Contains(incidents, hit.IncidentId)
	}), nil
}

// closeConviction decides an open case. The caller has set who does it on the event.
func (k Keeper) closeConviction(ctx context.Context, review types.SettlementReviewCaseState, decided types.EventConvictionReviewDecided, height uint64) (uint64, error) {
	worker, err := k.v1WorkerKey(review.Worker)
	if err != nil {
		return 0, err
	}
	if decided.Decision == convict {
		params, err := k.v1C2Params(ctx)
		if err != nil {
			return 0, err
		}
		// The probes have no trigger order: the batch of the present period answers.
		period, _, err := k.periodOf(ctx, height, params)
		if err != nil {
			return 0, err
		}
		if decided.EffectId, err = k.confirmCheat(ctx, params, review.Worker, review.ModelId, period, nil, review.IncidentIds, height); err != nil {
			return 0, err
		}
	}
	review.Conviction = decided.Decision
	decided.CaseId, decided.Worker, decided.Height = review.CaseId, review.Worker, height
	if err := emitTypedEvent(ctx, &decided); err != nil {
		return 0, err
	}
	if err := k.saveReview(ctx, worker, &review, height); err != nil {
		return 0, err
	}
	return decided.EffectId, k.v1ScheduleFaultLedgerPrune(ctx, worker, height, 1)
}

// dismissConvictions closes the open cases of a Worker that is out for good.
func (k Keeper) dismissConvictions(ctx context.Context, worker types.AddrKey, height uint64) error {
	reviews, err := k.openConvictions(ctx, worker)
	if err != nil {
		return err
	}
	for _, review := range reviews {
		if _, err := k.closeConviction(ctx, review, types.EventConvictionReviewDecided{Decision: dismiss, Source: reviewByPenalty}, height); err != nil {
			return err
		}
	}
	return nil
}

func (k Keeper) openConvictions(ctx context.Context, worker types.AddrKey) ([]types.SettlementReviewCaseState, error) {
	ids, err := k.openReviewsOf(ctx, worker)
	if err != nil {
		return nil, err
	}
	var out []types.SettlementReviewCaseState
	for _, id := range ids {
		review, err := k.Freeze.Review.Get(ctx, id)
		if err != nil {
			return nil, err
		}
		if review.Kind == convictionReview {
			out = append(out, review)
		}
	}
	return out, nil
}

// ResolveConvictionReview convicts or dismisses in an open case.
func (m msgServer) ResolveConvictionReview(ctx context.Context, req *types.MsgResolveConvictionReview) (*types.MsgResolveConvictionReviewResponse, error) {
	// The read is free: under freeze_rule 0 the message costs what it did.
	params, err := m.k.Params.Get(withoutGas(ctx))
	if err != nil {
		return nil, err
	}
	v := params.Verification
	if !v.FreezeOn() {
		return nil, status.Error(codes.Unimplemented, "ResolveConvictionReview is not enabled in this version")
	}
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "request is required")
	}
	if req.Decision != convict && req.Decision != dismiss {
		return nil, status.Error(codes.InvalidArgument, "decision is CONVICT or DISMISS")
	}
	if len(req.Reason) > types.V1CheatReviewReasonMaxBytes {
		return nil, status.Error(codes.InvalidArgument, "reason is too long")
	}
	if v.CheatReviewAuthority == "" || v.CheatReviewAuthority != req.Authority {
		return nil, status.Error(codes.PermissionDenied, "signer is not the cheat review authority")
	}
	review, err := m.k.Freeze.Review.Get(ctx, req.CaseId)
	if errIsNotFound(err) || (err == nil && review.Kind != convictionReview) {
		return nil, status.Error(codes.NotFound, "there is no such conviction case")
	}
	if err != nil {
		return nil, err
	}
	authority, err := m.k.addressCodec.StringToBytes(req.Authority)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "authority is not an address")
	}
	if err := m.k.v1OwnPenalty(v, authority, review.Worker); err != nil {
		return nil, err
	}
	clock, err := m.k.freezeClock(ctx)
	if err != nil {
		return nil, err
	}
	if review.Status != reviewOpen || reviewLasted(review, clock) >= review.ReviewSeconds*freezeMillisecondsPerSecond {
		return nil, status.Error(codes.FailedPrecondition, "the conviction case is decided or its time is over")
	}
	height, err := currentBlockHeight(ctx)
	if err != nil {
		return nil, err
	}
	effectID, err := m.k.closeConviction(ctx, review, types.EventConvictionReviewDecided{
		Decision: req.Decision, Source: reviewByReviewer, Authority: req.Authority, Reason: req.Reason,
	}, height)
	if err != nil {
		return nil, err
	}
	return &types.MsgResolveConvictionReviewResponse{EffectId: effectID}, nil
}

// ---- the hits that are still needed ----------------------------------------------------------

// incidentsInUse are the incidents that a pending penalty or an open case of a Worker is
// for. Their hits stay, whatever their age.
func (k Keeper) incidentsInUse(ctx context.Context, worker types.AddrKey) (map[uint64]bool, error) {
	used := make(map[uint64]bool)
	effects, err := k.pendingPenalties(ctx, worker)
	if err != nil {
		return nil, err
	}
	for _, effect := range effects {
		for _, id := range effect.IncidentIds {
			used[id] = true
		}
	}
	reviews, err := k.openConvictions(ctx, worker)
	if err != nil {
		return nil, err
	}
	for _, review := range reviews {
		for _, id := range review.IncidentIds {
			used[id] = true
		}
	}
	return used, nil
}

// renameIncident follows an incident that turned out to be another one (v1RehomeSporadicHit).
func (k Keeper) renameIncident(ctx context.Context, worker types.AddrKey, from, to uint64) error {
	rename := func(ids []uint64) ([]uint64, bool) {
		at := slices.Index(ids, from)
		if at < 0 {
			return nil, false
		}
		ids = slices.Clone(ids)
		ids[at] = to
		slices.Sort(ids)
		return slices.Compact(ids), true
	}
	effects, err := k.pendingPenalties(ctx, worker)
	if err != nil {
		return err
	}
	for _, effect := range effects {
		if ids, found := rename(effect.IncidentIds); found {
			effect.IncidentIds = ids
			if err := k.V1C2.PendingEffect.Set(ctx, effect.EffectId, effect); err != nil {
				return err
			}
		}
	}
	cases, err := firstPairSuffixes(ctx, k.Freeze.WorkerReview, worker, math.MaxInt)
	if err != nil {
		return err
	}
	for _, id := range cases {
		review, err := k.Freeze.Review.Get(ctx, id)
		if err != nil {
			return err
		}
		if ids, found := rename(review.IncidentIds); found {
			review.IncidentIds = ids
			if err := k.Freeze.Review.Set(ctx, id, review); err != nil {
				return err
			}
		}
	}
	return nil
}

// mergeHit adds what one more record of an incident stands for.
func mergeHit(hit *types.SporadicHitEntryV1, other types.SporadicHitEntryV1) {
	hit.HardEvidence = hit.HardEvidence || other.HardEvidence
	if len(hit.OriginTaskId) == 0 {
		hit.OriginTaskId, hit.TriggerPeriod = v1CloneBytes(other.OriginTaskId), other.TriggerPeriod
	}
	for _, taskID := range other.ProbeTaskIds {
		hit.ProbeTaskIds = withTaskID(hit.ProbeTaskIds, taskID)
	}
	if other.Consumed && !hit.Consumed {
		hit.Consumed, hit.ReviewCaseId = true, other.ReviewCaseId
	}
}

// hitPeriod is the settlement period of the first act that a hit stands for.
func (k Keeper) hitPeriod(ctx context.Context, hit types.SporadicHitEntryV1, params types.TaskParamsV1) (uint64, error) {
	first := hit.TriggerPeriod
	if len(hit.OriginTaskId) == 0 {
		var err error
		if first, _, err = k.periodOf(ctx, hit.Height, params); err != nil {
			return 0, err
		}
	}
	for _, taskID := range hit.ProbeTaskIds {
		meta, err := k.V1.AuditMeta.Get(ctx, types.NewTaskKey(taskID))
		if err != nil && !errIsNotFound(err) {
			return 0, err
		}
		if err == nil {
			first = min(first, meta.DispatchPeriod)
		}
	}
	return first, nil
}

// withTaskID enters a task into a list in ascending order.
func withTaskID(ids [][]byte, taskID []byte) [][]byte {
	at, found := slices.BinarySearchFunc(ids, taskID, slices.Compare[[]byte])
	if found {
		return ids
	}
	return slices.Insert(ids, at, v1CloneBytes(taskID))
}

// probesHardRejected reports a hard reject among probes.
func (k Keeper) probesHardRejected(ctx context.Context, probes [][]byte) (bool, error) {
	for _, taskID := range probes {
		meta, err := k.V1.AuditMeta.Get(ctx, types.NewTaskKey(taskID))
		if err != nil && !errIsNotFound(err) {
			return false, err
		}
		if err == nil && meta.Conclusion == types.AuditConclusionV1_AUDIT_CONCLUSION_V1_HARD_REJECT {
			return true, nil
		}
	}
	return false, nil
}

// probeHit is the hit of a gray review or watch that counted too many bad probes.
func (k Keeper) probeHit(ctx context.Context, incident uint64, modelID []byte, probes [][]byte) (types.SporadicHitEntryV1, error) {
	hard, err := k.probesHardRejected(ctx, probes)
	return types.SporadicHitEntryV1{IncidentId: incident, ModelId: modelID, HardEvidence: hard, ProbeTaskIds: probes}, err
}

// forgetConvictions removes the closed cases of a Worker that no hit names any more.
func (k Keeper) forgetConvictions(ctx context.Context, worker types.AddrKey) error {
	named := make(map[uint64]bool)
	state, err := k.V1C2.SporadicHits.Get(ctx, worker)
	if err != nil && !errIsNotFound(err) {
		return err
	}
	for _, hit := range state.Hits {
		named[hit.ReviewCaseId] = true
	}
	ids, err := firstPairSuffixes(ctx, k.Freeze.WorkerReview, worker, math.MaxInt)
	if err != nil {
		return err
	}
	for _, id := range ids {
		review, err := k.Freeze.Review.Get(ctx, id)
		if err != nil {
			return err
		}
		if review.Kind != convictionReview || review.Status != reviewClosed || named[id] {
			continue
		}
		if err := k.Freeze.WorkerReview.Remove(ctx, collections.Join(worker, id)); err != nil {
			return err
		}
		if err := k.Freeze.Review.Remove(ctx, id); err != nil {
			return err
		}
	}
	return nil
}
