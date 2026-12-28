package keeper

import (
	"bytes"
	"context"
	"fmt"

	"github.com/TrueOpen/node/x/task/types"
)

// renewalAnchors reads MsgRecordDispatch.dispatch_bases into order digest ->
// anchor task. An entry can only name another anchor for an order that kept its
// Worker; it cannot call an order drawn or commercial. A message with any other
// entry is refused whole, before it writes anything.
func renewalAnchors(req *types.MsgRecordDispatch, params types.TaskParamsV1) (map[[32]byte][]byte, error) {
	if len(req.DispatchBases) == 0 {
		return nil, nil
	}
	if params.Fee.FeeRuleVersion != types.TaskFeeRuleVersionV5 {
		return nil, fmt.Errorf("dispatch_bases belongs to fee rule %d, which is not in force", types.TaskFeeRuleVersionV5)
	}
	kept := make(map[[32]byte]bool, len(req.Entries))
	for _, entry := range req.Entries {
		dispatch := entry.GetDispatch()
		if dispatch == nil || dispatch.SignedOrder == nil || dispatch.WinnerTicket == nil {
			continue
		}
		digest, err := types.TaskOrderHash(dispatch.SignedOrder.Order)
		if err != nil {
			return nil, err
		}
		kept[digest] = dispatch.WinnerTicket.StickyRunCount > 1
	}
	anchors := make(map[[32]byte][]byte, len(req.DispatchBases))
	for i, basis := range req.DispatchBases {
		if basis == nil || len(basis.OrderDigest) != types.Hash32Len || len(basis.AnchorTaskId) != types.Hash32Len ||
			basis.Kind != types.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_RENEWAL {
			return nil, fmt.Errorf("dispatch_bases[%d] must be a renewal with an order digest and an anchor task", i)
		}
		digest := [32]byte(basis.OrderDigest)
		keptWorker, found := kept[digest]
		if !found {
			return nil, fmt.Errorf("dispatch_bases[%d] names no order of this message", i)
		}
		if !keptWorker {
			return nil, fmt.Errorf("dispatch_bases[%d] names an order that was drawn", i)
		}
		if _, duplicate := anchors[digest]; duplicate {
			return nil, fmt.Errorf("dispatch_bases[%d] names an order twice", i)
		}
		anchors[digest] = bytes.Clone(basis.AnchorTaskId)
	}
	return anchors, nil
}

// deriveDispatchBasis tells how the Worker of a task was chosen from the ticket
// the gateway signed and the Worker accepted:
//
//   - sticky_run_count 1: the draw chose it, DRAWN, if the draw done again on the
//     chain agrees with the record (attemptsFollowDraw), otherwise COMMERCIAL;
//   - above 1: the Worker was kept. The order at sticky_anchor_sequence of the
//     session is its anchor if it qualifies, then the anchor the message named;
//     with neither the task is COMMERCIAL.
//
// An anchor that does not qualify never fails the record.
func (k Keeper) deriveDispatchBasis(ctx context.Context, admission dispatchOrderAdmission, state types.DispatchRecordState) (types.TaskDispatchBasisState, error) {
	basis := types.TaskDispatchBasisState{
		TaskId: bytes.Clone(admission.taskID[:]), Kind: types.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_DRAWN,
		AnchorTaskIdOrZero32: make([]byte, types.Hash32Len),
	}
	if barred, err := k.barredFromEmission(ctx, admission.taskID[:], state.BuilderAddress); err != nil || barred {
		basis.Kind = types.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_COMMERCIAL
		return basis, err
	}
	if state.StickyRunCount == 1 {
		// The second case is a promoted Worker recorded as drawn.
		if !admission.followsDraw || state.StickyApplied && state.Winner.OperatorAddress == state.StickySnapshot.GetLastRecordWinner() {
			basis.Kind = types.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_COMMERCIAL
		}
		return basis, nil
	}
	sticky, err := types.DeriveTaskIDFromRawSession(admission.order.SessionId, state.StickyAnchorSequence)
	if err != nil {
		return basis, err
	}
	for _, anchor := range [][]byte{sticky[:], admission.renewalAnchor} {
		qualifies, err := k.qualifiesAsAnchor(ctx, anchor, admission, state.Winner.OperatorAddress)
		if err != nil {
			return basis, err
		}
		if qualifies {
			basis.Kind = types.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_RENEWAL
			basis.AnchorTaskIdOrZero32 = bytes.Clone(anchor)
			return basis, nil
		}
	}
	basis.Kind = types.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_COMMERCIAL
	return basis, nil
}

// qualifiesAsAnchor reports whether anchor is a drawn task of the same payer,
// session, model, profile version and Worker as the order being admitted. One
// session has one payer. A task whose rows are being removed is no anchor.
func (k Keeper) qualifiesAsAnchor(ctx context.Context, anchor []byte, admission dispatchOrderAdmission, worker string) (bool, error) {
	if len(anchor) != types.Hash32Len {
		return false, nil
	}
	key := types.NewTaskKey(anchor)
	basis, err := k.Econ.DispatchBasis.Get(ctx, key)
	if errIsNotFound(err) || (err == nil && basis.Kind != types.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_DRAWN) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if cleaning, err := k.TaskCleanupCursor.Has(ctx, key); err != nil || cleaning {
		return false, err
	}
	core, err := k.TaskCore.Get(ctx, key)
	if err != nil {
		return false, err
	}
	assignment, err := k.ReadTaskAssignment(ctx, key)
	if err != nil {
		return false, err
	}
	return core.UserAddress == admission.core.UserAddress && bytes.Equal(core.SessionId, admission.core.SessionId) &&
		bytes.Equal(core.ModelId, admission.core.ModelId) && core.ProfileVersion == admission.core.ProfileVersion &&
		assignment.WinnerWorker == worker, nil
}
