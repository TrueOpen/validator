package keeper

import (
	"bytes"
	"context"
	"crypto/sha256"

	"cosmossdk.io/collections"
	errorsmod "cosmossdk.io/errors"
	storetypes "cosmossdk.io/store/types"
	sdk "github.com/cosmos/cosmos-sdk/types"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// Panels drawn in rounds (V1PanelDrawRuleRounds).
//
// A task whose frozen parameters have force_reference_majority off gets its
// panel only once its material is locked. From its sampling on it is in the
// Unseated index, and from the lock on in the draw queue of its (model,
// environment class), in the order of the locks. A pair with a queued task has
// one open round:
//
//	height A       the round opens: it fixes the list of eligible Verifiers
//	               with a free seat
//	from A + 2 on  it waits for the block randomness, by the rule of the step
//	               seed (v1StepHeightSeed): two beacons of distinct proposers,
//	               or one when a single validator is bonded
//	randomness in  it draws, in queue order from behind the task the previous
//	               round ended on, for the tasks whose material was locked at
//	               or below A. The candidates of a task are the entries of its
//	               own pool snapshot (primary seats come only from those also in
//	               the round's list, while any snapshot entry still eligible
//	               counts towards the pair's threshold and may stand as a
//	               substitute), and the seed of its draw is derived from the
//	               randomness, its id and how often it was drawn for
//
// A task that gets no panel stays queued. A round that ends, with or without
// draws, is replaced in the same block by a new one, with a new list and new
// randomness, while the pair has a queued task. A round whose randomness would
// have to be the degraded or forced seed draws nothing.

// v1RoundDrawPrefix leads the seed of one task's draw in a round.
const v1RoundDrawPrefix = "v1_panel_round_draw"

// v1RoundOnSampled records a sampled task under V1PanelDrawRuleRounds: it has
// no place in a queue and no deadline of its own until its material is locked.
func (k Keeper) v1RoundOnSampled(ctx context.Context, taskKey types.TaskKey, panel types.V1PanelAssignmentState, params types.TaskParamsV1, height uint64) error {
	if err := k.V1C3.Unseated.Set(ctx, types.NewV1UnseatedKey(panel)); err != nil {
		return err
	}
	lock, err := k.V1C2.MaterialLock.Get(ctx, taskKey)
	if err != nil && !errIsNotFound(err) {
		return err
	}
	_, hasFrozen, ferr := k.v1FrozenTaskEnv(ctx, taskKey)
	if ferr != nil {
		return ferr
	}
	if err == nil && hasFrozen && lock.Phase == types.V1MaterialPhaseV1_V1_MATERIAL_PHASE_V1_LOCKED {
		return k.v1RoundEnqueue(ctx, panel, params, height)
	}
	return k.v1SavePanel(ctx, panel, 0)
}

// v1RoundEnqueue puts a task whose material was locked into the draw queue of
// its pair. The time it may wait for a panel, reference_window_blocks, runs
// from here. A later lock of the same task changes nothing.
func (k Keeper) v1RoundEnqueue(ctx context.Context, panel types.V1PanelAssignmentState, params types.TaskParamsV1, height uint64) error {
	if panel.QueuedHeight != 0 {
		return nil
	}
	deadline, overflow := checkedHeightAdd(height, params.Verification.ReferenceWindowBlocks)
	if overflow {
		return errorsmod.Wrap(types.ErrInvariantBroken, "the wait for seats overflows")
	}
	oldDue := panel.NextDueHeight
	panel.QueuedHeight = height
	panel.ReferenceArbDeadlineHeight, panel.NextDueHeight = deadline, deadline
	if err := k.V1C3.DrawQueue.Set(ctx, types.NewV1DrawQueueKey(panel)); err != nil {
		return err
	}
	return k.v1SavePanel(ctx, panel, oldDue)
}

// v1RoundForget takes a task out of the draw queue and the Unseated index, and
// closes the round of a pair whose queue is empty.
func (k Keeper) v1RoundForget(ctx context.Context, panel types.V1PanelAssignmentState) error {
	if panel.DrawRule != types.V1PanelDrawRuleRounds {
		return nil
	}
	if err := k.V1C3.Unseated.Remove(ctx, types.NewV1UnseatedKey(panel)); err != nil {
		return err
	}
	if panel.QueuedHeight == 0 {
		return nil
	}
	key := types.NewV1DrawQueueKey(panel)
	if err := k.V1C3.DrawQueue.Remove(ctx, key); err != nil {
		return err
	}
	if _, found, err := k.v1DrawQueueFirst(ctx, key.K1()); err != nil || found {
		return err
	}
	return k.V1C3.DrawRound.Remove(ctx, key.K1())
}

func v1PairStart(pair types.Hash32Key) types.V1PanelQueueKey {
	return collections.Join3(pair, uint64(0), types.Hash32Key(make([]byte, types.Hash32Len)))
}

func (k Keeper) v1PairSeek(ctx context.Context, set collections.KeySet[types.V1PanelQueueKey], rows collections.Ranger[types.V1PanelQueueKey], pair types.Hash32Key) (key types.V1PanelQueueKey, found bool, err error) {
	iter, err := set.Iterate(ctx, rows)
	if err != nil {
		return key, false, err
	}
	defer iter.Close()
	if !iter.Valid() {
		return key, false, nil
	}
	key, err = iter.Key()
	return key, err == nil && bytes.Equal(key.K1(), pair), err
}

// v1DrawQueueFirst is the first row of a pair in the draw queue.
func (k Keeper) v1DrawQueueFirst(ctx context.Context, pair types.Hash32Key) (types.V1PanelQueueKey, bool, error) {
	return k.v1PairSeek(ctx, k.V1C3.DrawQueue, new(collections.Range[types.V1PanelQueueKey]).StartInclusive(v1PairStart(pair)), pair)
}

// v1DrawQueueFirstPanel returns the first live queued panel of a pair,
// dropping any stale queue key whose panel is no longer waiting there.
func (k Keeper) v1DrawQueueFirstPanel(ctx context.Context, pair types.Hash32Key) (types.V1PanelAssignmentState, bool, error) {
	for {
		head, found, err := k.v1DrawQueueFirst(ctx, pair)
		if err != nil || !found {
			return types.V1PanelAssignmentState{}, false, err
		}
		panel, err := k.V1C3.Panel.Get(ctx, head.K3())
		if errIsNotFound(err) {
			if rerr := k.V1C3.DrawQueue.Remove(ctx, head); rerr != nil {
				return types.V1PanelAssignmentState{}, false, rerr
			}
			continue
		}
		if err != nil {
			return types.V1PanelAssignmentState{}, false, err
		}
		if panel.Stage != types.V1PanelStageV1_V1_PANEL_STAGE_V1_AWAITING_ASSIGNMENT ||
			panel.DrawRule != types.V1PanelDrawRuleRounds || panel.QueuedHeight != head.K2() {
			if rerr := k.V1C3.DrawQueue.Remove(ctx, head); rerr != nil {
				return types.V1PanelAssignmentState{}, false, rerr
			}
			continue
		}
		return panel, true, nil
	}
}

// v1UnseatedFirst is the row of the earliest sampled task of a pair that is
// under V1PanelDrawRuleRounds and has no panel.
func (k Keeper) v1UnseatedFirst(ctx context.Context, pair types.Hash32Key) (types.V1PanelQueueKey, bool, error) {
	return k.v1PairSeek(ctx, k.V1C3.Unseated, new(collections.Range[types.V1PanelQueueKey]).StartInclusive(v1PairStart(pair)), pair)
}

// v1OpenDrawRound fixes the list of a new round of a pair at height: every
// operator of the class pool that is an eligible independent Verifier of the
// model with a free seat now.
func (k Keeper) v1OpenDrawRound(ctx context.Context, pair types.Hash32Key, modelID []byte, env string, params types.TaskParamsV1,
	height, resumeHeight uint64, resumeTask []byte,
) error {
	check, err := k.v1PoolEligibilityAt(ctx, height)
	if err != nil {
		return err
	}
	operators, err := k.v1ClassPool(ctx, env)
	if err != nil {
		return err
	}
	round := types.V1PanelDrawRoundState{
		ModelId: v1CloneBytes(modelID), EnvClassId: env, AnchorHeight: height,
		ResumeAfterQueuedHeight: resumeHeight, ResumeAfterTaskId: v1CloneBytes(resumeTask),
	}
	for _, operator := range operators {
		if raw, err := k.addressCodec.StringToBytes(operator); err == nil {
			if isRef, _ := k.V1C3.Reference.Has(ctx, raw); isRef {
				continue
			}
		}
		candidate, ok := k.v1VerifierEligible(ctx, check.hub, operator, modelID, check.minBond, check.epoch, params)
		if !ok || !candidate.idle {
			continue
		}
		round.Entries = append(round.Entries, types.V1PoolSnapshotEntryV1{
			OperatorAddress: operator, Addresses: candidate.addresses, Capacity: candidate.capacity, Idle: true,
		})
	}
	return k.V1C3.DrawRound.Set(ctx, pair, round)
}

// v1RoundEntities counts the entities of a round's list.
func v1RoundEntities(round types.V1PanelDrawRoundState) int {
	candidates := make([]v1Candidate, 0, len(round.Entries))
	for _, entry := range round.Entries {
		candidates = append(candidates, v1Candidate{operator: entry.OperatorAddress, addresses: entry.Addresses, capacity: entry.Capacity, idle: true})
	}
	return len(v1GroupEntities(candidates, nil))
}

// v1DrawingRound is a round whose randomness arrived in this block.
type v1DrawingRound struct {
	pair   types.Hash32Key
	round  types.V1PanelDrawRoundState
	seed   []byte
	tooFew bool
	// after is the last row read; wrapped is set once the walk went back to
	// the front of the queue, and done once it is over.
	after         *types.V1PanelQueueKey
	wrapped, done bool
	// last is the last task the round drew for.
	last *types.V1PanelQueueKey
}

// resume is the row the round starts behind, if the pair had a round before.
func (r *v1DrawingRound) resume() (types.V1PanelQueueKey, bool) {
	if len(r.round.ResumeAfterTaskId) != types.Hash32Len {
		return types.V1PanelQueueKey{}, false
	}
	return collections.Join3(r.pair, r.round.ResumeAfterQueuedHeight, types.Hash32Key(r.round.ResumeAfterTaskId)), true
}

func v1QueueKeyAfter(a, b types.V1PanelQueueKey) bool {
	if a.K2() != b.K2() {
		return a.K2() > b.K2()
	}
	return bytes.Compare(a.K3(), b.K3()) > 0
}

// v1RoundNext is the next row of the round's walk: from behind the resume row
// to the end of the tasks locked at or below the anchor, then from the front
// of the queue up to the resume row.
func (k Keeper) v1RoundNext(ctx context.Context, r *v1DrawingRound) (types.V1PanelQueueKey, bool, error) {
	resume, hasResume := r.resume()
	for !r.done {
		rows := new(collections.Range[types.V1PanelQueueKey])
		switch {
		case r.after != nil:
			rows = rows.StartExclusive(*r.after)
		case hasResume && !r.wrapped:
			rows = rows.StartExclusive(resume)
		default:
			rows = rows.StartInclusive(v1PairStart(r.pair))
		}
		key, found, err := k.v1PairSeek(ctx, k.V1C3.DrawQueue, rows, r.pair)
		if err != nil {
			return key, false, err
		}
		inRound := found && key.K2() <= r.round.AnchorHeight
		if !r.wrapped {
			if inRound {
				r.after = &key
				return key, true, nil
			}
			// The end of the round's tasks: go on from the front.
			r.wrapped, r.after = true, nil
			if !hasResume {
				r.done = true
			}
			continue
		}
		if !inRound || v1QueueKeyAfter(key, resume) {
			r.done = true
			break
		}
		r.after = &key
		return key, true, nil
	}
	return types.V1PanelQueueKey{}, false, nil
}

// v1DrawPairs lists the pairs with a row in the draw queue, at most
// V1PanelQueuePerBlock of them, in an order that changes with the height.
func (k Keeper) v1DrawPairs(ctx context.Context, height uint64) ([]types.Hash32Key, error) {
	start := sha256.Sum256(sdk.Uint64ToBigEndian(height))
	var pairs []types.Hash32Key
	for _, from := range [][]byte{start[:], make([]byte, types.Hash32Len)} {
		for len(pairs) < types.V1PanelQueuePerBlock {
			iter, err := k.V1C3.DrawQueue.Iterate(ctx, new(collections.Range[types.V1PanelQueueKey]).StartInclusive(v1PairStart(types.Hash32Key(from))))
			if err != nil {
				return nil, err
			}
			if !iter.Valid() {
				_ = iter.Close()
				break
			}
			key, err := iter.Key()
			_ = iter.Close()
			if err != nil {
				return nil, err
			}
			if len(pairs) > 0 && bytes.Equal(key.K1(), pairs[0]) {
				break
			}
			pairs = append(pairs, key.K1())
			from = storetypes.PrefixEndBytes(key.K1())
			if len(from) != types.Hash32Len {
				break
			}
		}
	}
	if len(pairs) > 1 {
		first := int(height % uint64(len(pairs)))
		pairs = append(pairs[first:len(pairs):len(pairs)], pairs[:first]...)
	}
	return pairs, nil
}

// v1PrepareDrawRounds opens a round for every pair that has a queued task and
// none, voids and reopens any round whose randomness degraded, and collects the
// rounds whose randomness arrived in this block.
func (k Keeper) v1PrepareDrawRounds(ctx context.Context, height uint64) ([]*v1DrawingRound, types.TaskParamsV1, error) {
	pairs, err := k.v1DrawPairs(ctx, height)
	if err != nil || len(pairs) == 0 {
		return nil, types.TaskParamsV1{}, err
	}
	params, err := k.v1C2Params(ctx)
	if err != nil {
		return nil, types.TaskParamsV1{}, err
	}
	var drawing []*v1DrawingRound
	for _, pair := range pairs {
		panel, hasQueued, err := k.v1DrawQueueFirstPanel(ctx, pair)
		if err != nil {
			return nil, params, err
		}
		if !hasQueued {
			if err := k.V1C3.DrawRound.Remove(ctx, pair); err != nil {
				return nil, params, err
			}
			continue
		}
		round, err := k.V1C3.DrawRound.Get(ctx, pair)
		if errIsNotFound(err) {
			if err := k.v1OpenDrawRound(ctx, pair, panel.ModelId, panel.RequiredEnvClassId, params, height, 0, nil); err != nil {
				return nil, params, err
			}
			continue
		}
		if err != nil {
			return nil, params, err
		}
		seed, degraded, ready := k.v1StepHeightSeed(ctx, round.AnchorHeight, height, params)
		if !ready {
			continue
		}
		if degraded {
			// Never a draw on a seed that can be known in advance.
			if err := emitTypedEvent(ctx, &types.EventV1PanelDrawRoundVoid{
				ModelId: v1CloneBytes(round.ModelId), EnvClassId: round.EnvClassId, AnchorHeight: round.AnchorHeight,
				Reason: types.V1PanelDrawVoidReasonV1_V1_PANEL_DRAW_VOID_REASON_V1_RANDOMNESS_UNAVAILABLE,
			}); err != nil {
				return nil, params, err
			}
			if err := k.v1OpenDrawRound(ctx, pair, round.ModelId, round.EnvClassId, params, height, round.ResumeAfterQueuedHeight, round.ResumeAfterTaskId); err != nil {
				return nil, params, err
			}
			continue
		}
		drawing = append(drawing, &v1DrawingRound{
			pair: pair, round: round, seed: seed,
			tooFew: v1RoundEntities(round) < types.V1PanelPrimarySeats,
		})
	}
	return drawing, params, nil
}

// v1DrawRoundStep advances one active round by one queued task, sharing the
// block's reads and draws budgets with the panels drawn when sampled.
func (k Keeper) v1DrawRoundStep(ctx context.Context, drawing []*v1DrawingRound, cursor, reads, draws *int, height uint64) (bool, error) {
	if len(drawing) == 0 || *draws >= types.V1PanelAssignPerBlock || *reads >= types.V1PanelQueuePerBlock {
		return false, nil
	}
	for step := 0; step < len(drawing); step++ {
		idx := (*cursor + step) % len(drawing)
		r := drawing[idx]
		if r.done {
			continue
		}
		key, found, err := k.v1RoundNext(ctx, r)
		if err != nil {
			return false, err
		}
		if !found {
			continue
		}
		*reads++
		*cursor = (idx + 1) % len(drawing)
		return true, k.v1RoundTurn(ctx, r, key, draws, height)
	}
	return false, nil
}

// v1FinishDrawRounds closes or replaces every round that drew (or ended) in
// this block: a pair that still has a queued task opens a fresh round at height
// starting behind the last task drawn for.
func (k Keeper) v1FinishDrawRounds(ctx context.Context, drawing []*v1DrawingRound, params types.TaskParamsV1, height uint64) error {
	for _, r := range drawing {
		if _, found, err := k.v1DrawQueueFirstPanel(ctx, r.pair); err != nil {
			return err
		} else if !found {
			if err := k.V1C3.DrawRound.Remove(ctx, r.pair); err != nil {
				return err
			}
			continue
		}
		resumeHeight, resumeTask := r.round.ResumeAfterQueuedHeight, r.round.ResumeAfterTaskId
		if r.last != nil {
			resumeHeight, resumeTask = r.last.K2(), r.last.K3()
		}
		if err := k.v1OpenDrawRound(ctx, r.pair, r.round.ModelId, r.round.EnvClassId, params, height, resumeHeight, resumeTask); err != nil {
			return err
		}
	}
	return nil
}

// v1RunDrawRounds runs the rounds step on its own when tests invoke it
// directly.
func (k Keeper) v1RunDrawRounds(ctx context.Context, height uint64, draws *int) error {
	drawing, params, err := k.v1PrepareDrawRounds(ctx, height)
	if err != nil || len(drawing) == 0 {
		return err
	}
	cursor, reads := 0, 0
	for {
		progressed, err := k.v1DrawRoundStep(ctx, drawing, &cursor, &reads, draws, height)
		if err != nil {
			return err
		}
		if !progressed {
			break
		}
	}
	return k.v1FinishDrawRounds(ctx, drawing, params, height)
}

// v1RoundTurn draws for one queued task, in a cache of its own: a failing task
// is put off by v1C3RetryBlocks and keeps neither the round nor the block.
func (k Keeper) v1RoundTurn(ctx context.Context, r *v1DrawingRound, key types.V1PanelQueueKey, draws *int, height uint64) error {
	ref, held, err := sweepRow(ctx, k, collections.Map[types.V1PanelQueueKey, collections.NoValue](k.V1C3.DrawQueue), key, height)
	if err != nil || held {
		return err
	}
	return runSweepRow(ctx, k, dueSweepRow[types.V1PanelQueueKey]{key, ref}, height,
		func(ctx context.Context, key types.V1PanelQueueKey) error {
			drew, err := k.v1RoundDraw(ctx, types.TaskKey(key.K3()), key, r.round, r.seed, r.tooFew, height)
			if drew {
				*draws++
				last := key
				r.last = &last
			}
			return err
		},
		func(ctx context.Context, key types.V1PanelQueueKey, _ error) error {
			panel, err := k.V1C3.Panel.Get(ctx, key.K3())
			if err != nil {
				return err
			}
			panel.RetryAtHeight = height + v1C3RetryBlocks
			return k.V1C3.Panel.Set(ctx, key.K3(), panel)
		})
}

// v1RoundDraw draws the panel of one queued task in a round. drew is false for
// a task the round does not take: one put off beyond the round's anchor, one
// whose material is not locked at the moment, or one already waiting when the
// round itself has too few free entities.
func (k Keeper) v1RoundDraw(ctx context.Context, taskKey types.TaskKey, key types.V1PanelQueueKey, round types.V1PanelDrawRoundState,
	roundSeed []byte, tooFew bool, height uint64,
) (drew bool, err error) {
	panel, err := k.V1C3.Panel.Get(ctx, taskKey)
	if errIsNotFound(err) {
		return false, k.V1C3.DrawQueue.Remove(ctx, key)
	}
	if err != nil {
		return false, err
	}
	if panel.Stage != types.V1PanelStageV1_V1_PANEL_STAGE_V1_AWAITING_ASSIGNMENT || panel.DrawRule != types.V1PanelDrawRuleRounds ||
		panel.QueuedHeight != key.K2() {
		return false, k.V1C3.DrawQueue.Remove(ctx, key)
	}
	if panel.RetryAtHeight > round.AnchorHeight {
		return false, nil
	}
	lock, err := k.V1C2.MaterialLock.Get(ctx, taskKey)
	if errIsNotFound(err) || (err == nil && lock.Phase != types.V1MaterialPhaseV1_V1_MATERIAL_PHASE_V1_LOCKED) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	params, _, err := k.v1C3TaskParams(ctx, taskKey)
	if err != nil {
		return false, err
	}
	meta, err := k.V1.AuditMeta.Get(ctx, taskKey)
	if err != nil {
		return false, errorsmod.Wrap(types.ErrInvariantBroken, "V1 panel without an audit record")
	}
	if meta.Conclusion != types.AuditConclusionV1_AUDIT_CONCLUSION_V1_UNSPECIFIED || meta.ForceClosedHeight != 0 {
		return false, k.v1RoundForget(ctx, panel)
	}
	frozen, hasFrozen, err := k.v1FrozenTaskEnv(ctx, taskKey)
	if err != nil {
		return false, err
	}
	if !hasFrozen {
		return false, errorsmod.Wrap(types.ErrInvariantBroken, "V1 panel without the environment class frozen at dispatch")
	}
	hub, err := k.v1C3Hub()
	if err != nil {
		return false, err
	}
	var pool v1Pool
	if err := k.v1ReferenceCandidates(ctx, hub, panel, params, &pool); err != nil {
		return false, err
	}
	if tooFew && len(pool.refsIdle) < 2 {
		if panel.ReferenceRequestedHeight != 0 {
			return false, nil
		}
		panel.DrawCount++
		panel.RetryAtHeight, panel.ReferenceRequestedHeight = height, height
		if err := k.v1BacklogReferenceEnter(ctx, panel.ModelId, panel.RequiredEnvClassId, params, height); err != nil {
			return true, err
		}
		return true, k.v1SavePanel(ctx, panel, panel.NextDueHeight)
	}
	// The task's own pool snapshot decides who may sit on its panel or stand
	// as its substitute, with the addresses and the bound it recorded; the
	// round's list decides who of them had a free seat when the round opened.
	own, _, err := k.v1PoolSnapshotFor(ctx, panel.ModelId, panel.RequiredEnvClassId, meta.AnchorHeight)
	if err != nil {
		return false, err
	}
	listed := make(map[string]uint64, len(round.Entries))
	for _, entry := range round.Entries {
		listed[entry.OperatorAddress] = entry.Capacity
	}
	candidates := make([]v1Candidate, 0, len(own.Entries))
	for _, entry := range own.Entries {
		if entry.OperatorAddress == panel.Worker {
			continue
		}
		roundCap, inRound := listed[entry.OperatorAddress]
		capacity := entry.Capacity
		if inRound && roundCap < capacity {
			capacity = roundCap
		}
		candidates = append(candidates, v1Candidate{
			operator: entry.OperatorAddress, addresses: entry.Addresses, capacity: capacity, idle: inRound,
		})
	}
	pool.entities = v1GroupEntities(candidates, frozen.WorkerAddresses)
	check, err := k.v1PoolEligibilityAt(ctx, height)
	if err != nil {
		return false, err
	}
	alive := func(candidate v1Candidate) bool { return k.v1NodeAlive(ctx, check, candidate, panel.ModelId, params) }
	eligible := func(candidate v1Candidate) bool {
		_, ok := k.v1VerifierEligible(ctx, check.hub, candidate.operator, panel.ModelId, check.minBond, check.epoch, params)
		return ok
	}
	panel.DrawCount++
	seed := v1Score(v1RoundDrawPrefix, roundSeed, panel.TaskId, shared.Uint32BE(panel.DrawCount))
	plan := v1PlanPanel(pool, params, seed, alive, eligible)
	if plan.noPanel {
		// It keeps its place in the queue and its deadline, and from its first
		// draw without a panel on it counts in the backlog of its pair.
		panel.RetryAtHeight = height
		if panel.ReferenceRequestedHeight == 0 {
			panel.ReferenceRequestedHeight = height
			if err := k.v1BacklogReferenceEnter(ctx, panel.ModelId, panel.RequiredEnvClassId, params, height); err != nil {
				return true, err
			}
		}
		return true, k.v1SavePanel(ctx, panel, panel.NextDueHeight)
	}
	if err := k.v1RoundForget(ctx, panel); err != nil {
		return true, err
	}
	oldDue := panel.NextDueHeight
	if panel.ReferenceRequestedHeight != 0 {
		if err := k.v1PanelWaitOver(ctx, &panel, params, height); err != nil {
			return true, err
		}
	} else {
		backlog, err := k.v1Backlog(ctx, panel.ModelId, panel.RequiredEnvClassId)
		if err != nil {
			return true, err
		}
		panel.ReferenceArbDeadlineHeight, panel.NextDueHeight = 0, 0
		panel.BacklogPauseSeqAtAssign = backlog.PauseSeq
	}
	panel.QueuedHeight, panel.RetryAtHeight = 0, 0
	if err := k.V1StartOutageWindow(ctx, taskKey); err != nil {
		return true, err
	}
	return true, k.v1SeatPanel(ctx, taskKey, panel, plan, params, height, oldDue, round.AnchorHeight)
}
