package keeper

import (
	"context"
	"fmt"

	storetypes "cosmossdk.io/store/types"
	sdk "github.com/cosmos/cosmos-sdk/types"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// The check order of the Hub's admission check. It is an ordinary order that a gateway
// sends and pays for, with four differences: its winner has no weight yet, it is always
// verified, what it shows about the Worker goes to the admission check instead of to
// faults, penalties and scores, and nobody else has a claim to it.

// AdmissionCheckHub is the part of the Hub that keeps the checks.
type AdmissionCheckHub interface {
	AdmissionCheckWaits(ctx context.Context, operator string, modelID []byte) (bool, error)
	StartAdmissionCheck(ctx context.Context, operator string, modelID, taskID []byte, height uint64) error
	ConcludeAdmissionCheck(ctx context.Context, operator string, modelID, taskID []byte, reason hubtypes.AdmissionCheckReason, height uint64) error
	DropAdmissionChecks(ctx context.Context, operator string, reason hubtypes.AdmissionCheckReason) error
}

func (k Keeper) admissionCheckHub() (AdmissionCheckHub, error) {
	hub, ok := k.hubKeeper.(AdmissionCheckHub)
	if !ok {
		return nil, fmt.Errorf("the Hub keeper has no admission check")
	}
	return hub, nil
}

// isAdmissionCheckOrder tells whether a record that names a winner without weight is the
// check order this Worker waits for. Whatever else keeps the Worker out of the draw
// keeps it out here too.
func (k Keeper) isAdmissionCheckOrder(ctx context.Context, modelID []byte, winner string, pool hubtypes.CandidatePoolSnapshotState, inputs *hubtypes.CandidateWeightInputsV1, profile *hubtypes.CandidateProfileWeightInputV1) (bool, error) {
	unchecked, err := k.lacksOnlyAdmissionCheck(ctx, pool, inputs, profile)
	if err != nil || !unchecked {
		return false, err
	}
	hub, err := k.admissionCheckHub()
	if err != nil {
		return false, err
	}
	return hub.AdmissionCheckWaits(ctx, winner, modelID)
}

// lacksOnlyAdmissionCheck tells whether nothing else than the check keeps a member of a
// pool out of the draw of a profile.
func (k Keeper) lacksOnlyAdmissionCheck(ctx context.Context, pool hubtypes.CandidatePoolSnapshotState, inputs *hubtypes.CandidateWeightInputsV1, profile *hubtypes.CandidateProfileWeightInputV1) (bool, error) {
	if k.hubKeeper.GetHubParams(sdkContextFrom(ctx)).AdmissionCheckRule == 0 || profile == nil || profile.InferenceCapable {
		return false, nil
	}
	checked := *profile
	checked.InferenceCapable = true
	weight, err := hubtypes.FrozenWorkerCandidateWeight(pool, inputs, &checked)
	return weight != 0, err
}

// isAdmissionCheckTicket tells whether a ticket without a record offered a check order.
// The pool of a ticket is kept until nothing can be claimed for it any more; without the
// pool the ticket counts as an ordinary one.
func (k Keeper) isAdmissionCheckTicket(ctx context.Context, order types.TaskOrderV3, ticket *types.DispatchTicketV1) (bool, error) {
	// Off, the rule changes no gas.
	free := sdkContextFrom(ctx).WithGasMeter(storetypes.NewInfiniteGasMeter())
	if k.hubKeeper.GetHubParams(free).AdmissionCheckRule == 0 {
		return false, nil
	}
	pool, found := k.hubKeeper.GetCandidatePoolSnapshot(sdkContextFrom(ctx), ticket.CandidatePoolSnapshotId)
	if !found || pool.PublishedHeight == 0 {
		return false, nil
	}
	member, _, err := k.hubKeeper.ResolveCandidatePoolMember(ctx, pool.SnapshotId, ticket.Target.Slot)
	if err != nil || member.OperatorAddress != ticket.Target.OperatorAddress || member.WeightInputs == nil {
		return false, nil
	}
	return k.lacksOnlyAdmissionCheck(ctx, pool, member.WeightInputs, snapshotProfileInput(member.WeightInputs, order.ModelId, order.ProfileVersion))
}

// isAdmissionCheckTask reads the mark of the record, which is kept as long as the task.
// The read costs gas only when the mark is there.
func (k Keeper) isAdmissionCheckTask(ctx context.Context, taskID []byte) (bool, error) {
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	meter := storetypes.NewInfiniteGasMeter()
	stored, err := k.DispatchRecord.Get(sdk.WrapSDKContext(sdkCtx.WithGasMeter(meter)), taskID)
	if errIsNotFound(err) {
		return false, nil
	}
	if err != nil || !stored.AdmissionCheck {
		return false, err
	}
	sdkCtx.GasMeter().ConsumeGas(meter.GasConsumed(), "task admission check mark")
	return true, nil
}

func (k Keeper) concludeAdmissionCheck(ctx context.Context, taskID, modelID []byte, worker string, reason hubtypes.AdmissionCheckReason, height uint64) error {
	hub, err := k.admissionCheckHub()
	if err != nil {
		return err
	}
	return hub.ConcludeAdmissionCheck(ctx, worker, modelID, taskID, reason, height)
}

// admissionCheckReason is what the conclusion of an audit says about the Worker.
func admissionCheckReason(conclusion types.AuditConclusionV1) hubtypes.AdmissionCheckReason {
	switch conclusion {
	case types.AuditConclusionV1_AUDIT_CONCLUSION_V1_PASS:
		return hubtypes.AdmissionCheckReason_ADMISSION_CHECK_REASON_UNSPECIFIED
	case types.AuditConclusionV1_AUDIT_CONCLUSION_V1_HARD_REJECT:
		return hubtypes.AdmissionCheckReason_ADMISSION_CHECK_REASON_RESULT_REFUSED
	case types.AuditConclusionV1_AUDIT_CONCLUSION_V1_WORKER_MATERIAL_EXPIRED:
		return hubtypes.AdmissionCheckReason_ADMISSION_CHECK_REASON_NO_RESULT
	default:
		return hubtypes.AdmissionCheckReason_ADMISSION_CHECK_REASON_INCONCLUSIVE
	}
}

// AdmissionEnvClass returns the environment class a Worker declared, for the Hub.
func (k Keeper) AdmissionEnvClass(ctx context.Context, operator string, modelID []byte) (string, error) {
	if err := k.v1RequireOn(ctx); err != nil {
		return "", err
	}
	env, err := k.v1OperatorEnvClass(ctx, operator)
	if err != nil {
		return "", err
	}
	hub, ok := k.v1Hub()
	if !ok {
		return "", fmt.Errorf("the Hub keeper does not support the V1 audit")
	}
	config, found, err := hub.GetModelAuditConfig(ctx, modelID)
	if err != nil {
		return "", err
	}
	for _, id := range config.AllowedEnvClassIds {
		if found && env != "" && id == env {
			return env, nil
		}
	}
	return "", fmt.Errorf("the operator declared no environment class that the model allows")
}

// requireV1ForNoBond refuses to run without the V1 protocol what relies on it: without a
// bond only its Verifier selection keeps to bonded nodes, and only it can verify a check
// order.
func (k Keeper) requireV1ForNoBond(ctx context.Context) error {
	params := k.hubKeeper.GetHubParams(sdkContextFrom(ctx))
	if params.WaivedBond != 0 || params.AdmissionCheckRule != 0 {
		return fmt.Errorf("no_bond of the Hub needs the V1 protocol")
	}
	return nil
}

// refuseAdmissionCheckChallenge refuses the challenges that rest on the draw, which a
// check order does not follow.
func refuseAdmissionCheckChallenge(record types.DispatchRecordState, kind shared.DispatchChallengeKindV1) error {
	if record.AdmissionCheck && kind != shared.DispatchChallengeKindV1_DISPATCH_CHALLENGE_KIND_V1_DOUBLE_DISPATCH {
		return invalidDispatchChallengeProof("the order of an admission check follows no draw")
	}
	return nil
}
