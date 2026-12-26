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
	// Whether the last winner was on the first roster decides its promotion. It
	// was, if the record says it was promoted or if it won.
	var first []dispatch.RosterMember
	if last := record.StickySnapshot.GetLastRecordWinner(); last != "" && (record.StickyApplied || record.Winner.OperatorAddress == last) {
		first = pool.members
	}
	order, sticky, err := dispatchExpectedOrder(sdkContextFrom(ctx).ChainID(), record, first, pool.members, pool.classes, params, admission.order.OrderSequence)
	if err != nil {
		return false, err
	}
	if sticky != record.StickyApplied || sticky && record.Winner.OperatorAddress == record.StickySnapshot.GetLastRecordWinner() {
		// The second case is a kept Worker recorded as drawn.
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
