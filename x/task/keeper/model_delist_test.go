package keeper

import (
	"bytes"
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	hubkeeper "github.com/TrueOpen/node/x/hub/keeper"
	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// Without this the Task keeper would silently fall back to the live status.
var _ types.TaskModelStatusKeeper = hubkeeper.Keeper{}

// delisting is the Hub's answer once the proposer delisted the model: only the
// accepted order still sees it registered.
type delisting struct{ accepted []byte }

func (d delisting) forTask(taskID []byte) hubtypes.ModelStatus {
	if bytes.Equal(d.accepted, taskID) {
		return hubtypes.ModelStatusRegistered
	}
	return hubtypes.ModelStatusDelisted
}

type delistedPanelHub struct {
	panelHubStub
	delisting
}

func (delistedPanelHub) GetModelStatus(sdk.Context, []byte) hubtypes.ModelStatus {
	return hubtypes.ModelStatusDelisted
}
func (h delistedPanelHub) GetModelStatusForTask(_ sdk.Context, taskID, _ []byte) hubtypes.ModelStatus {
	return h.forTask(taskID)
}

type delistedVerifierHub struct {
	jailAdmissionHubStub
	delisting
}

func (delistedVerifierHub) GetModelStatus(sdk.Context, []byte) hubtypes.ModelStatus {
	return hubtypes.ModelStatusDelisted
}
func (h delistedVerifierHub) GetModelStatusForTask(_ sdk.Context, taskID, _ []byte) hubtypes.ModelStatus {
	return h.forTask(taskID)
}

// An order accepted before its model was delisted gets its panel, its verdict and
// its settlement.
func TestDelistedModelStillVerifiesAndSettlesAcceptedOrder(t *testing.T) {
	stage := func(t *testing.T, accepted func([]byte) []byte) *anchorPanelFixture {
		f := newTunedAnchorPanelFixture(t, 4_000, 6, func(*types.TaskParamsV1) {}, func(base *anchorOnlyFixture) {
			base.keeper.hubKeeper = delistedPanelHub{base.keeper.hubKeeper.(panelHubStub), delisting{accepted(base.taskID)}}
			base.server = msgServer{k: base.keeper}
		})
		f.openAndProveSampled(t, f.audit)
		f.reload(t)
		return f
	}
	t.Run("accepted order", func(t *testing.T) {
		f := stage(t, func(taskID []byte) []byte { return taskID })
		f.publish(t, votePass)
		f.requireAuditedPaid(t, f.settlePublished(t))
	})
	t.Run("the live status would leave it without a panel", func(t *testing.T) {
		f := stage(t, func([]byte) []byte { return nil })
		core, err := f.keeper.TaskCore.Get(f.ctx, f.taskKey)
		require.NoError(t, err)
		assignment, err := f.keeper.ReadTaskAssignment(f.ctx, f.taskKey)
		require.NoError(t, err)
		raw, operator, err := f.keeper.canonicalAddress("operator", f.candidates[0])
		require.NoError(t, err)
		_, err = f.keeper.loadAnchorPanelEligibilityFacts(f.ctx, core, assignment, raw, operator, f.keeper.hubKeeper.GetHubParams(sdk.UnwrapSDKContext(f.ctx)))
		require.ErrorContains(t, err, "profile is not available")
	})
}

func TestDelistedModelKeepsVerifiersOfAcceptedOrder(t *testing.T) {
	f := initInternalFixture(t)
	ctx := sdk.WrapSDKContext(sdk.UnwrapSDKContext(f.ctx).WithBlockHeight(10))
	accepted := bytes32(0x51)
	hub := delistedVerifierHub{jailAdmissionHubStub{bondStatus: hubtypes.ServiceBondStatusActive}, delisting{accepted}}
	f.keeper.hubKeeper = hub
	raw := bytes.Repeat([]byte{0x61}, 20)
	assignment := types.TaskAssignmentState{MinStakeSnapshot: shared.NewAmount(1_000_000)}
	for _, tc := range []struct {
		taskID []byte
		pass   bool
	}{{accepted, true}, {bytes32(0x52), false}} {
		core := types.TaskCoreState{TaskId: tc.taskID, ModelId: bytes32(0x6d), ProfileVersion: 1, OrderValue: shared.NewAmount(1)}
		_, err := f.keeper.loadVerifierEligibilityFacts(ctx, core, assignment, raw, sdk.AccAddress(raw).String(), hub.GetHubParams(sdk.UnwrapSDKContext(ctx)))
		if tc.pass {
			require.NoError(t, err)
		} else {
			require.ErrorContains(t, err, "profile is not available")
		}
	}
}
