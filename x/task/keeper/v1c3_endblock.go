package keeper

import (
	"bytes"
	"context"
	"crypto/sha256"

	"cosmossdk.io/collections"
	storetypes "cosmossdk.io/store/types"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/task/types"
)

// v1C3RetryBlocks is how far a failing C3 block item is pushed back.
const v1C3RetryBlocks = uint64(16)

// v1C3EndBlock runs the C3 deadlines after C1's draws and C2's steps, so a
// task sampled in this block gets its panel in this block. Work per block:
//
//	panel draws          V1PanelAssignPerBlock (each reads one pool
//	                     snapshot of at most V1MaxVerifiersPerEnvClass
//	                     entries, hashes and groups them, checks the live
//	                     eligibility of nodes in score order only until two
//	                     live entities are found with force_reference_majority
//	                     on, and reads at most V1MaxReferenceVerifiers
//	                     reference rows; L3). At most V1PanelQueuePerBlock
//	                     rows of the queue are read, one of each (model,
//	                     environment class) in turn; a task that waits
//	                     behind another one of its pair costs no draw
//	coverage             with force_reference_majority off, the pairs of one
//	                     part in V1CoverageIntervalBlocks of the backlog rows
//	                     (each checks the live eligibility of the operators
//	                     of its class pool, at most V1MaxVerifiersPerEnvClass)
//	panel deadlines      V1PanelDueItemsPerBlock (each touches at most six
//	                     seats and concludes at most one task)
//	Verifier penalties   V1VerifierPenaltiesPerBlock (one Hub slash each)
//
// Every item runs in a cache of its own: a failing item is pushed back by
// v1C3RetryBlocks and never blocks the items behind it or the block.
func (k Keeper) v1C3EndBlock(ctx context.Context, height uint64) {
	k.v1Step(ctx, "c3_coverage", func(c context.Context) error { return k.v1RunCoverage(c, height) })
	k.v1Step(ctx, "c3_panel_assign", func(c context.Context) error { return k.v1RunAssignQueue(c, height) })
	k.v1Step(ctx, "c3_panel_due", func(c context.Context) error { return k.v1RunPanelDue(c, height) })
	k.v1Step(ctx, "c3_verifier_penalties", func(c context.Context) error { return k.v1RunPenalties(c, height) })
}

// v1QueuedPair is the state of one (model, environment class) during a block's run of
// the panel queue.
type v1QueuedPair struct {
	id types.Hash32Key
	// after is the last row read, blocked is set once a task found too few free seats.
	after   *types.V1PanelQueueKey
	blocked bool
}

// v1RunAssignQueue draws the queued panels, both those drawn when sampled and
// those drawn in rounds once their material is locked, sharing the block's
// V1PanelQueuePerBlock reads and V1PanelAssignPerBlock draws. One row of each
// (model, environment class) is taken in turn, and when both queues have work
// they alternate turns and flip which queue goes first by height parity so
// neither can starve the other.
func (k Keeper) v1RunAssignQueue(ctx context.Context, height uint64) error {
	pairs, err := k.v1QueuedPairs(ctx, height)
	if err != nil {
		return err
	}
	drawing, roundParams, err := k.v1PrepareDrawRounds(ctx, height)
	if err != nil {
		return err
	}
	reads, draws, roundCursor := 0, 0, 0
	if len(drawing) == 0 {
		for len(pairs) > 0 {
			var left []*v1QueuedPair
			for _, pair := range pairs {
				if reads == types.V1PanelQueuePerBlock {
					return nil
				}
				reads++
				more, err := k.v1QueueTurn(ctx, pair, &draws, height)
				if err != nil {
					return err
				}
				if more {
					left = append(left, pair)
				}
			}
			pairs = left
		}
		return nil
	}

	assignIdx := 0
	stepAssign := func() (bool, error) {
		if len(pairs) == 0 || reads >= types.V1PanelQueuePerBlock {
			return false, nil
		}
		if assignIdx >= len(pairs) {
			assignIdx = 0
		}
		pair := pairs[assignIdx]
		reads++
		more, err := k.v1QueueTurn(ctx, pair, &draws, height)
		if err != nil {
			return false, err
		}
		if more {
			assignIdx++
		} else {
			pairs = append(pairs[:assignIdx], pairs[assignIdx+1:]...)
		}
		return true, nil
	}
	roundsOpen := true
	stepRounds := func() (bool, error) {
		if !roundsOpen {
			return false, nil
		}
		progressed, err := k.v1DrawRoundStep(ctx, drawing, &roundCursor, &reads, &draws, height)
		if err != nil {
			return false, err
		}
		if !progressed {
			roundsOpen = false
		}
		return progressed, nil
	}

	for reads < types.V1PanelQueuePerBlock && (len(pairs) > 0 || roundsOpen) {
		first, second := stepAssign, stepRounds
		if height%2 == 1 {
			first, second = stepRounds, stepAssign
		}
		p1, err := first()
		if err != nil {
			return err
		}
		p2, err := second()
		if err != nil {
			return err
		}
		if !p1 && !p2 {
			break
		}
	}
	return k.v1FinishDrawRounds(ctx, drawing, roundParams, height)
}

// v1QueueTurn takes the next row of a pair and reports whether the pair has more to do
// in this block.
func (k Keeper) v1QueueTurn(ctx context.Context, pair *v1QueuedPair, draws *int, height uint64) (bool, error) {
	key, found, err := k.v1QueueNext(ctx, pair.id, pair.after, height)
	if err != nil || !found {
		return false, err
	}
	pair.after = &key
	ref, held, err := sweepRow(ctx, k, collections.Map[types.V1PanelQueueKey, collections.NoValue](k.V1C3.AssignQueue), key, height)
	if err != nil || held {
		return held, err
	}
	if !pair.blocked && *draws == types.V1PanelAssignPerBlock {
		return false, nil
	}
	more := true
	err = runSweepRow(ctx, k, dueSweepRow[types.V1PanelQueueKey]{key, ref}, height,
		func(ctx context.Context, key types.V1PanelQueueKey) error {
			taskKey := types.TaskKey(key.K3())
			panel, err := k.V1C3.Panel.Get(ctx, taskKey)
			if err != nil {
				return err
			}
			if pair.blocked {
				if panel.ReferenceRequestedHeight != 0 {
					// It waits already, and so do those behind it.
					more = false
					return nil
				}
				params, _, err := k.v1C3TaskParams(ctx, taskKey)
				if err != nil {
					return err
				}
				return k.v1PanelWait(ctx, taskKey, panel, params, height)
			}
			*draws++
			if err := k.v1PanelAssign(ctx, taskKey, height); err != nil {
				return err
			}
			panel, err = k.V1C3.Panel.Get(ctx, taskKey)
			pair.blocked = err == nil && panel.Stage == types.V1PanelStageV1_V1_PANEL_STAGE_V1_AWAITING_ASSIGNMENT
			return err
		},
		func(ctx context.Context, key types.V1PanelQueueKey, _ error) error {
			return k.v1RetryAssign(ctx, key, height+v1C3RetryBlocks)
		})
	return more, err
}

// v1QueuedPairs lists the pairs with a due row in the panel queue, at most
// V1PanelQueuePerBlock of them, in an order that changes with the height.
func (k Keeper) v1QueuedPairs(ctx context.Context, height uint64) ([]*v1QueuedPair, error) {
	start := sha256.Sum256(sdk.Uint64ToBigEndian(height))
	var pairs []*v1QueuedPair
	// From start to the end, then from the front to start.
	for _, from := range [][]byte{start[:], make([]byte, types.Hash32Len)} {
		for len(pairs) < types.V1PanelQueuePerBlock {
			key, found, err := k.v1QueueSeek(ctx, new(collections.Range[types.V1PanelQueueKey]).
				StartInclusive(collections.Join3(types.Hash32Key(from), uint64(0), types.Hash32Key(make([]byte, types.Hash32Len)))))
			if err != nil {
				return nil, err
			}
			if !found || (len(pairs) > 0 && bytes.Equal(key.K1(), pairs[0].id)) {
				break
			}
			if key.K2() <= height {
				pairs = append(pairs, &v1QueuedPair{id: key.K1()})
			}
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

// v1QueueNext is the first due row of a pair in the panel queue, behind after if given.
func (k Keeper) v1QueueNext(ctx context.Context, pair types.Hash32Key, after *types.V1PanelQueueKey, height uint64) (types.V1PanelQueueKey, bool, error) {
	rows := new(collections.Range[types.V1PanelQueueKey])
	if after != nil {
		rows = rows.StartExclusive(*after)
	} else {
		rows = rows.StartInclusive(collections.Join3(pair, uint64(0), types.Hash32Key(make([]byte, types.Hash32Len))))
	}
	key, found, err := k.v1QueueSeek(ctx, rows)
	return key, found && bytes.Equal(key.K1(), pair) && key.K2() <= height, err
}

func (k Keeper) v1QueueSeek(ctx context.Context, rows collections.Ranger[types.V1PanelQueueKey]) (key types.V1PanelQueueKey, found bool, err error) {
	iter, err := k.V1C3.AssignQueue.Iterate(ctx, rows)
	if err != nil {
		return key, false, err
	}
	defer iter.Close()
	if !iter.Valid() {
		return key, false, nil
	}
	key, err = iter.Key()
	return key, err == nil, err
}

func (k Keeper) v1RetryAssign(ctx context.Context, key types.V1PanelQueueKey, at uint64) error {
	if err := k.V1C3.AssignQueue.Remove(ctx, key); err != nil {
		return err
	}
	panel, err := k.V1C3.Panel.Get(ctx, key.K3())
	if err != nil {
		return err
	}
	panel.SampledHeight = at
	if err := k.V1C3.Panel.Set(ctx, key.K3(), panel); err != nil {
		return err
	}
	return k.V1C3.AssignQueue.Set(ctx, types.NewV1PanelQueueKey(panel))
}

func (k Keeper) v1RunPanelDue(ctx context.Context, height uint64) error {
	return sweepDueRows(ctx, k, k.V1C3.PanelDue, dueBy(pairHeight[[]byte], height), height, int(types.V1PanelDueItemsPerBlock),
		func(ctx context.Context, key types.DeadlineIndexKey) error {
			return k.v1PanelDue(ctx, key.K2(), key.K1(), height)
		},
		func(ctx context.Context, key types.DeadlineIndexKey, _ error) error {
			return k.v1RetryPanelDue(ctx, key, height+v1C3RetryBlocks)
		})
}

func (k Keeper) v1RetryPanelDue(ctx context.Context, key types.DeadlineIndexKey, at uint64) error {
	panel, err := k.V1C3.Panel.Get(ctx, key.K2())
	if errIsNotFound(err) {
		return k.V1C3.PanelDue.Remove(ctx, key)
	}
	if err != nil {
		return err
	}
	panel.NextDueHeight = at
	return k.v1SavePanel(ctx, panel, key.K1())
}

func (k Keeper) v1RunPenalties(ctx context.Context, height uint64) error {
	return sweepDueRows(ctx, k, k.V1C3.PenaltyDue, dueBy(pairHeight[uint64], height), height, int(types.V1VerifierPenaltiesPerBlock),
		func(ctx context.Context, key collections.Pair[uint64, uint64]) error {
			return k.v1ExecutePenalty(ctx, key.K2(), height)
		},
		func(ctx context.Context, key collections.Pair[uint64, uint64], _ error) error {
			return k.v1RetryPenalty(ctx, key, height)
		})
}

// v1RetryPenalty pushes a failed penalty back by v1C3RetryBlocks; after
// V1VerifierPenaltyMaxAttempts failures it is held for x/gov (L1): it stays
// pending (and keeps the bond in) until x/gov applies or cancels it.
func (k Keeper) v1RetryPenalty(ctx context.Context, key collections.Pair[uint64, uint64], height uint64) error {
	penalty, err := k.V1C3.Penalty.Get(ctx, key.K2())
	if err != nil {
		return err
	}
	if err := k.V1C3.PenaltyDue.Remove(ctx, key); err != nil {
		return err
	}
	params, err := k.Params.Get(ctx)
	if err != nil {
		return err
	}
	if err := k.v1BeginVerifierWait(ctx, params.Verification, &penalty, height); err != nil {
		return err
	}
	penalty.FailedAttempts++
	if penalty.FailedAttempts >= types.V1VerifierPenaltyMaxAttempts {
		penalty.ManualHold = true
		if err := k.V1C3.Penalty.Set(ctx, key.K2(), penalty); err != nil {
			return err
		}
		return emitTypedEvent(ctx, &types.EventV1VerifierPenaltyHeld{PenaltyId: penalty.PenaltyId, Verifier: penalty.Verifier})
	}
	penalty.ExecuteAtHeight = height + v1C3RetryBlocks
	if err := k.V1C3.Penalty.Set(ctx, key.K2(), penalty); err != nil {
		return err
	}
	return k.V1C3.PenaltyDue.Set(ctx, collections.Join(penalty.ExecuteAtHeight, key.K2()))
}
