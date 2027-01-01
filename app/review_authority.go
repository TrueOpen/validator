package app

import (
	"context"
	"errors"

	"cosmossdk.io/collections"

	custodykeeper "github.com/TrueOpen/node/x/custody/keeper"
	custodytypes "github.com/TrueOpen/node/x/custody/types"
	hubkeeper "github.com/TrueOpen/node/x/hub/keeper"
	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	taskkeeper "github.com/TrueOpen/node/x/task/keeper"
	tasktypes "github.com/TrueOpen/node/x/task/types"
)

// What the holders of the two review authorities of x/task have to be able to do.
var (
	penaltyReviewActions = []custodytypes.CustodyActionKind{
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_REVIEW_PENALTIES,
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_RESOLVE_CONVICTION_REVIEW,
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_DISMISS_FREEZE_CAUSE,
	}
	settlementReviewActions = []custodytypes.CustodyActionKind{
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_RESOLVE_SETTLEMENT_REVIEW,
	}
)

// reviewAuthority keeps the reviews of x/task with several people on a chain with real
// value, also after governance changes who holds them.
type reviewAuthority struct{ custody custodykeeper.Keeper }

var _ tasktypes.ReviewAuthorityKeeper = reviewAuthority{}

func (r reviewAuthority) CheckReviewAuthority(ctx context.Context, address string) error {
	return r.custody.CheckSeat(ctx, address, penaltyReviewActions...)
}

func (r reviewAuthority) CheckSettlementReviewAuthority(ctx context.Context, address string) error {
	return r.custody.CheckSeat(ctx, address, settlementReviewActions...)
}

// workerReviewer sends what the members of a custody account decided about a Worker
// through the messages of x/task, which check that the account is the authority.
type workerReviewer struct {
	msgs tasktypes.MsgServer
	task taskkeeper.Keeper
	hub  hubkeeper.Keeper
}

var _ custodytypes.WorkerReviewer = workerReviewer{}

func (r workerReviewer) ResolveSettlementReviewFor(ctx context.Context, authority string, review custodytypes.CustodyResolveSettlementReview) error {
	var decision tasktypes.SettlementReviewDecisionV1
	switch review.Decision {
	case custodytypes.CustodySettlementDecision_CUSTODY_SETTLEMENT_DECISION_PAY:
		decision = tasktypes.SettlementReviewDecisionV1_SETTLEMENT_REVIEW_DECISION_V1_PAY
	case custodytypes.CustodySettlementDecision_CUSTODY_SETTLEMENT_DECISION_REFUND:
		decision = tasktypes.SettlementReviewDecisionV1_SETTLEMENT_REVIEW_DECISION_V1_REFUND
	case custodytypes.CustodySettlementDecision_CUSTODY_SETTLEMENT_DECISION_FORFEIT:
		decision = tasktypes.SettlementReviewDecisionV1_SETTLEMENT_REVIEW_DECISION_V1_FORFEIT
	default:
		return custodytypes.ErrInvalidAction.Wrap(review.Decision.String())
	}
	ids := make([][]byte, len(review.TaskIds))
	for i, value := range review.TaskIds {
		id, err := custodytypes.ParseTaskID(value)
		if err != nil {
			return custodytypes.ErrInvalidAction.Wrap(err.Error())
		}
		ids[i] = id
	}
	_, err := r.msgs.ResolveSettlementReview(ctx, &tasktypes.MsgResolveSettlementReview{
		Authority: authority, CaseId: review.CaseId, Decision: decision, TaskIds: ids, Reason: review.Reason,
	})
	return err
}

func (r workerReviewer) ResolveConvictionReviewFor(ctx context.Context, authority string, review custodytypes.CustodyResolveConvictionReview) error {
	var decision tasktypes.ConvictionReviewDecisionV1
	switch review.Decision {
	case custodytypes.CustodyConvictionDecision_CUSTODY_CONVICTION_DECISION_CONVICT:
		decision = tasktypes.ConvictionReviewDecisionV1_CONVICTION_REVIEW_DECISION_V1_CONVICT
	case custodytypes.CustodyConvictionDecision_CUSTODY_CONVICTION_DECISION_DISMISS:
		decision = tasktypes.ConvictionReviewDecisionV1_CONVICTION_REVIEW_DECISION_V1_DISMISS
	default:
		return custodytypes.ErrInvalidAction.Wrap(review.Decision.String())
	}
	_, err := r.msgs.ResolveConvictionReview(ctx, &tasktypes.MsgResolveConvictionReview{
		Authority: authority, CaseId: review.CaseId, Decision: decision, Reason: review.Reason,
	})
	return err
}

func (r workerReviewer) DismissFreezeCauseFor(ctx context.Context, authority string, cause custodytypes.CustodyDismissFreezeCause) error {
	var kind tasktypes.FreezeCauseKindV1
	switch cause.Cause {
	case custodytypes.CustodyFreezeCause_CUSTODY_FREEZE_CAUSE_HARD_REJECT:
		kind = tasktypes.FreezeCauseKindV1_FREEZE_CAUSE_KIND_V1_HARD_REJECT
	case custodytypes.CustodyFreezeCause_CUSTODY_FREEZE_CAUSE_OUTPUT_EQUIVOCATION:
		kind = tasktypes.FreezeCauseKindV1_FREEZE_CAUSE_KIND_V1_OUTPUT_EQUIVOCATION
	case custodytypes.CustodyFreezeCause_CUSTODY_FREEZE_CAUSE_DISPATCH_CONTRADICTION:
		kind = tasktypes.FreezeCauseKindV1_FREEZE_CAUSE_KIND_V1_DISPATCH_CONTRADICTION
	case custodytypes.CustodyFreezeCause_CUSTODY_FREEZE_CAUSE_MATERIAL:
		kind = tasktypes.FreezeCauseKindV1_FREEZE_CAUSE_KIND_V1_MATERIAL
	default:
		return custodytypes.ErrInvalidAction.Wrap(cause.Cause.String())
	}
	id, err := custodytypes.ParseTaskID(cause.TaskId)
	if err != nil {
		return custodytypes.ErrInvalidAction.Wrap(err.Error())
	}
	_, err = r.msgs.DismissFreezeCause(ctx, &tasktypes.MsgDismissFreezeCause{
		Authority: authority, Worker: cause.WorkerAddress, FreezeId: cause.FreezeId, Kind: kind, TaskId: id, Reason: cause.Reason,
	})
	return err
}

func (r workerReviewer) SettlementCaseWorker(ctx context.Context, caseID uint64) (string, error) {
	return r.caseWorker(ctx, caseID, tasktypes.SettlementReviewKindV1_SETTLEMENT_REVIEW_KIND_V1_SETTLEMENT)
}

func (r workerReviewer) ConvictionCaseWorker(ctx context.Context, caseID uint64) (string, error) {
	return r.caseWorker(ctx, caseID, tasktypes.SettlementReviewKindV1_SETTLEMENT_REVIEW_KIND_V1_CONVICTION)
}

func (r workerReviewer) caseWorker(ctx context.Context, caseID uint64, kind tasktypes.SettlementReviewKindV1) (string, error) {
	review, err := r.task.Freeze.Review.Get(ctx, caseID)
	if errors.Is(err, collections.ErrNotFound) || err == nil && review.Kind != kind {
		return "", custodytypes.ErrNotFound.Wrapf("review case %d", caseID)
	}
	return review.Worker, err
}

func (r workerReviewer) IsWorkerSigner(ctx context.Context, worker, address string) (bool, error) {
	if worker == address {
		return true, nil
	}
	index, err := r.hub.GetCurrentServiceAddressIndex(ctx, hubtypes.NewCurrentServiceAddressIndexKey(shared.ParticipantType_PARTICIPANT_TYPE_CORTEX, address))
	if errors.Is(err, collections.ErrNotFound) {
		return false, nil
	}
	return index.OperatorAddress == worker, err
}
