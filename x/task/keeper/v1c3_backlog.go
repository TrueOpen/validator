package keeper

import (
	"context"
	"fmt"

	"cosmossdk.io/collections"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	"github.com/TrueOpen/node/x/task/types"
)

// V1 protocol, C3: the reference backlog of a (model, environment class),
// the dispatch pause it triggers, lost reference coverage, and the dispatch
// admission rules that follow from them (§3.1 第 4 条, R3-08, R3-10).

func v1BacklogKey(modelID []byte, env string) collections.Pair[types.Hash32Key, types.Hash32Key] {
	return collections.Join(types.Hash32Key(modelID), types.Hash32Key(types.V1EnvClassHash(env)))
}

// v1Backlog reads the backlog row of a pair (a fresh row when none).
func (k Keeper) v1Backlog(ctx context.Context, modelID []byte, env string) (types.ModelEnvVerifyBacklogState, error) {
	backlog, err := k.V1C3.Backlog.Get(ctx, v1BacklogKey(modelID, env))
	if errIsNotFound(err) {
		return types.ModelEnvVerifyBacklogState{ModelId: v1CloneBytes(modelID), EnvClassId: env}, nil
	}
	return backlog, err
}

func (k Keeper) v1SetBacklog(ctx context.Context, backlog types.ModelEnvVerifyBacklogState) error {
	return k.V1C3.Backlog.Set(ctx, v1BacklogKey(backlog.ModelId, backlog.EnvClassId), backlog)
}

// v1PauseLine is T_pause = max(min_ref_backlog_pause_floor, C). With
// force_reference_majority on C counts the reference Verifiers that may check the
// latest profile of the model; with it off, the independent Verifiers of the
// latest pool snapshot of the pair, which is one read for every task that is held
// up. The snapshot may be old while no order is admitted: the line then stays
// where it was, and v1RefreshIndependentCoverage, which counts the Verifiers that
// are eligible now, lifts the pause or records the lost coverage.
func (k Keeper) v1PauseLine(ctx context.Context, modelID []byte, env string, params types.TaskParamsV1) (line, capacity uint64, err error) {
	if !params.Verification.ForceReferenceMajority {
		snapshot, _, err := k.v1LatestPoolSnapshot(ctx, modelID, env)
		if err != nil {
			return 0, 0, err
		}
		for _, entry := range snapshot.Entries {
			capacity += entry.Capacity
		}
		return max(uint64(params.Verification.MinRefBacklogPauseFloor), capacity), capacity, nil
	}
	refs, err := k.v1CoveringReferences(ctx, modelID, env)
	if err != nil {
		return 0, 0, err
	}
	hub, err := k.v1C3Hub()
	if err != nil {
		return 0, 0, err
	}
	rule, err := k.v1ReferenceBondRule(ctx, hub, modelID, 0, params)
	if err != nil {
		return 0, 0, err
	}
	for _, ref := range refs {
		bond, exists, err := hub.V1VerifierBond(ctx, ref.OperatorAddress)
		if err != nil {
			return 0, 0, err
		}
		if !rule.admits(bond, exists) {
			continue
		}
		capacity += v1VerifierCapacity(bond, exists, params)
	}
	return max(uint64(params.Verification.MinRefBacklogPauseFloor), capacity), capacity, nil
}

// v1BacklogReferenceEnter counts a task that is held up, waiting for free seats or
// for the votes of its substitutes, in ref_arb_inflight, and
// pauses new dispatch of the pair once ref_arb_inflight reaches T_pause.
func (k Keeper) v1BacklogReferenceEnter(ctx context.Context, modelID []byte, env string, params types.TaskParamsV1, height uint64) error {
	backlog, err := k.v1Backlog(ctx, modelID, env)
	if err != nil {
		return err
	}
	backlog.RefArbInflight++
	line, _, err := k.v1PauseLine(ctx, modelID, env, params)
	if err != nil {
		return err
	}
	if !backlog.PausedNewDispatch && backlog.RefArbInflight >= line {
		backlog.PausedNewDispatch, backlog.PausedAtHeight = true, height
		backlog.PauseReason = types.V1BacklogPauseReasonReference
		backlog.PauseSeq++
		if err := emitTypedEvent(ctx, &types.EventModelEnvDispatchPaused{
			ModelId: v1CloneBytes(modelID), EnvClassId: env, Reason: types.V1BacklogPauseReasonReference, Height: height,
		}); err != nil {
			return err
		}
	}
	return k.v1SetBacklog(ctx, backlog)
}

// v1BacklogReferenceTimeout counts a task that ended without seats or without a
// majority.
func (k Keeper) v1BacklogReferenceTimeout(ctx context.Context, modelID []byte, env string) error {
	backlog, err := k.v1Backlog(ctx, modelID, env)
	if err != nil {
		return err
	}
	backlog.ReferenceTimeouts++
	return k.v1SetBacklog(ctx, backlog)
}

// v1BacklogPanelClosed releases a concluded panel's counts and lifts the
// backlog pause once C_ref > 0 and ref_arb_inflight <= T_pause / 2.
func (k Keeper) v1BacklogPanelClosed(ctx context.Context, panel types.V1PanelAssignmentState, params types.TaskParamsV1, height uint64) error {
	backlog, err := k.v1Backlog(ctx, panel.ModelId, panel.RequiredEnvClassId)
	if err != nil {
		return err
	}
	if backlog.InflightPanels > 0 {
		backlog.InflightPanels--
	}
	held := panel.Stage == types.V1PanelStageV1_V1_PANEL_STAGE_V1_REFERENCE || panel.ReferenceRequestedHeight != 0
	if err := k.v1BacklogReferenceLeave(ctx, &backlog, held, params, height); err != nil {
		return err
	}
	return k.v1SetBacklog(ctx, backlog)
}

// v1BacklogReferenceLeave takes a task that is no longer held up out of the
// backlog (left), and lifts the pause once ref_arb_inflight <= T_pause / 2. The
// caller stores the row.
func (k Keeper) v1BacklogReferenceLeave(ctx context.Context, backlog *types.ModelEnvVerifyBacklogState, left bool, params types.TaskParamsV1, height uint64) error {
	if left && backlog.RefArbInflight > 0 {
		backlog.RefArbInflight--
	}
	if !backlog.PausedNewDispatch {
		return nil
	}
	line, capacity, err := k.v1PauseLine(ctx, backlog.ModelId, backlog.EnvClassId, params)
	if err != nil || capacity == 0 || backlog.RefArbInflight > line/2 {
		return err
	}
	return k.v1ResumeBacklog(ctx, backlog, height)
}

// v1RefreshCoverage updates the coverage of one pair after the reference
// registry changed: covered sets ever_covered and clears the lost-coverage
// height; a pair that was covered and lost its last active reference records
// the height (R3-08) and counts a pause. A covered pair whose backlog pause
// now meets the resume rule (C_ref > 0 and ref_arb_inflight <= T_pause / 2)
// resumes at once (M2), not only when one of its panels closes.
//
// With force_reference_majority off the pair is covered by its independent
// Verifiers instead (v1RefreshIndependentCoverage), and a change of the reference
// registry changes nothing.
func (k Keeper) v1RefreshCoverage(ctx context.Context, modelID []byte, env string, height uint64) error {
	params, err := k.v1C2Params(ctx)
	if err != nil {
		return err
	}
	if params.Verification.V1ProtocolEnabled && !params.Verification.ForceReferenceMajority {
		return nil
	}
	refs, err := k.v1CoveringReferences(ctx, modelID, env)
	if err != nil {
		return err
	}
	backlog, err := k.v1Backlog(ctx, modelID, env)
	if err != nil {
		return err
	}
	if len(refs) > 0 && backlog.PausedNewDispatch {
		line, capacity, err := k.v1PauseLine(ctx, modelID, env, params)
		if err != nil {
			return err
		}
		if capacity > 0 && backlog.RefArbInflight <= line/2 {
			if err := k.v1ResumeBacklog(ctx, &backlog, height); err != nil {
				return err
			}
			if err := k.v1SetBacklog(ctx, backlog); err != nil {
				return err
			}
		}
	}
	changed, err := v1NoteCoverage(ctx, &backlog, len(refs) > 0, height)
	if err != nil || !changed {
		return err
	}
	return k.v1SetBacklog(ctx, backlog)
}

// v1NoteCoverage records in the row whether the pair is covered now: covered sets
// ever_covered and clears the lost-coverage height; a pair that was covered and is
// not any more records the height and counts a pause. changed reports a row to
// store.
func v1NoteCoverage(ctx context.Context, backlog *types.ModelEnvVerifyBacklogState, covered bool, height uint64) (changed bool, err error) {
	switch {
	case covered:
		if backlog.EverCovered && backlog.UncoveredSinceHeight == 0 {
			return false, nil
		}
		wasUncovered := backlog.UncoveredSinceHeight != 0
		backlog.EverCovered, backlog.UncoveredSinceHeight = true, 0
		if wasUncovered {
			if err := emitTypedEvent(ctx, &types.EventModelEnvDispatchResumed{
				ModelId: v1CloneBytes(backlog.ModelId), EnvClassId: backlog.EnvClassId, Reason: types.V1BacklogPauseReasonUncovered, Height: height,
			}); err != nil {
				return false, err
			}
		}
	case backlog.EverCovered && backlog.UncoveredSinceHeight == 0:
		backlog.UncoveredSinceHeight = height
		backlog.PauseSeq++
		if err := emitTypedEvent(ctx, &types.EventModelEnvDispatchPaused{
			ModelId: v1CloneBytes(backlog.ModelId), EnvClassId: backlog.EnvClassId, Reason: types.V1BacklogPauseReasonUncovered, Height: height,
		}); err != nil {
			return false, err
		}
	default:
		return false, nil
	}
	return true, nil
}

// v1IndependentCoverState is what the independent Verifiers of a (model,
// environment class) amount to at one height.
type v1IndependentCoverState struct {
	// entities are the eligible Verifiers grouped by shared addresses.
	entities uint64
	// capacity is the sum of their in-flight caps.
	capacity uint64
}

// v1IndependentCover counts the independent Verifiers of the pair that are
// eligible now: the operators of the class pool (at most V1MaxVerifiersPerEnvClass)
// that pass v1VerifierEligible for the model, free or not, less the reference
// Verifiers.
func (k Keeper) v1IndependentCover(ctx context.Context, modelID []byte, env string, params types.TaskParamsV1, height uint64) (v1IndependentCoverState, error) {
	var cover v1IndependentCoverState
	if env == "" {
		return cover, nil
	}
	check, err := k.v1PoolEligibilityAt(ctx, height)
	if err != nil {
		return cover, err
	}
	operators, err := k.v1ClassPool(ctx, env)
	if err != nil {
		return cover, err
	}
	var candidates []v1Candidate
	for _, operator := range operators {
		if raw, err := k.addressCodec.StringToBytes(operator); err == nil {
			if isRef, _ := k.V1C3.Reference.Has(ctx, raw); isRef {
				continue
			}
		}
		candidate, ok := k.v1VerifierEligible(ctx, check.hub, operator, modelID, check.minBond, check.epoch, params)
		if !ok {
			continue
		}
		candidates = append(candidates, candidate)
		cover.capacity += candidate.capacity
	}
	cover.entities = uint64(len(v1GroupEntities(candidates, nil)))
	return cover, nil
}

// v1RefreshIndependentCoverage is v1RefreshCoverage of a chain with
// force_reference_majority off: the pair is covered while at least
// min_independent_verifiers_pure entities are eligible Verifiers of it. It also
// lifts a backlog pause that meets the resume rule (C > 0 and ref_arb_inflight <=
// T_pause / 2), so that a pair whose held-up tasks all ended at their deadlines
// takes orders again without waiting for a panel to close.
//
// It runs for every pair that has a row once in V1CoverageIntervalBlocks
// (v1RunCoverage), and at the admission of the first order of a pair.
func (k Keeper) v1RefreshIndependentCoverage(ctx context.Context, modelID []byte, env string, params types.TaskParamsV1, height uint64) error {
	cover, err := k.v1IndependentCover(ctx, modelID, env, params, height)
	if err != nil {
		return err
	}
	backlog, err := k.v1Backlog(ctx, modelID, env)
	if err != nil {
		return err
	}
	covered := cover.entities >= uint64(params.Verification.MinIndependentVerifiersPure)
	resumed := false
	if covered && backlog.PausedNewDispatch {
		line := max(uint64(params.Verification.MinRefBacklogPauseFloor), cover.capacity)
		if cover.capacity > 0 && backlog.RefArbInflight <= line/2 {
			if err := k.v1ResumeBacklog(ctx, &backlog, height); err != nil {
				return err
			}
			resumed = true
		}
	}
	changed, err := v1NoteCoverage(ctx, &backlog, covered, height)
	if err != nil || (!changed && !resumed) {
		return err
	}
	return k.v1SetBacklog(ctx, backlog)
}

// v1RunCoverage is the EndBlock step of a chain with force_reference_majority
// off: it looks at the coverage of the pairs whose turn it is. The rows of the
// backlog are split by the first byte of the model id into
// V1CoverageIntervalBlocks parts, and only the rows of one part are read in a
// block, so every pair is looked at once in that many blocks whatever their
// number. A pair costs one eligibility check of each operator of its class pool.
func (k Keeper) v1RunCoverage(ctx context.Context, height uint64) error {
	params, err := k.v1C2Params(ctx)
	if err != nil {
		return err
	}
	if !params.Verification.V1ProtocolEnabled || params.Verification.ForceReferenceMajority {
		return nil
	}
	first, last := v1CoverageTurn(height)
	from, zero := make([]byte, types.Hash32Len), make([]byte, types.Hash32Len)
	from[0] = first
	rows := new(collections.Range[collections.Pair[types.Hash32Key, types.Hash32Key]]).
		StartInclusive(collections.Join(types.Hash32Key(from), types.Hash32Key(zero)))
	if last != 0xff {
		to := make([]byte, types.Hash32Len)
		to[0] = last + 1
		rows = rows.EndExclusive(collections.Join(types.Hash32Key(to), types.Hash32Key(zero)))
	}
	iter, err := k.V1C3.Backlog.Iterate(ctx, rows)
	if err != nil {
		return err
	}
	type pair struct {
		model []byte
		env   string
	}
	var due []pair
	for ; iter.Valid(); iter.Next() {
		row, err := iter.Value()
		if err != nil {
			_ = iter.Close()
			return err
		}
		due = append(due, pair{model: row.ModelId, env: row.EnvClassId})
	}
	if err := iter.Close(); err != nil {
		return err
	}
	for _, p := range due {
		if err := k.v1RefreshIndependentCoverage(ctx, p.model, p.env, params, height); err != nil {
			return err
		}
	}
	return nil
}

// v1CoverageTurn is the range of first bytes of the model ids whose pairs are
// looked at in the block of height.
func v1CoverageTurn(height uint64) (first, last byte) {
	width := uint64(256) / types.V1CoverageIntervalBlocks
	turn := height % types.V1CoverageIntervalBlocks
	return byte(turn * width), byte(turn*width + width - 1)
}

// v1OperatorEnvClass is the environment class an operator declared, or "".
func (k Keeper) v1OperatorEnvClass(ctx context.Context, operator string) (string, error) {
	raw, err := k.addressCodec.StringToBytes(operator)
	if err != nil {
		return "", nil
	}
	state, err := k.V1C3.EnvClass.Get(ctx, raw)
	if errIsNotFound(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return state.EnvClassId, nil
}

// v1AdmitDispatch is the C3 part of V1 dispatch admission:
//
//   - the Worker is not locked to the Verifier role (WORKER_ROLE_LOCKED);
//   - with service.enforce_third_party_validator_miner_sep, the Worker's
//     address set touches no bonded validator outside the operator's exempt
//     list (THIRD_PARTY_VALIDATOR);
//   - the Worker declared an environment class the model allows
//     (ENV_CLASS_NOT_ALLOWED), which a reference Verifier has covered, or with
//     force_reference_majority off min_independent_verifiers_pure entities of
//     independent Verifiers (MODEL_ENV_UNCOVERED);
//   - with force_reference_majority off, min_independent_verifiers_pure
//     entities of the pair's pool snapshot are apart from the Worker, unless
//     the pair has too few for every Worker (WORKER_VERIFIERS_LINKED;
//     v1WorkerCover);
//   - while the pair is paused (backlog) or lost its coverage, only an order
//     issued by the cut-off height H_cut (the smaller non-zero of the two)
//     plus pause_propagation_grace_blocks is admitted, and only until
//     H_cut + grace + record_deadline_blocks (R3-08; the issue height is the
//     order's earliest_submit_height, R3-10): MODEL_ENV_BACKLOG_PAUSED or
//     MODEL_ENV_UNCOVERED after the cause that set H_cut.
//
// An admitted record freezes the Worker's environment class and address set
// on the task (S1: the panel is drawn for the frozen class only) and
// refreshes the pair's pool snapshot when it is stale (H2).
func (k Keeper) v1AdmitDispatch(ctx context.Context, taskKey types.TaskKey, worker string, modelID []byte, earliestSubmitHeight, height uint64, params types.TaskParamsV1) error {
	hub, err := k.v1C3Hub()
	if err != nil {
		return rejectDispatch(types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_MODEL_PROFILE_UNAVAILABLE, err)
	}
	bond, _, err := hub.V1VerifierBond(ctx, worker)
	if err != nil {
		return err
	}
	if bond.RoleLock == hubtypes.ServiceRoleLockV1_SERVICE_ROLE_LOCK_V1_VERIFIER {
		return rejectDispatch(types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_WORKER_ROLE_LOCKED,
			fmt.Errorf("an operator locked to the Verifier role takes no Worker order"))
	}
	hubParams, err := hub.V1HubParams(ctx)
	if err != nil {
		return err
	}
	if hubParams.Service.EnforceThirdPartyValidatorMinerSep {
		if err := k.v1RequireWorkerValidatorSeparation(ctx, hub, worker); err != nil {
			return rejectDispatch(types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_THIRD_PARTY_VALIDATOR, err)
		}
	}
	env, err := k.v1OperatorEnvClass(ctx, worker)
	if err != nil {
		return err
	}
	audit, ok := k.v1Hub()
	if !ok {
		return rejectDispatch(types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_MODEL_PROFILE_UNAVAILABLE,
			fmt.Errorf("the Hub keeper does not support the V1 audit"))
	}
	config, found, err := audit.GetModelAuditConfig(ctx, modelID)
	if err != nil {
		return err
	}
	allowed := false
	if found {
		for _, id := range config.AllowedEnvClassIds {
			if id == env && env != "" {
				allowed = true
			}
		}
	}
	if !allowed {
		return rejectDispatch(types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_ENV_CLASS_NOT_ALLOWED,
			fmt.Errorf("the Worker's environment class is not allowed for the model"))
	}
	backlog, err := k.v1Backlog(ctx, modelID, env)
	if err != nil {
		return err
	}
	if !backlog.EverCovered && !params.Verification.ForceReferenceMajority {
		// The first order of a pair: nothing has looked at its Verifiers yet.
		if err := k.v1RefreshIndependentCoverage(ctx, modelID, env, params, height); err != nil {
			return err
		}
		if backlog, err = k.v1Backlog(ctx, modelID, env); err != nil {
			return err
		}
	}
	if !backlog.EverCovered {
		return rejectDispatch(types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_MODEL_ENV_UNCOVERED,
			fmt.Errorf("the Verifiers of the model and environment class never covered it"))
	}
	cut, code := uint64(0), types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_MODEL_ENV_BACKLOG_PAUSED
	if backlog.PausedNewDispatch {
		cut = backlog.PausedAtHeight
	}
	if backlog.UncoveredSinceHeight != 0 && (cut == 0 || backlog.UncoveredSinceHeight < cut) {
		cut, code = backlog.UncoveredSinceHeight, types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_MODEL_ENV_UNCOVERED
	}
	if cut != 0 {
		grace, overflow := checkedHeightAdd(cut, params.Verification.PausePropagationGraceBlocks)
		if overflow {
			return rejectDispatch(code, fmt.Errorf("pause grace overflows"))
		}
		last, overflow := checkedHeightAdd(grace, params.Dispatch.RecordDeadlineBlocks)
		if overflow || earliestSubmitHeight > grace || height > last {
			return rejectDispatch(code, fmt.Errorf("new dispatch of the model and environment class is paused"))
		}
	}
	if !params.Verification.ForceReferenceMajority {
		// The snapshot the Worker is judged by is the one its task is drawn from.
		if err := k.v1RefreshPoolSnapshot(ctx, modelID, env, params, height); err != nil {
			return err
		}
		cover, err := k.v1WorkerCover(ctx, modelID, env, worker, k.v1WorkerAddresses(ctx, hub, worker), params)
		if err != nil {
			return err
		}
		if cover.refused {
			return rejectDispatch(types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_WORKER_VERIFIERS_LINKED,
				fmt.Errorf("%d of the %d Verifier entities of the model and environment class are apart from the Worker, %d are needed",
					cover.apart, cover.entities, params.Verification.MinIndependentVerifiersPure))
		}
	}
	return k.v1FreezeDispatch(ctx, hub, taskKey, worker, modelID, env, params, height)
}

// v1WorkerCoverState is what the latest pool snapshot of a pair holds for the
// orders of one Worker.
type v1WorkerCoverState struct {
	// entities are the independent Verifier entities of the snapshot, apart
	// those of them that share no address with the Worker.
	entities, apart uint32
	// snapshotHeight is 0 when the pair has no snapshot.
	snapshotHeight uint64
	// refused: with force_reference_majority off, the pair has enough entities
	// and the Worker's orders do not. A pair that has too few for every Worker
	// is not refused here: it is paused, with its grace (v1NoteCoverage).
	refused bool
}

// v1WorkerCover is the one rule by which the admission of a dispatch record and
// Query/V1VerifierCover judge a Worker. It reads the latest snapshot of the pair,
// which the admission has just refreshed.
func (k Keeper) v1WorkerCover(ctx context.Context, modelID []byte, env, worker string, workerAddresses []string, params types.TaskParamsV1) (v1WorkerCoverState, error) {
	snapshot, found, err := k.v1LatestPoolSnapshot(ctx, modelID, env)
	if err != nil || !found {
		return v1WorkerCoverState{}, err
	}
	return v1WorkerCoverOf(snapshot, worker, workerAddresses, params), nil
}

// v1WorkerCoverAt is what the admission of a dispatch record at height finds for
// the Worker, without storing anything. The admission takes a new snapshot when the
// latest one is due (v1RefreshPoolSnapshot) and judges by it, but a refused record
// leaves no snapshot behind: the stored one then says nothing of the refusal. So a
// snapshot that is due is taken here as the admission takes it, and dropped.
func (k Keeper) v1WorkerCoverAt(ctx context.Context, modelID []byte, env, worker string, workerAddresses []string, params types.TaskParamsV1, height uint64) (v1WorkerCoverState, error) {
	due, err := k.v1PoolSnapshotDue(ctx, modelID, env, height)
	if err != nil {
		return v1WorkerCoverState{}, err
	}
	if !due {
		return k.v1WorkerCover(ctx, modelID, env, worker, workerAddresses, params)
	}
	snapshot, err := k.v1PoolSnapshotAt(ctx, modelID, env, params, height)
	if err != nil {
		return v1WorkerCoverState{}, err
	}
	return v1WorkerCoverOf(snapshot, worker, workerAddresses, params), nil
}

// v1WorkerCoverOf judges a Worker by one snapshot. It groups the entries twice.
func v1WorkerCoverOf(snapshot types.V1PoolSnapshotState, worker string, workerAddresses []string, params types.TaskParamsV1) v1WorkerCoverState {
	var cover v1WorkerCoverState
	candidates := make([]v1Candidate, 0, len(snapshot.Entries))
	for _, entry := range snapshot.Entries {
		if entry.OperatorAddress == worker {
			continue
		}
		candidates = append(candidates, v1Candidate{operator: entry.OperatorAddress, addresses: entry.Addresses, capacity: entry.Capacity, idle: entry.Idle})
	}
	cover.snapshotHeight = snapshot.Height
	cover.entities = uint32(len(v1GroupEntities(candidates, nil)))
	cover.apart = uint32(len(v1GroupEntities(candidates, workerAddresses)))
	required := params.Verification.MinIndependentVerifiersPure
	cover.refused = !params.Verification.ForceReferenceMajority && cover.entities >= required && cover.apart < required
	return cover
}

// v1FreezeDispatch freezes the Worker's environment class and address set
// on an admitted V1 task and refreshes the pair's pool snapshot when stale.
func (k Keeper) v1FreezeDispatch(ctx context.Context, hub V1PanelHubKeeper, taskKey types.TaskKey, worker string, modelID []byte, env string,
	params types.TaskParamsV1, height uint64,
) error {
	if err := k.V1C3.TaskEnv.Set(ctx, taskKey, types.V1TaskEnvClassState{
		TaskId: v1CloneBytes(taskKey), EnvClassId: env, WorkerAddresses: k.v1WorkerAddresses(ctx, hub, worker),
	}); err != nil {
		return err
	}
	return k.v1RefreshPoolSnapshot(ctx, modelID, env, params, height)
}
