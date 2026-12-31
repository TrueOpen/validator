package keeper

import (
	"context"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// How a Worker leaves: it stops its orders with MsgSetWorkerServicePause, what it has taken
// is settled and paid, and only then it can take out its bond, or go at once without one.

// SetWorkerServicePause stops or resumes the orders of a Worker.
func (m msgServer) SetWorkerServicePause(ctx context.Context, req *types.MsgSetWorkerServicePause) (*types.MsgSetWorkerServicePauseResponse, error) {
	operator, reasons, changes, err := m.k.checkServicePause(ctx, req)
	if err != nil {
		return nil, err
	}
	if !changes {
		return &types.MsgSetWorkerServicePauseResponse{Status: shared.MutationStatusV1_MUTATION_STATUS_V1_NOOP, PauseReasons: reasons}, nil
	}
	height, err := currentBlockHeight(ctx)
	if err != nil {
		return nil, err
	}
	if err := m.k.setDispatchPause(ctx, operator, hubtypes.WorkerPauseReasonOperator, req.Paused); err != nil {
		return nil, err
	}
	if err := emitTypedEvent(ctx, &types.EventWorkerServicePauseChanged{Worker: operator, Paused: req.Paused, Height: height, SenderAddress: req.SenderAddress}); err != nil {
		return nil, err
	}
	reasons ^= hubtypes.WorkerPauseReasonOperator
	return &types.MsgSetWorkerServicePauseResponse{Status: shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, PauseReasons: reasons}, nil
}

// WorkerServicePauseDue reports whether the request would change something now. Only such a
// request goes without a fee.
func (k Keeper) WorkerServicePauseDue(ctx context.Context, req *types.MsgSetWorkerServicePause) bool {
	_, _, changes, err := k.checkServicePause(ctx, req)
	return err == nil && changes
}

func (k Keeper) checkServicePause(ctx context.Context, req *types.MsgSetWorkerServicePause) (operator string, reasons uint32, changes bool, err error) {
	if req == nil {
		return "", 0, false, status.Error(codes.InvalidArgument, "request is required")
	}
	raw, operator, err := k.canonicalAddress("operator_address", req.OperatorAddress)
	if err != nil {
		return "", 0, false, status.Error(codes.InvalidArgument, err.Error())
	}
	_, sender, err := k.canonicalAddress("sender_address", req.SenderAddress)
	if err != nil {
		return "", 0, false, status.Error(codes.InvalidArgument, err.Error())
	}
	if sender != operator {
		key, err := k.hubKeeper.GetCurrentServiceKey(ctx, shared.ParticipantTypeCortexNode, operator)
		if err != nil || key.Status != hubtypes.ServiceKeyStatusActive || key.ServiceAddress != sender {
			return "", 0, false, status.Error(codes.PermissionDenied, "the sender is neither the operator nor its current service address")
		}
	}
	// Any order value above 0 does: Hub finds no bond for an order of nothing.
	bond, found := k.hubKeeper.GetServiceBond(sdk.UnwrapSDKContext(ctx), sdk.AccAddress(raw), 1, false)
	if !found || !hubtypes.IsCandidateEligibleBondStatus(bond.Status) {
		return "", 0, false, status.Error(codes.FailedPrecondition, "the operator is not in service")
	}
	if req.Paused == (bond.PauseReasons&hubtypes.WorkerPauseReasonOperator != 0) {
		return operator, bond.PauseReasons, false, nil
	}
	if req.Paused {
		// Its orders are what these are decided by. A Worker that stopped before may
		// always come back for them.
		params, err := k.Params.Get(withoutGas(ctx))
		if err != nil {
			return "", 0, false, err
		}
		limit, err := withdrawalLimitNow(ctx, params)
		if err != nil {
			return "", 0, false, err
		}
		if reason, err := k.unresolvedFault(ctx, types.AddrKey(raw), limit); err != nil {
			return "", 0, false, err
		} else if reason != "" {
			return "", 0, false, status.Errorf(codes.FailedPrecondition, "a Worker cannot stop its orders while %s", reason)
		}
	}
	return operator, bond.PauseReasons, true, nil
}

// unresolvedFault says which question about the Worker is open, if any. A gray review is
// none after limit.
func (k Keeper) unresolvedFault(ctx context.Context, worker types.AddrKey, limit withdrawalLimit) (string, error) {
	for _, open := range []struct {
		is  func() (bool, error)
		say string
	}{
		{func() (bool, error) { return k.Freeze.Row.Has(ctx, worker) }, "its pay is frozen"},
		{func() (bool, error) { return k.hasPendingPenalty(ctx, worker) }, "a penalty of it is pending"},
		{func() (bool, error) {
			return v1AnyRow(ctx, k.Freeze.OpenReview, collections.NewPrefixedPairRange[types.AddrKey, uint64](worker))
		}, "a review case of it is open"},
		{func() (bool, error) { _, active, err := k.v1Escalation(ctx, worker); return active, err }, "its orders are audited after a fault"},
		{func() (bool, error) { return k.v1WorkerHasRecheck(ctx, worker) }, "other orders of it are audited for missing material"},
		{func() (bool, error) {
			// As for a withdrawal (v1WorkerOpenObligations): the row outlives its gate.
			holds, err := k.v1GateHolds(ctx, worker)
			if err != nil || !holds {
				return false, err
			}
			return k.v1GrayReviewHolds(ctx, worker, limit)
		}, "a gray review of it is open"},
	} {
		if is, err := open.is(); err != nil || is {
			return open.say, err
		}
	}
	return "", nil
}

// WorkerExitBlocked says why a Worker cannot take out bond now, under freeze_rule 1 and
// empty if it can. leaves is set when none of its own is left after that. Under 0 only the
// withdrawal is checked, as before.
func (k Keeper) WorkerExitBlocked(ctx context.Context, operator string, leaves bool) (string, error) {
	params, err := k.Params.Get(withoutGas(ctx))
	if err != nil || !params.Verification.FreezeOn() {
		return "", err
	}
	worker, err := k.v1WorkerKey(operator)
	if err != nil {
		return "", err
	}
	limit, err := withdrawalLimitNow(ctx, params)
	if err != nil {
		return "", err
	}
	if reason, err := k.unresolvedFault(ctx, worker, limit); err != nil || reason != "" || !leaves {
		return reason, err
	}
	if unpaid, err := v1AnyRow(ctx, k.Freeze.FundsBatch, collections.NewPrefixedPairRange[types.AddrKey, uint64](worker)); err != nil {
		return "", err
	} else if unpaid {
		return "it has orders that are not paid", nil
	}
	if open, err := k.workerOpenObligations(ctx, operator, limit); err != nil {
		return "", err
	} else if open {
		return "it has orders or audits that are not final", nil
	}
	return "", nil
}
