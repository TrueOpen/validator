package keeper

import (
	"context"
	"fmt"

	"cosmossdk.io/collections"

	internaltypes "github.com/TrueOpen/node/x/task/internal/types"
	"github.com/TrueOpen/node/x/task/types"
)

func dispatchClaimWorkerKey(state internaltypes.DispatchCompensationClaimStoreState) types.DispatchClaimByWorkerKeyTriple {
	return collections.Join3(state.WorkerOperatorAddress, state.ClaimedHeight, state.DispatchTicketHash)
}

// checkDispatchClaimLimit refuses a claim of a Worker that has registered
// max_worker_claims_per_window claims in the last worker_claim_window_blocks,
// this block included. The claim is not consumed: the window is no longer than
// the claim window, so it can be sent again. It holds with and without a bond.
// It reads at most max_worker_claims_per_window index rows. Claims registered
// before the index existed are not counted.
func (k Keeper) checkDispatchClaimLimit(ctx context.Context, worker string, height uint64, params types.DispatchParamsV1) error {
	limit := params.MaxWorkerClaimsPerWindow
	if limit == 0 {
		return nil
	}
	key, err := k.sessionAddressToStore("claim Worker", worker)
	if err != nil {
		return err
	}
	var first uint64
	if height >= params.WorkerClaimWindowBlocks {
		first = height - params.WorkerClaimWindowBlocks + 1
	}
	var count uint32
	rows := new(collections.Range[types.DispatchClaimByWorkerKeyTriple]).
		StartInclusive(collections.TripleSuperPrefix[[]byte, uint64, []byte](key, first)).
		EndExclusive(collections.TripleSuperPrefix[[]byte, uint64, []byte](key, height+1))
	if err := k.DispatchClaimByWorker.Walk(ctx, rows, func(types.DispatchClaimByWorkerKeyTriple) (bool, error) {
		count++
		return count >= limit, nil
	}); err != nil {
		return err
	}
	if count >= limit {
		return rejectDispatch(types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_COMPENSATION_CLAIM_LIMIT,
			fmt.Errorf("the Worker has registered %d claims in the last %d blocks", count, params.WorkerClaimWindowBlocks))
	}
	return nil
}
