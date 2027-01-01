package keeper

import (
	"context"

	"cosmossdk.io/collections"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/TrueOpen/node/x/task/types"
)

const (
	penaltyOfAnyone   = types.PendingPenaltyKindV1_PENDING_PENALTY_KIND_V1_UNSPECIFIED
	penaltyOfWorker   = types.PendingPenaltyKindV1_PENDING_PENALTY_KIND_V1_WORKER
	penaltyOfVerifier = types.PendingPenaltyKindV1_PENDING_PENALTY_KIND_V1_VERIFIER
)

// PendingPenalty returns one penalty that is not carried out yet.
func (q *queryServer) PendingPenalty(ctx context.Context, req *types.QueryPendingPenaltyRequest) (*types.QueryPendingPenaltyResponse, error) {
	if req == nil || req.PenaltyId == 0 || (req.Kind != penaltyOfWorker && req.Kind != penaltyOfVerifier) {
		return nil, status.Error(codes.InvalidArgument, "kind is WORKER or VERIFIER and penalty_id is required")
	}
	params, err := q.k.v1C2Params(ctx)
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	penalty, err := q.k.pendingPenalty(ctx, params.Verification, req.Kind, req.PenaltyId)
	if errIsNotFound(err) {
		return nil, status.Error(codes.NotFound, "there is no such pending penalty")
	}
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	if penalty.Worker != nil && len(penalty.Worker.IncidentIds) != 0 {
		if penalty.Hits, err = q.k.hitsOf(ctx, penalty.OperatorAddress, penalty.Worker.IncidentIds); err != nil {
			return nil, status.Error(codes.Internal, err.Error())
		}
	}
	return &types.QueryPendingPenaltyResponse{Penalty: penalty}, nil
}

// PendingPenalties lists the penalties that are not carried out yet, those of Workers
// first, each kind by its id.
func (q *queryServer) PendingPenalties(ctx context.Context, req *types.QueryPendingPenaltiesRequest) (*types.QueryPendingPenaltiesResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "request is required")
	}
	if req.Kind < penaltyOfAnyone || req.Kind > penaltyOfVerifier {
		return nil, status.Error(codes.InvalidArgument, "kind is WORKER, VERIFIER or unset")
	}
	if req.StartAfterKind > uint32(penaltyOfVerifier) || (req.StartAfterKind == 0) != (req.StartAfterId == 0) {
		return nil, status.Error(codes.InvalidArgument, "start_after_kind and start_after_id are set together")
	}
	var operator types.AddrKey
	if req.OperatorAddress != "" {
		var err error
		if operator, err = q.k.sessionAddressToStore("operator_address", req.OperatorAddress); err != nil {
			return nil, status.Error(codes.InvalidArgument, err.Error())
		}
	}
	params, err := q.k.v1C2Params(ctx)
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	limit := reviewQueryLimit(req.Limit)
	out := &types.QueryPendingPenaltiesResponse{}
	for _, kind := range []types.PendingPenaltyKindV1{penaltyOfWorker, penaltyOfVerifier} {
		if (req.Kind != penaltyOfAnyone && req.Kind != kind) || uint32(kind) < req.StartAfterKind {
			continue
		}
		after := uint64(0)
		if uint32(kind) == req.StartAfterKind {
			after = req.StartAfterId
		}
		// One more than fits shows that there is a next page.
		ids, err := q.k.pendingPenaltyIDsAfter(ctx, kind, operator, after, limit+1-len(out.Penalties))
		if err != nil {
			return nil, status.Error(codes.Internal, err.Error())
		}
		for _, id := range ids {
			if len(out.Penalties) == limit {
				last := out.Penalties[limit-1]
				out.NextKind, out.NextId = uint32(last.Kind), last.PenaltyId
				return out, nil
			}
			penalty, err := q.k.pendingPenalty(ctx, params.Verification, kind, id)
			if err != nil {
				return nil, status.Error(codes.Internal, err.Error())
			}
			out.Penalties = append(out.Penalties, penalty)
		}
	}
	return out, nil
}

func (k Keeper) pendingPenalty(ctx context.Context, v types.VerificationParamsV1, kind types.PendingPenaltyKindV1, id uint64) (types.PendingPenaltyV1, error) {
	out := types.PendingPenaltyV1{Kind: kind, PenaltyId: id}
	if kind == penaltyOfWorker {
		effect, err := k.V1C2.PendingEffect.Get(ctx, id)
		if err != nil {
			return out, err
		}
		out.OperatorAddress, out.Worker, out.WaitEndHeight = effect.Worker, &effect, v1WaitEnd(effect, v)
		return out, nil
	}
	penalty, err := k.V1C3.Penalty.Get(ctx, id)
	if err != nil {
		return out, err
	}
	out.OperatorAddress, out.Verifier, out.WaitEndHeight = penalty.Verifier, &penalty, v1VerifierWaitEnd(penalty, v)
	return out, nil
}

// pendingPenaltyIDsAfter returns the next penalties of a kind: of one operator, or of all
// without one.
func (k Keeper) pendingPenaltyIDsAfter(ctx context.Context, kind types.PendingPenaltyKindV1, operator types.AddrKey, after uint64, limit int) ([]uint64, error) {
	var ids []uint64
	add := func(id uint64) (bool, error) {
		ids = append(ids, id)
		return len(ids) == limit, nil
	}
	if operator != nil {
		index := k.V1C2.WorkerPendingIdx
		if kind == penaltyOfVerifier {
			index = k.V1C3.VerifierPenaltyIdx
		}
		err := index.Walk(ctx, collections.NewPrefixedPairRange[types.AddrKey, uint64](operator).StartExclusive(after),
			func(at collections.Pair[types.AddrKey, uint64]) (bool, error) { return add(at.K2()) })
		return ids, err
	}
	all := new(collections.Range[uint64]).StartExclusive(after)
	if kind == penaltyOfVerifier {
		err := k.V1C3.Penalty.Walk(ctx, all, func(id uint64, _ types.V1VerifierPendingPenaltyState) (bool, error) { return add(id) })
		return ids, err
	}
	err := k.V1C2.PendingEffect.Walk(ctx, all, func(id uint64, _ types.PendingCheatEffectState) (bool, error) { return add(id) })
	return ids, err
}
