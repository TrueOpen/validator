package keeper

import (
	"context"
	"slices"

	"cosmossdk.io/collections"
	errorsmod "cosmossdk.io/errors"
	sdk "github.com/cosmos/cosmos-sdk/types"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// V1 protocol, C3: the panel's life after the draw — the verify window on a
// locked material, substitutes and the release of the panel when the task
// concludes.

// v1PanelVotes returns the seats of a panel in seat order (seat index, then
// backups after primaries of the same seat by operator key order).
func (k Keeper) v1PanelVotes(ctx context.Context, taskID []byte) ([]types.V1PanelVoteState, error) {
	iter, err := k.V1C3.Vote.Iterate(ctx, collections.NewPrefixedPairRange[types.Hash32Key, types.AddrKey](types.Hash32Key(taskID)))
	if err != nil {
		return nil, err
	}
	defer iter.Close()
	var votes []types.V1PanelVoteState
	for ; iter.Valid(); iter.Next() {
		vote, err := iter.Value()
		if err != nil {
			return nil, err
		}
		votes = append(votes, vote)
	}
	// At most three primary seats and three substitutes exist per panel.
	for i := 1; i < len(votes); i++ {
		for j := i; j > 0 && v1VoteBefore(votes[j], votes[j-1]); j-- {
			votes[j], votes[j-1] = votes[j-1], votes[j]
		}
	}
	return votes, nil
}

func v1VoteBefore(a, b types.V1PanelVoteState) bool {
	if a.SeatIndex != b.SeatIndex {
		return a.SeatIndex < b.SeatIndex
	}
	if a.IsBackup != b.IsBackup {
		return !a.IsBackup
	}
	return a.Verifier < b.Verifier
}

func (k Keeper) v1SetVote(ctx context.Context, vote types.V1PanelVoteState) error {
	raw, err := k.v1C3AddrKey("verifier", vote.Verifier)
	if err != nil {
		return err
	}
	return k.V1C3.Vote.Set(ctx, collections.Join(types.Hash32Key(vote.TaskId), raw), vote)
}

func (k Keeper) v1GetVote(ctx context.Context, taskID []byte, verifier string) (types.V1PanelVoteState, bool, error) {
	raw, err := k.addressCodec.StringToBytes(verifier)
	if err != nil {
		return types.V1PanelVoteState{}, false, nil
	}
	vote, err := k.V1C3.Vote.Get(ctx, collections.Join(types.Hash32Key(taskID), types.AddrKey(raw)))
	if errIsNotFound(err) {
		return vote, false, nil
	}
	return vote, err == nil, err
}

// v1ReleaseSeat frees the in-flight slot a seat holds.
func (k Keeper) v1ReleaseSeat(ctx context.Context, vote *types.V1PanelVoteState) error {
	if !vote.HoldsInflight {
		return nil
	}
	raw, err := k.v1C3AddrKey("verifier", vote.Verifier)
	if err != nil {
		return err
	}
	vote.HoldsInflight = false
	return k.v1AddInflight(ctx, raw, -1)
}

// v1PanelOnMaterialLocked opens (or reopens after a re-upload) the verify
// window, or starts the time a task without seats may wait for them.
func (k Keeper) v1PanelOnMaterialLocked(ctx context.Context, taskKey types.TaskKey, verifyDeadline uint64) error {
	panel, err := k.V1C3.Panel.Get(ctx, taskKey)
	if errIsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	height, err := currentBlockHeight(ctx)
	if err != nil {
		return err
	}
	params, _, err := k.v1C3TaskParams(ctx, taskKey)
	if err != nil {
		return err
	}
	if panel.Stage == types.V1PanelStageV1_V1_PANEL_STAGE_V1_AWAITING_ASSIGNMENT {
		// The queue has not reached the task yet: draw it now; the draw sees
		// the lock and opens the verify window itself. A task without its
		// frozen class stays in the queue (L4).
		if _, hasFrozen, err := k.v1FrozenTaskEnv(ctx, taskKey); err != nil || !hasFrozen {
			return err
		}
		if panel.DrawRule == types.V1PanelDrawRuleRounds {
			// It enters the draw queue of its pair; a round draws its panel.
			return k.v1RoundEnqueue(ctx, panel, params, height)
		}
		if panel.ReferenceRequestedHeight != 0 {
			// It waits for free seats and keeps its place in the queue.
			return k.v1PanelWait(ctx, taskKey, panel, params, height)
		}
		return k.v1PanelAssign(ctx, taskKey, height)
	}
	oldDue := panel.NextDueHeight
	panel.MaterialLockedHeight = height
	// A step-sampled panel anchors its step seed at the first lock and waits
	// for it (round 2 N1); a re-lock keeps the anchor and the seed.
	v1AnchorStepSeed(&panel, height)
	switch panel.Stage {
	case types.V1PanelStageV1_V1_PANEL_STAGE_V1_REFERENCE:
		if v1StepSeedPending(panel) {
			// The reference window runs from the seed (v1PanelSeedDue).
			panel.ReferenceArbDeadlineHeight, panel.NextDueHeight = 0, v1StepSeedPollHeight(panel, height)
			break
		}
		deadline, overflow := checkedHeightAdd(height, params.Verification.ReferenceWindowBlocks)
		if overflow {
			return errorsmod.Wrap(types.ErrInvariantBroken, "reference window overflows")
		}
		panel.ReferenceArbDeadlineHeight, panel.NextDueHeight = deadline, deadline
	case types.V1PanelStageV1_V1_PANEL_STAGE_V1_AWAITING_MATERIAL, types.V1PanelStageV1_V1_PANEL_STAGE_V1_VERIFYING:
		if v1StepSeedPending(panel) {
			// The panel waits in AWAITING_MATERIAL, its material locked, for
			// its seed; the commit window opens when the seed is drawn.
			panel.Stage, panel.NextDueHeight = types.V1PanelStageV1_V1_PANEL_STAGE_V1_AWAITING_MATERIAL, v1StepSeedPollHeight(panel, height)
			break
		}
		if err := k.v1PanelStartVerify(ctx, &panel, params, height, verifyDeadline); err != nil {
			return err
		}
	default:
		return nil
	}
	return k.v1SavePanel(ctx, panel, oldDue)
}

// v1PanelStartVerify opens the primary commit window of the current seats.
// A re-locked material clears every unrevealed commit, and every vote on the
// material itself, without fault: it was made on the previous bundle.
//
// A step-sampled panel opens it only once its step seed is drawn
// (v1PanelSeedDue).
func (k Keeper) v1PanelStartVerify(ctx context.Context, panel *types.V1PanelAssignmentState, params types.TaskParamsV1, height, verifyDeadline uint64) error {
	primary, overflow := checkedHeightAdd(height, params.Verification.PrimaryCommitWindowBlocks)
	if overflow {
		return errorsmod.Wrap(types.ErrInvariantBroken, "primary commit window overflows")
	}
	panel.Stage = types.V1PanelStageV1_V1_PANEL_STAGE_V1_VERIFYING
	panel.PrimaryCommitDeadlineHeight, panel.VerifyDeadlineHeight = primary, verifyDeadline
	panel.BackupCommitDeadlineHeight, panel.EarlyRevealOpen = 0, false
	panel.NextDueHeight = primary
	votes, err := k.v1PanelVotes(ctx, panel.TaskId)
	if err != nil {
		return err
	}
	for _, vote := range votes {
		if types.V1VoteOnMaterial(vote) && !v1IsOccupant(*panel, vote) {
			// Its seat went to a substitute: the vote falls with the old material.
			vote.Revealed, vote.RevealHeight, vote.Missed = false, 0, true
			vote.SampleVerdict = types.V1SampleVerdictV1_V1_SAMPLE_VERDICT_V1_UNSPECIFIED
			if err := k.v1SetVote(ctx, vote); err != nil {
				return err
			}
			continue
		}
		if types.V1VoteOnMaterial(vote) {
			raw, err := k.v1C3AddrKey("verifier", vote.Verifier)
			if err != nil {
				return err
			}
			if err := k.v1AddInflight(ctx, raw, 1); err != nil {
				return err
			}
			vote.Revealed, vote.RevealHeight, vote.HoldsInflight = false, 0, true
			vote.SampleVerdict = types.V1SampleVerdictV1_V1_SAMPLE_VERDICT_V1_UNSPECIFIED
		}
		if vote.Missed || vote.Revealed || !v1IsOccupant(*panel, vote) {
			continue
		}
		vote.CommitHash, vote.CommitHeight, vote.CommitDeadlineHeight = nil, 0, primary
		if err := k.v1SetVote(ctx, vote); err != nil {
			return err
		}
	}
	return k.v1SyncSubstituteIndex(ctx, *panel)
}

// The step seed of a step-sampled panel (CHAINFIX1, round 2 N1). The
// positions every Verifier and reference Verifier checks come from it, so
// nobody may know it before the material is locked: a Worker, alone or with a
// proposer it colludes with, could otherwise hold the upload back until a
// block whose seed suits it. The seed is therefore anchored at the first
// material lock and drawn by the audit draw's own rule from beacons the chain
// sees only afterwards: the first two verified proposer VRF beacons of
// distinct proposers from anchor + 2 on (one when a single validator is
// bonded), degraded to one beacon, or forced, once max_vrf_wait_blocks has
// passed (v1StepHeightSeed). Until it is drawn the panel waits, its material
// locked: no commit, no reference verdict; the verify (or reference) window
// runs from the block that draws it. A re-lock after a re-upload keeps the
// anchor and the seed (package C round 2 N6). A logprob panel has no step
// seed.

// v1StepSampled reports whether the panel judges step slots.
func v1StepSampled(panel types.V1PanelAssignmentState) bool {
	return panel.Judge != nil && len(panel.Judge.StepPassMaxFp_1E6) != 0
}

// v1StepSeedPending reports whether the panel waits for its step seed.
func v1StepSeedPending(panel types.V1PanelAssignmentState) bool {
	return v1StepSampled(panel) && panel.StepSeedHeight != 0 && len(panel.StepSeed) == 0
}

// v1AnchorStepSeed anchors a step-sampled panel's seed at the first lock.
func v1AnchorStepSeed(panel *types.V1PanelAssignmentState, height uint64) {
	if v1StepSampled(*panel) && panel.StepSeedHeight == 0 {
		panel.StepSeedHeight = height
	}
}

// v1StepSeedPollHeight is the next height a waiting panel looks for its seed:
// the next block, and never before anchor + 2, the first beacon that counts.
func v1StepSeedPollHeight(panel types.V1PanelAssignmentState, height uint64) uint64 {
	next, overflow := checkedHeightAdd(height, 1)
	if first, firstOverflow := checkedHeightAdd(panel.StepSeedHeight, 2); !firstOverflow && first > next {
		next = first
	}
	if overflow {
		return height
	}
	return next
}

// v1StepHeightSeed is the audit draw's height seed of anchor as it stands at
// height (v1CollectBeacons): it reads the beacons of anchor + 2 through
// min(height, anchor + 2 + max_vrf_wait_blocks), at most max_vrf_wait_blocks
// + 1 of them, which the Hub keeps for longer than that (the V1 switch).
func (k Keeper) v1StepHeightSeed(ctx context.Context, anchor, height uint64, params types.TaskParamsV1) (seed []byte, degraded, ready bool) {
	wait := params.Verification.MaxVrfWaitBlocks
	if wait == 0 {
		wait = types.RecommendedMaxVRFWaitBlocks
	}
	first, overflow := checkedHeightAdd(anchor, 2)
	if overflow || height < first {
		return nil, false, false
	}
	last, overflow := checkedHeightAdd(first, wait)
	if overflow {
		last = height
	}
	chainID := []byte(sdk.UnwrapSDKContext(ctx).ChainID())
	distinct := k.v1EffectiveDistinctProposers(ctx, params)
	hub, hasHub := k.v1Hub()
	var h1 uint64
	var p1 string
	var r1 []byte
	for h := first; h <= height && h <= last; h++ {
		if !hasHub {
			break
		}
		proposer, randomness, valid := k.v1VerifiedBeacon(ctx, hub, h)
		if !valid {
			continue
		}
		if h1 == 0 {
			h1, p1, r1 = h, proposer, randomness
			if distinct == 1 {
				return v1SeedHash(types.V1HeightSeedSingleDomain, chainID, shared.Uint64BE(anchor), shared.Uint64BE(h1), []byte(p1), r1), false, true
			}
			continue
		}
		if proposer != p1 {
			return v1SeedHash(types.V1HeightSeedDualDomain, chainID, shared.Uint64BE(anchor), shared.Uint64BE(h1), []byte(p1), r1,
				shared.Uint64BE(h), []byte(proposer), randomness), false, true
		}
	}
	if height < last {
		return nil, false, false
	}
	// The wait is over, as for the draw: one beacon (degraded) or none
	// (forced, predictable; the seed is marked degraded).
	if h1 != 0 {
		return v1SeedHash(types.V1HeightSeedDegradedDomain, chainID, shared.Uint64BE(anchor), shared.Uint64BE(h1), []byte(p1), r1), true, true
	}
	return v1SeedHash(types.V1HeightSeedForcedDomain, chainID, shared.Uint64BE(anchor)), true, true
}

// v1PanelSeedDue runs on the due height of a panel waiting for its step
// seed. Once the seed is drawn the waiting window starts from this block: the
// verify window (if the material is still locked) or the reference window.
// Otherwise the panel looks again next block.
func (k Keeper) v1PanelSeedDue(ctx context.Context, panel types.V1PanelAssignmentState, taskKey types.TaskKey, params types.TaskParamsV1, height uint64) error {
	oldDue := panel.NextDueHeight
	heightSeed, degraded, ready := k.v1StepHeightSeed(ctx, panel.StepSeedHeight, height, params)
	if !ready {
		panel.NextDueHeight = v1StepSeedPollHeight(panel, height)
		return k.v1SavePanel(ctx, panel, oldDue)
	}
	panel.StepSeed = types.V1StepSeed(sdk.UnwrapSDKContext(ctx).ChainID(), panel.TaskId, panel.StepSeedHeight, heightSeed, degraded)
	panel.StepSeedDegraded = degraded
	switch panel.Stage {
	case types.V1PanelStageV1_V1_PANEL_STAGE_V1_REFERENCE:
		deadline, overflow := checkedHeightAdd(height, params.Verification.ReferenceWindowBlocks)
		if overflow {
			return errorsmod.Wrap(types.ErrInvariantBroken, "reference window overflows")
		}
		panel.ReferenceArbDeadlineHeight, panel.NextDueHeight = deadline, deadline
	case types.V1PanelStageV1_V1_PANEL_STAGE_V1_AWAITING_MATERIAL:
		lock, err := k.V1C2.MaterialLock.Get(ctx, taskKey)
		if err != nil && !errIsNotFound(err) {
			return err
		}
		if err != nil || lock.Phase != types.V1MaterialPhaseV1_V1_MATERIAL_PHASE_V1_LOCKED {
			// Recalled while the seed was drawn: the re-lock opens the
			// window (v1PanelOnMaterialLocked), with this seed.
			panel.MaterialLockedHeight, panel.NextDueHeight = 0, 0
			break
		}
		_, _, verify, _ := params.Verification.V1MaterialWindowsOf()
		verifyDeadline, overflow := checkedHeightAdd(height, verify)
		if overflow {
			return errorsmod.Wrap(types.ErrInvariantBroken, "verify window overflows")
		}
		if err := k.v1PanelStartVerify(ctx, &panel, params, height, verifyDeadline); err != nil {
			return err
		}
	default:
		panel.NextDueHeight = 0
	}
	// No event: a Verifier re-reads the panel (V1AuditMaterial) every round,
	// where a waiting panel shows step_seed_height with an empty step_seed.
	return k.v1SavePanel(ctx, panel, oldDue)
}

// v1IsOccupant reports whether the vote holds its seat now.
func v1IsOccupant(panel types.V1PanelAssignmentState, vote types.V1PanelVoteState) bool {
	return int(vote.SeatIndex) < len(panel.SeatOccupants) && panel.SeatOccupants[vote.SeatIndex] == vote.Verifier
}

// v1PanelClose releases a concluded panel: in-flight slots, seat indexes,
// deadlines and the backlog counts; the panel and its seats are deleted
// (their outcome is in the events).
func (k Keeper) v1PanelClose(ctx context.Context, taskKey types.TaskKey) error {
	panel, err := k.V1C3.Panel.Get(ctx, taskKey)
	if errIsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	height, err := currentBlockHeight(ctx)
	if err != nil {
		return err
	}
	params, _, err := k.v1C3TaskParams(ctx, taskKey)
	if err != nil {
		return err
	}
	votes, err := k.v1PanelVotes(ctx, panel.TaskId)
	if err != nil {
		return err
	}
	for _, vote := range votes {
		if err := k.v1ReleaseSeat(ctx, &vote); err != nil {
			return err
		}
		raw, err := k.v1C3AddrKey("verifier", vote.Verifier)
		if err != nil {
			return err
		}
		if err := k.V1C3.VerifierTaskIdx.Remove(ctx, collections.Join(raw, types.Hash32Key(panel.TaskId))); err != nil {
			return err
		}
		if err := k.V1C3.Vote.Remove(ctx, collections.Join(types.Hash32Key(panel.TaskId), raw)); err != nil {
			return err
		}
	}
	// Substitutes never woken leave with the panel (CHAINFIX1).
	for _, substitute := range v1PanelSubstitutes(panel) {
		raw, err := k.v1C3AddrKey("verifier", substitute)
		if err != nil {
			return err
		}
		if err := k.V1C3.VerifierTaskIdx.Remove(ctx, collections.Join(raw, types.Hash32Key(panel.TaskId))); err != nil {
			return err
		}
	}
	if panel.NextDueHeight != 0 {
		if err := k.V1C3.PanelDue.Remove(ctx, types.NewDeadlineIndexKey(panel.NextDueHeight, taskKey)); err != nil {
			return err
		}
	}
	if err := k.V1C3.AssignQueue.Remove(ctx, types.NewV1PanelQueueKey(panel)); err != nil {
		return err
	}
	if err := k.v1RoundForget(ctx, panel); err != nil {
		return err
	}
	if err := k.v1BacklogPanelClosed(ctx, panel, params, height); err != nil {
		return err
	}
	return k.V1C3.Panel.Remove(ctx, taskKey)
}

// v1PanelOnFalseReport records the miss of a Verifier whose "material
// unavailable" report the Task Builder found false, frees its seat and wakes
// a substitute.
func (k Keeper) v1PanelOnFalseReport(ctx context.Context, taskKey types.TaskKey, verifier string) error {
	panel, err := k.V1C3.Panel.Get(ctx, taskKey)
	if errIsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	vote, found, err := k.v1GetVote(ctx, panel.TaskId, verifier)
	if err == nil && found && vote.Missed && !vote.Revealed {
		// Package B: the seat was vacated at its commit deadline while this
		// report waited for the ruling; the miss deferred then is due now,
		// in whatever stage the panel has reached (audit round 1, 问题 3).
		return k.v1ChargeDeferredMiss(ctx, panel, vote)
	}
	if panel.Stage != types.V1PanelStageV1_V1_PANEL_STAGE_V1_VERIFYING {
		return nil
	}
	if err != nil || !found || vote.Missed || vote.Revealed || !v1IsOccupant(panel, vote) {
		return err
	}
	height, err := currentBlockHeight(ctx)
	if err != nil {
		return err
	}
	params, _, err := k.v1C3TaskParams(ctx, taskKey)
	if err != nil {
		return err
	}
	oldDue := panel.NextDueHeight
	if err := k.v1MissSeat(ctx, &panel, vote, params, height); err != nil {
		return err
	}
	if panel.EarlyRevealOpen {
		// H4: after the reveals opened a false report only costs the miss;
		// no substitute is woken and no deadline moves.
		return k.v1SavePanel(ctx, panel, oldDue)
	}
	if err := k.v1ActivateBackups(ctx, &panel, params, height); err != nil {
		return err
	}
	if err := k.v1RefreshRevealOpen(ctx, &panel, height); err != nil {
		return err
	}
	return k.v1SavePanel(ctx, panel, oldDue)
}

// v1MissSeat records a missed seat: the seat is vacated, its slot released
// and the Verifier charged a miss (unless excused).
func (k Keeper) v1MissSeat(ctx context.Context, panel *types.V1PanelAssignmentState, vote types.V1PanelVoteState, params types.TaskParamsV1, height uint64) error {
	vote.Missed, vote.CommitHash, vote.CommitHeight = true, nil, 0
	if err := k.v1ReleaseSeat(ctx, &vote); err != nil {
		return err
	}
	if err := k.v1SetVote(ctx, vote); err != nil {
		return err
	}
	panel.SeatOccupants[vote.SeatIndex] = ""
	excused, err := k.v1PanelExcused(ctx, *panel)
	if err != nil {
		return err
	}
	if excused || vote.IsReference {
		return nil
	}
	// Package B: a seat waiting for the ruling on its BUILDER_UNAVAILABLE
	// report is not charged now; a false-report ruling charges it.
	if deferred, err := k.v1DeferMissOnOpenReport(ctx, panel.TaskId, vote.Verifier); err != nil || deferred {
		return err
	}
	_, err = k.v1FaultMiss(ctx, vote.Verifier, panel.TaskId, params, height, true)
	return err
}

// v1ActivateBackups gives a vacated seat to a substitute while the panel takes commits
// (§3.2 第 1 条). A woken substitute commits within backup_commit_window_blocks, never
// after the verify deadline. One is woken for a task at most, and only if its vote could
// still make a majority with those of the seats that are not vacated.
func (k Keeper) v1ActivateBackups(ctx context.Context, panel *types.V1PanelAssignmentState, params types.TaskParamsV1, height uint64) error {
	if panel.EarlyRevealOpen || v1PanelSupplementing(*panel) {
		// H4: no substitute is woken while others reveal. Reveals that end without a
		// majority wake one, with a whole window of its own (v1PanelNoMajority).
		return nil
	}
	occupied := 0
	for _, occupant := range panel.SeatOccupants {
		if occupant != "" {
			occupied++
		}
	}
	if occupied+1 < types.V1PanelMajority {
		return nil
	}
	if woken, err := k.v1SubstituteWoken(ctx, panel.TaskId); err != nil || woken {
		return err
	}
	deadline, overflow := checkedHeightAdd(height, params.Verification.BackupCommitWindowBlocks)
	if overflow {
		return errorsmod.Wrap(types.ErrInvariantBroken, "backup commit window overflows")
	}
	// H4: a substitute commits at least V1RevealMarginBlocks before the
	// verify deadline; when the verify deadline is too close for that, it
	// gets the minimum commit window and the reveals that open after it move
	// the verify deadline (v1OpenReveals).
	if panel.VerifyDeadlineHeight >= height+types.V1RevealMarginBlocks+types.V1BackupMinCommitBlocks {
		deadline = min(deadline, panel.VerifyDeadlineHeight-types.V1RevealMarginBlocks)
	} else {
		deadline = min(deadline, height+types.V1BackupMinCommitBlocks)
	}
	pick, found, err := k.v1PickSubstitute(ctx, panel)
	if err != nil || !found {
		return err
	}
	return k.v1SeatSubstitute(ctx, panel, pick, deadline)
}

// v1SubstituteWoken reports whether the task has had its substitute.
func (k Keeper) v1SubstituteWoken(ctx context.Context, taskID []byte) (bool, error) {
	votes, err := k.v1PanelVotes(ctx, taskID)
	return slices.ContainsFunc(votes, func(vote types.V1PanelVoteState) bool { return vote.IsBackup }), err
}

// v1PanelSupplementing reports whether the panel's first reveals ended without a
// majority and it now collects the vote of a substitute. The height that began is
// kept in reference_requested_height, which a panel leaves at zero when it is seated.
func v1PanelSupplementing(panel types.V1PanelAssignmentState) bool {
	return panel.ReferenceRequestedHeight != 0 && panel.Stage != types.V1PanelStageV1_V1_PANEL_STAGE_V1_AWAITING_ASSIGNMENT &&
		panel.Stage != types.V1PanelStageV1_V1_PANEL_STAGE_V1_REFERENCE
}

// v1PanelNoMajority goes on with a panel whose reveals ended without a majority, short
// votes away from one. If one more vote could give a conclusion and the task has not had
// its substitute, one takes an empty seat: the reveals close, it commits within
// backup_commit_window_blocks, and the reveals open again as soon as it has. The votes
// already revealed stand. If every seat has voted, which leaves only the billed quantity
// open, it takes the seat of a vote. Otherwise the task ends unverified.
func (k Keeper) v1PanelNoMajority(ctx context.Context, panel types.V1PanelAssignmentState, params types.TaskParamsV1, short int, height uint64) error {
	woken, err := k.v1SubstituteWoken(ctx, panel.TaskId)
	if err != nil {
		return err
	}
	if woken || short > 1 {
		return k.v1PanelUnresolved(ctx, panel, types.V1PanelUnresolvedReasonV1_V1_PANEL_UNRESOLVED_REASON_V1_NO_MAJORITY)
	}
	if !slices.Contains(panel.SeatOccupants, "") {
		// The seat of an independent Verifier is open to every substitute.
		seat := max(slices.Index(panel.SeatIsReference, false), 0)
		panel.SeatOccupants = slices.Clone(panel.SeatOccupants)
		panel.SeatOccupants[seat] = ""
	}
	oldDue := panel.NextDueHeight
	pick, found, err := k.v1PickSubstitute(ctx, &panel)
	if err != nil {
		return err
	}
	if !found {
		return k.v1PanelUnresolved(ctx, panel, types.V1PanelUnresolvedReasonV1_V1_PANEL_UNRESOLVED_REASON_V1_NO_MAJORITY)
	}
	if panel.ReferenceRequestedHeight == 0 {
		panel.ReferenceRequestedHeight = height
		if err := k.v1BacklogReferenceEnter(ctx, panel.ModelId, panel.RequiredEnvClassId, params, height); err != nil {
			return err
		}
	}
	commit, overflow := checkedHeightAdd(height, params.Verification.BackupCommitWindowBlocks)
	if overflow {
		return errorsmod.Wrap(types.ErrInvariantBroken, "supplementary commit window overflows")
	}
	verify, overflow := checkedHeightAdd(commit, types.V1RevealMarginBlocks)
	if overflow {
		return errorsmod.Wrap(types.ErrInvariantBroken, "supplementary round overflows")
	}
	panel.EarlyRevealOpen, panel.RevealOpenHeight = false, 0
	panel.VerifyDeadlineHeight, panel.BackupCommitDeadlineHeight, panel.NextDueHeight = verify, 0, 0
	if err := k.v1SeatSubstitute(ctx, &panel, pick, commit); err != nil {
		return err
	}
	return k.v1SavePanel(ctx, panel, oldDue)
}

// v1SubstitutePick is a substitute for an empty seat.
type v1SubstitutePick struct {
	seat        int
	operator    string
	isReference bool
}

// v1PickSubstitute takes the next substitute for an empty seat of the panel. One that
// cannot serve when it is reached is passed over (v1NextSubstitute).
func (k Keeper) v1PickSubstitute(ctx context.Context, panel *types.V1PanelAssignmentState) (v1SubstitutePick, bool, error) {
	panel.BackupIndActivated = append([]bool(nil), panel.BackupIndActivated...)
	for seat, occupant := range panel.SeatOccupants {
		if occupant != "" {
			continue
		}
		operator, isReference, err := k.v1NextSubstitute(ctx, panel, panel.SeatIsReference[seat])
		if err != nil || operator != "" {
			return v1SubstitutePick{seat: seat, operator: operator, isReference: isReference}, err == nil, err
		}
	}
	return v1SubstitutePick{}, false, nil
}

// v1SeatSubstitute gives the picked substitute its seat, with its commit due at deadline.
func (k Keeper) v1SeatSubstitute(ctx context.Context, panel *types.V1PanelAssignmentState, pick v1SubstitutePick, deadline uint64) error {
	if err := k.v1OpenSeat(ctx, panel.TaskId, pick.operator, uint32(pick.seat), pick.isReference, true); err != nil {
		return err
	}
	vote, _, err := k.v1GetVote(ctx, panel.TaskId, pick.operator)
	if err != nil {
		return err
	}
	vote.CommitDeadlineHeight = deadline
	if err := k.v1SetVote(ctx, vote); err != nil {
		return err
	}
	panel.SeatOccupants[pick.seat], panel.SeatIsReference[pick.seat] = pick.operator, pick.isReference
	if err := emitTypedEvent(ctx, &types.EventV1PanelBackupActivated{
		TaskId: v1CloneBytes(panel.TaskId), SeatIndex: uint32(pick.seat), Verifier: pick.operator, CommitDeadlineHeight: deadline,
	}); err != nil {
		return err
	}
	panel.BackupCommitDeadlineHeight = max(panel.BackupCommitDeadlineHeight, deadline)
	if panel.NextDueHeight == 0 || deadline < panel.NextDueHeight {
		panel.NextDueHeight = deadline
	}
	return nil
}

// v1IsReferenceVerifier reports whether the operator is in the reference group. The
// substitutes in backup_independent_verifiers are of either kind.
func (k Keeper) v1IsReferenceVerifier(ctx context.Context, operator string) (bool, error) {
	raw, err := k.addressCodec.StringToBytes(operator)
	if err != nil {
		return false, nil
	}
	return k.V1C3.Reference.Has(ctx, raw)
}

// v1NextSubstitute takes the next substitute for a vacated seat: for a
// reference seat only a reference Verifier; for an independent seat the
// independent ones first. Each kind goes in draw order. A substitute is
// re-checked when it is reached (CHAINFIX1, package C audit 15): one no longer
// eligible is passed over for good, leaves the panel's obligations, and the next
// one is tried. It returns "" when none is left.
func (k Keeper) v1NextSubstitute(ctx context.Context, panel *types.V1PanelAssignmentState, referenceSeat bool) (string, bool, error) {
	take := func(operator string, taken *bool, isReference bool) (bool, error) {
		*taken = true
		eligible, err := k.v1SubstituteEligible(ctx, *panel, operator, isReference)
		if err != nil || eligible {
			return eligible, err
		}
		return false, k.v1UnindexSubstitute(ctx, panel.TaskId, operator)
	}
	listed := func(wantReference bool) (string, error) {
		for i, operator := range panel.BackupIndependentVerifiers {
			if i >= len(panel.BackupIndActivated) || panel.BackupIndActivated[i] {
				continue
			}
			isReference, err := k.v1IsReferenceVerifier(ctx, operator)
			if err != nil {
				return "", err
			}
			if isReference != wantReference {
				continue
			}
			if ok, err := take(operator, &panel.BackupIndActivated[i], isReference); err != nil || ok {
				return operator, err
			}
		}
		return "", nil
	}
	if !referenceSeat {
		if operator, err := listed(false); err != nil || operator != "" {
			return operator, false, err
		}
	}
	if operator := panel.BackupReferenceVerifier; operator != "" && !panel.BackupRefActivated {
		if ok, err := take(operator, &panel.BackupRefActivated, true); err != nil || ok {
			return operator, true, err
		}
	}
	operator, err := listed(true)
	return operator, true, err
}

// v1SubstituteEligible re-checks a substitute when it is to be woken. The
// draw checked it against the pool snapshot; since then it may have switched
// to the Worker role, been paused or suspended, lost its bond, service key,
// model support or reference coverage, or filled its slots.
//
//   - An independent substitute must pass what the draw asks of a live
//     candidate (v1VerifierEligible, idle under its cap, as v1NodeAlive):
//     role lock, pause, suspension, bond, service key, jail, model capability
//     and fresh declared support (CHAINFIX1, round 1 M2: a node that withdrew
//     its support because it cannot judge the model is not woken).
//   - A reference substitute must still be an active reference Verifier
//     covering the task, with a clear service identity and, if it has a bond,
//     not be locked to the Worker role, paused or suspended. The draw asks
//     the reference group for no model support.
func (k Keeper) v1SubstituteEligible(ctx context.Context, panel types.V1PanelAssignmentState, operator string, reference bool) (bool, error) {
	if operator == panel.Worker {
		return false, nil
	}
	raw, err := k.addressCodec.StringToBytes(operator)
	if err != nil {
		return false, nil
	}
	if !reference {
		height, err := currentBlockHeight(ctx)
		if err != nil {
			return false, err
		}
		check, err := k.v1PoolEligibilityAt(ctx, height)
		if err != nil {
			return false, err
		}
		params, _, err := k.v1C3TaskParams(ctx, types.NewTaskKey(panel.TaskId))
		if err != nil {
			return false, err
		}
		live, ok := k.v1VerifierEligible(ctx, check.hub, operator, panel.ModelId, check.minBond, check.epoch, params)
		return ok && live.idle, nil
	}
	hub, err := k.v1C3Hub()
	if err != nil {
		return false, err
	}
	bond, exists, err := hub.V1VerifierBond(ctx, operator)
	if err != nil {
		return false, err
	}
	if exists && (bond.RoleLock == hubtypes.ServiceRoleLockV1_SERVICE_ROLE_LOCK_V1_WORKER || bond.VerifierPaused || bond.VerifierAutoSuspended) {
		return false, nil
	}
	params, _, err := k.v1C3TaskParams(ctx, types.NewTaskKey(panel.TaskId))
	if err != nil {
		return false, err
	}
	rule, err := k.v1PanelReferenceBondRule(ctx, hub, panel, params)
	if err != nil {
		return false, err
	}
	if !rule.admits(bond, exists) {
		return false, nil
	}
	if _, ok := k.v1ServiceIdentityClear(ctx, operator); !ok {
		return false, nil
	}
	ref, err := k.V1C3.Reference.Get(ctx, raw)
	if errIsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return v1ReferenceCovers(ref, panel.ModelId, panel.RequiredEnvClassId), nil
}

// v1RefreshRevealOpen opens the reveals once every current seat has
// committed (§3.2 第 1 条: the third commit opens them at once). When all of them
// have voted already nothing is left to reveal, and the panel is resolved at the end
// of this block.
func (k Keeper) v1RefreshRevealOpen(ctx context.Context, panel *types.V1PanelAssignmentState, height uint64) error {
	if panel.EarlyRevealOpen || panel.Stage != types.V1PanelStageV1_V1_PANEL_STAGE_V1_VERIFYING {
		return nil
	}
	votes, err := k.v1PanelVotes(ctx, panel.TaskId)
	if err != nil {
		return err
	}
	occupied, toReveal := 0, 0
	for _, vote := range votes {
		if !v1IsOccupant(*panel, vote) {
			continue
		}
		occupied++
		if vote.Revealed {
			continue
		}
		if len(vote.CommitHash) == 0 {
			return nil
		}
		toReveal++
	}
	if occupied == 0 {
		return nil
	}
	if err := k.v1OpenReveals(ctx, panel, height); err != nil {
		return err
	}
	if toReveal == 0 {
		panel.NextDueHeight = height
	}
	return nil
}

// v1OpenReveals opens the reveals at height. The verify deadline is moved
// to leave at least V1RevealMarginBlocks to reveal in (H4). It moves only
// when a substitute was woken too close to the verify deadline to keep the
// margin (v1ActivateBackups), and then by at most V1RevealMarginBlocks +
// V1BackupMinCommitBlocks: the primary commit deadline is at least the
// margin before the verify deadline by the parameter rules.
func (k Keeper) v1OpenReveals(ctx context.Context, panel *types.V1PanelAssignmentState, height uint64) error {
	panel.EarlyRevealOpen, panel.RevealOpenHeight = true, height
	if floor, overflow := checkedHeightAdd(height, types.V1RevealMarginBlocks); !overflow && panel.VerifyDeadlineHeight < floor {
		panel.VerifyDeadlineHeight = floor
	}
	panel.NextDueHeight = panel.VerifyDeadlineHeight
	return emitTypedEvent(ctx, &types.EventV1PanelRevealOpened{TaskId: v1CloneBytes(panel.TaskId)})
}

// v1PanelExcused reports the double exemption of §3.3 第 3 条: the material
// was found unreachable for infrastructure reasons, or the task's (model,
// environment class) has paused since the panel was drawn (backlog or lost
// coverage). Outage pauses of the block clock extend the windows instead
// (C1 V1ExtendVerifierSideWindow).
func (k Keeper) v1PanelExcused(ctx context.Context, panel types.V1PanelAssignmentState) (bool, error) {
	if panel.InfraOutageExcused {
		return true, nil
	}
	backlog, err := k.v1Backlog(ctx, panel.ModelId, panel.RequiredEnvClassId)
	if err != nil {
		return false, err
	}
	return backlog.PauseSeq != panel.BacklogPauseSeqAtAssign || backlog.PausedNewDispatch || backlog.UncoveredSinceHeight != 0, nil
}
