package keeper

import (
	"errors"

	sdk "github.com/cosmos/cosmos-sdk/types"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	"github.com/TrueOpen/node/x/task/types"
)

// errCandidateNotApplicable skips a stale Verifier offer without rejecting the
// other independently valid handraises in the same proposal.
var errCandidateNotApplicable = errors.New("candidate handraise is not currently eligible")

type candidateSigningDigest struct {
	Slot   uint32
	Digest []byte
}

// modelStatusForTask is the model status an accepted task is checked under. Its
// model may have been delisted since, which must not stop its verification.
func (k Keeper) modelStatusForTask(ctx sdk.Context, core types.TaskCoreState) hubtypes.ModelStatus {
	if hub, ok := k.hubKeeper.(types.TaskModelStatusKeeper); ok {
		return hub.GetModelStatusForTask(ctx, core.TaskId, core.ModelId)
	}
	return k.hubKeeper.GetModelStatus(ctx, core.ModelId)
}

func isParentModelOpenForProfile(status hubtypes.ModelProfileStatus) bool {
	return status == hubtypes.ModelStatusRegistered || status == hubtypes.ModelStatusActive
}
