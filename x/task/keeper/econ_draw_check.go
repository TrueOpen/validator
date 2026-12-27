package keeper

import (
	"context"
	"fmt"
	"math"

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

// judgedDraw returns the record as a draw challenge judges it. Every order can be
// challenged, COMMERCIAL ones too: an order whose Workers do not stand where the draw
// put them earns no emission, but its gateway still chose who is paid for the work.
//
// asClaimed tells to judge it with claimedStickyParams too. A task without a basis is
// on an older fee rule and is judged as before.
func (k Keeper) judgedDraw(ctx context.Context, record types.DispatchRecordState) (judged types.DispatchRecordState, asClaimed bool, err error) {
	has, err := k.Econ.DispatchBasis.Has(ctx, types.NewTaskKey(record.TaskId))
	if err != nil || !has {
		return record, false, err
	}
	return withoutUnclaimedSticky(record), true, nil
}

// claimedStickyParams returns the parameters without the limits of stickiness when
// the record claims it. A gateway draws with the parameters it knows at the time,
// and the task is held to those in force when it is recorded, so a change of the
// limits in between is not the gateway's doing. The limits are enforced when the
// record comes in, on every order the last winner takes again. What is left is an
// order it was asked for first and did not take, where they change nothing.
func claimedStickyParams(record types.DispatchRecordState, params types.TaskParamsV1) types.TaskParamsV1 {
	if record.StickyApplied {
		params.Dispatch.StickyWindowBlocks, params.Dispatch.StickyMaxOrders = math.MaxUint64, math.MaxUint32
	}
	return params
}

// attemptsFollowDraw reports whether the attempts of a record follow the draw. The
// signatures on the ticket and the accept do not show that. The chain draws again
// from the VRF output it verified and the frozen weights: every member asked must
// stand at the rank the record gives it.
//
// The rosters are not on the chain, so who was available is the subject of the
// dispatch challenges. An upheld one takes the emission back; see
// overturnDispatchBasis.
func (k Keeper) attemptsFollowDraw(ctx context.Context, admission dispatchOrderAdmission, record types.DispatchRecordState) (bool, error) {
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
	if err != nil || sticky != record.StickyApplied {
		return false, err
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
