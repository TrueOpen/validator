package keeper

import (
	"context"
	"fmt"

	"github.com/TrueOpen/wire/dispatch"

	"github.com/TrueOpen/node/x/task/types"
)

// dispatchPool is a frozen candidate pool as one model profile sees it.
type dispatchPool struct {
	members []dispatch.RosterMember
	classes dispatchClasses
}

// dispatchPools keeps the pools one message has read. Every order of the message
// for the same profile and epoch uses the same frozen pool, and reading it costs
// a few store reads per member.
type dispatchPools map[string]dispatchPool

// orderBases is what the orders of one MsgRecordDispatch share for their dispatch
// basis: the anchors it names, by order digest, and the pools read so far.
type orderBases struct {
	anchors map[[32]byte][]byte
	pools   dispatchPools
}

func (k Keeper) dispatchPoolOf(ctx context.Context, pools dispatchPools, record types.DispatchRecordState, core types.TaskCoreState) (dispatchPool, error) {
	key := fmt.Sprintf("%x/%x/%d", record.CandidatePoolSnapshotId, core.ModelId, core.ProfileVersion)
	if pool, found := pools[key]; found {
		return pool, nil
	}
	members, classes, err := k.frozenDispatchPool(ctx, record, core)
	if err != nil {
		return dispatchPool{}, err
	}
	pool := dispatchPool{members: members, classes: classes}
	if pools != nil {
		pools[key] = pool
	}
	return pool, nil
}

// withoutUnclaimedSticky returns the record as the draw is judged under fee rule 5.
// A gateway may leave the last winner where the draw put it, for instance because
// it is busy: the plain draw favors nobody. Only a promotion the record claims has
// to be one the chain allows.
func withoutUnclaimedSticky(record types.DispatchRecordState) types.DispatchRecordState {
	if !record.StickyApplied {
		record.StickySnapshot = &types.DispatchStickySnapshotV1{}
	}
	return record
}

// drawClaim returns the record a draw challenge judges, or an error if there is
// nothing to challenge.
//
// Under fee rule 5 a gateway may order the Workers in another way than the draw, for
// a warm cache or to use a Worker with billing anomalies less. The chain sees that in
// the ranks when the order is recorded, and the order is COMMERCIAL: paid, without
// emission. That is all that follows from it. A draw challenge is for an order that
// claims a draw or a renewal and does not follow the rosters. The other kinds of
// dispatch challenge do not depend on the order of the Workers.
//
// A task without a basis is on an older fee rule and is judged as before.
func (k Keeper) drawClaim(ctx context.Context, record types.DispatchRecordState) (types.DispatchRecordState, error) {
	basis, err := k.Econ.DispatchBasis.Get(ctx, types.NewTaskKey(record.TaskId))
	if errIsNotFound(err) {
		return record, nil
	}
	if err != nil {
		return record, err
	}
	if basis.Kind == types.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_COMMERCIAL {
		return record, invalidDispatchChallengeProof("the order is commercial and claims no draw")
	}
	return withoutUnclaimedSticky(record), nil
}

// checkRecordedDraw reports whether the attempts of a record follow the draw. The
// signatures on the ticket and the accept do not show that. The chain draws again
// from the VRF output it verified and the frozen weights: every member asked must
// stand at the rank the record gives it.
//
// The rosters are not on the chain, so who was available is the subject of the
// dispatch challenges. An upheld one takes the emission back; see
// overturnDispatchBasis.
func (k Keeper) checkRecordedDraw(ctx context.Context, admission dispatchOrderAdmission, record types.DispatchRecordState) (bool, error) {
	pool, err := k.dispatchPoolOf(ctx, admission.pools, record, admission.core)
	if err != nil {
		return false, err
	}
	params, err := k.ParamsForTask(ctx, types.NewTaskKey(admission.taskID[:]))
	if err != nil {
		return false, err
	}
	// The rosters are not here, so a promotion the record claims is checked against
	// the pool only.
	order, sticky, err := dispatchExpectedOrder(sdkContextFrom(ctx).ChainID(), withoutUnclaimedSticky(record), pool.members, pool.members, pool.classes, params, admission.order.OrderSequence)
	if err != nil {
		return false, err
	}
	if sticky != record.StickyApplied || sticky && record.Winner.OperatorAddress == record.StickySnapshot.GetLastRecordWinner() {
		// The second case is a promoted Worker recorded as drawn.
		return false, nil
	}
	for _, round := range record.Rounds {
		for _, attempt := range round.Attempts {
			if uint64(attempt.Rank) >= uint64(len(order)) || order[attempt.Rank] != attempt.Member.Slot {
				return false, nil
			}
			member, found := dispatchPoolMember(pool.members, attempt.Member.Slot)
			if !found || member.SlotVersion != attempt.Member.SlotVersion || member.OperatorAddress != attempt.Member.OperatorAddress {
				return false, nil
			}
		}
	}
	return true, nil
}
