package keeper

import (
	"context"
	"slices"

	"cosmossdk.io/collections"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// The pauses after repeated faults of being late or silent (verification field 252). A
// Worker gets no new orders for a while, a Verifier no new audits. Nothing else follows:
// neither money nor the cheat count nor what is under way changes.

type faultPauseKey = collections.Pair[types.AddrKey, uint32]

// faultPauseAt is an index entry: a height, and the row it is about.
type faultPauseAt = collections.Triple[uint64, types.AddrKey, uint32]

func faultPauseHeight(at faultPauseAt) uint64 { return at.K1() }

// noteFault counts a fault of an operator, and pauses it when there are more than the rule
// lets go. thin, if set, says that too few Verifiers would be left without it; the count
// then starts again and nothing else happens. The caller has made sure that no outage
// explains the fault. It costs no gas: who reports a fault does not pay for its count.
func (k Keeper) noteFault(ctx context.Context, kind types.FaultPauseKindV1, operator string, fault types.FaultPauseEntryV1, thin func(context.Context) (*types.EventFaultPauseWaived, error)) error {
	free := withoutGas(ctx)
	params, err := k.Params.Get(free)
	if err != nil {
		return err
	}
	rule := params.Verification.FaultPauseRule(kind)
	if rule == nil {
		return nil
	}
	raw, err := k.sessionAddressToStore("operator_address", operator)
	if err != nil {
		return err
	}
	key := collections.Join(types.AddrKey(raw), uint32(kind))
	old, err := k.Penalty.FaultPauses.Get(free, key)
	if err != nil && !errIsNotFound(err) {
		return err
	}
	height := fault.Height
	if old.PausedUntilHeight > height {
		return nil
	}
	if old.PausedUntilHeight != 0 {
		// It ends in this block.
		if old, err = k.expireFaultPause(ctx, key, old, height); err != nil {
			return err
		}
	}
	row := old
	row.OperatorAddress, row.Kind = operator, kind
	row.Entries = countedFaults(append(slices.Clone(old.Entries), fault), *rule, height)
	if !exceedsRule(row.Entries, *rule) {
		return k.setFaultPause(free, key, old, row)
	}
	if thin != nil {
		if waived, err := thin(free); err != nil {
			return err
		} else if waived != nil {
			waived.OperatorAddress, waived.Kind, waived.Height = operator, kind, height
			row.Entries = nil
			if err := k.setFaultPause(free, key, old, row); err != nil {
				return err
			}
			return emitTypedEvent(ctx, waived)
		}
	}
	blocks := rule.BaseBlocks
	if old.RepeatUntilHeight >= height {
		blocks = min(max(blocks, 2*old.LastPauseBlocks), rule.MaxBlocks)
	}
	until, overflow := shared.CheckedHeightAddV1(height, blocks)
	if overflow {
		return nil
	}
	repeat, overflow := shared.CheckedHeightAddV1(until, rule.WindowBlocks)
	if overflow {
		return nil
	}
	row = types.FaultPauseState{
		OperatorAddress: operator, Kind: kind, PausedUntilHeight: until, PausedHeight: height, LastPauseBlocks: blocks, RepeatUntilHeight: repeat,
		PausedBy: row.Entries, PreviousPauseBlocks: old.LastPauseBlocks, PreviousRepeatUntilHeight: old.RepeatUntilHeight,
	}
	if err := k.setFaultPause(free, key, old, row); err != nil {
		return err
	}
	if err := k.refreshFaultPause(ctx, key, operator, height); err != nil {
		return err
	}
	return emitTypedEvent(ctx, &types.EventFaultPaused{OperatorAddress: operator, Kind: kind, Height: height, PausedUntilHeight: until, Faults: row.PausedBy})
}

// countedFaults keeps the faults inside the window, and of one gateway only the newest that
// can matter.
func countedFaults(faults []types.FaultPauseEntryV1, rule types.FaultPauseRuleV1, height uint64) []types.FaultPauseEntryV1 {
	of := map[string]uint32{}
	var kept []types.FaultPauseEntryV1
	for _, fault := range slices.Backward(faults) {
		if height-min(height, fault.Height) < rule.WindowBlocks && of[fault.GatewayAddress] <= rule.FreeCount {
			of[fault.GatewayAddress]++
			kept = append(kept, fault)
		}
	}
	slices.Reverse(kept)
	return kept
}

// exceedsRule reports more faults than are free. Orders that were not finished have to be of
// two gateways at least: one alone could make them up.
func exceedsRule(faults []types.FaultPauseEntryV1, rule types.FaultPauseRuleV1) bool {
	if uint64(len(faults)) <= uint64(rule.FreeCount) {
		return false
	}
	return rule.Kind != types.FaultPauseKindV1_FAULT_PAUSE_KIND_V1_INFER_TIMEOUT ||
		slices.ContainsFunc(faults, func(fault types.FaultPauseEntryV1) bool { return fault.GatewayAddress != faults[0].GatewayAddress })
}

// refreshFaultPause has the dispatch of a Worker follow its pauses. The draw of Verifiers
// reads theirs. It costs no gas either: who declares an outage does not pay for each pause.
func (k Keeper) refreshFaultPause(ctx context.Context, key faultPauseKey, operator string, height uint64) error {
	ctx = withoutGas(ctx)
	if types.FaultPauseKindV1(key.K2()).OfVerifier() {
		return nil
	}
	return k.refreshTimeoutPause(ctx, operator, key.K1(), height)
}

// faultPaused reports a pause of the operator, as a Verifier or as a Worker, that goes on.
func (k Keeper) faultPaused(ctx context.Context, operator types.AddrKey, verifier bool, height uint64) (bool, error) {
	paused := false
	err := k.Penalty.FaultPauses.Walk(withoutGas(ctx), collections.NewPrefixedPairRange[types.AddrKey, uint32](operator), func(_ faultPauseKey, row types.FaultPauseState) (bool, error) {
		paused = row.Kind.OfVerifier() == verifier && row.PausedUntilHeight > height
		return paused, nil
	})
	return paused, err
}

// faultPauseDue is the height the row is looked at next. Without a pause it is the first at
// which nothing in it can matter, whatever the window is by then.
func faultPauseDue(row types.FaultPauseState) uint64 {
	if row.PausedUntilHeight != 0 {
		return row.PausedUntilHeight
	}
	due := uint64(0)
	if row.RepeatUntilHeight != 0 {
		due = row.RepeatUntilHeight + 1
	}
	if n := len(row.Entries); n != 0 {
		due = max(due, saturatingAdd(row.Entries[n-1].Height, types.FaultPauseWindowMaximum))
	}
	return due
}

// setFaultPause replaces a row, or drops it when nothing is left in it, with its indexes.
func (k Keeper) setFaultPause(ctx context.Context, key faultPauseKey, old, row types.FaultPauseState) error {
	was, is := faultPauseDue(old), faultPauseDue(row)
	if was != 0 && was != is {
		if err := k.Penalty.FaultPauseDue.Remove(ctx, collections.Join3(was, key.K1(), key.K2())); err != nil {
			return err
		}
	}
	had, has := faultHeights(old), faultHeights(row)
	for _, height := range had {
		if !slices.Contains(has, height) {
			if err := k.Penalty.FaultPauseFaults.Remove(ctx, collections.Join3(height, key.K1(), key.K2())); err != nil {
				return err
			}
		}
	}
	for _, height := range has {
		if !slices.Contains(had, height) {
			if err := k.Penalty.FaultPauseFaults.Set(ctx, collections.Join3(height, key.K1(), key.K2())); err != nil {
				return err
			}
		}
	}
	if is == 0 {
		return k.Penalty.FaultPauses.Remove(ctx, key)
	}
	if was != is {
		if err := k.Penalty.FaultPauseDue.Set(ctx, collections.Join3(is, key.K1(), key.K2())); err != nil {
			return err
		}
	}
	return k.Penalty.FaultPauses.Set(ctx, key, row)
}

func faultHeights(row types.FaultPauseState) []uint64 {
	var heights []uint64
	for _, faults := range [][]types.FaultPauseEntryV1{row.PausedBy, row.Entries} {
		for _, fault := range faults {
			if !slices.Contains(heights, fault.Height) {
				heights = append(heights, fault.Height)
			}
		}
	}
	return heights
}

// endFaultPauses ends the pauses that ran out and drops the rows in which nothing matters.
func (k Keeper) endFaultPauses(ctx context.Context, height uint64, limit int) error {
	return sweepDueRows(ctx, k, k.Penalty.FaultPauseDue, dueBy(faultPauseHeight, height), height, limit, func(ctx context.Context, at faultPauseAt) error {
		key := collections.Join(at.K2(), at.K3())
		old, err := k.Penalty.FaultPauses.Get(ctx, key)
		if errIsNotFound(err) {
			return k.Penalty.FaultPauseDue.Remove(ctx, at)
		}
		if err != nil {
			return err
		}
		if old.PausedUntilHeight == 0 {
			return k.setFaultPause(ctx, key, old, types.FaultPauseState{})
		}
		_, err = k.expireFaultPause(ctx, key, old, height)
		return err
	}, nil)
}

func (k Keeper) expireFaultPause(ctx context.Context, key faultPauseKey, old types.FaultPauseState, height uint64) (types.FaultPauseState, error) {
	row := old
	row.PausedUntilHeight = 0
	if err := k.setFaultPause(withoutGas(ctx), key, old, row); err != nil {
		return row, err
	}
	return row, k.faultPauseEnded(ctx, key, row, types.FaultPauseEndV1_FAULT_PAUSE_END_V1_EXPIRED, height)
}

func (k Keeper) faultPauseEnded(ctx context.Context, key faultPauseKey, row types.FaultPauseState, end types.FaultPauseEndV1, height uint64) error {
	if err := k.refreshFaultPause(ctx, key, row.OperatorAddress, height); err != nil {
		return err
	}
	return emitTypedEvent(ctx, &types.EventFaultPauseEnded{OperatorAddress: row.OperatorAddress, Kind: row.Kind, Height: height, End: end})
}

// excuseFaults takes out the faults found in [from, height), which an outage that is only
// declared now explains. A pause that they were needed for is undone. The caller bounds the
// range.
func (k Keeper) excuseFaults(ctx context.Context, from, height uint64) error {
	free := withoutGas(ctx)
	var keys []faultPauseKey
	type rowID struct {
		operator string
		kind     uint32
	}
	seen := map[rowID]bool{}
	for at := from; at < height; at++ {
		if err := k.Penalty.FaultPauseFaults.Walk(free, collections.NewPrefixedTripleRange[uint64, types.AddrKey, uint32](at), func(at faultPauseAt) (bool, error) {
			if id := (rowID{string(at.K2()), at.K3()}); !seen[id] {
				seen[id] = true
				keys = append(keys, collections.Join(at.K2(), at.K3()))
			}
			return false, nil
		}); err != nil {
			return err
		}
	}
	if len(keys) == 0 {
		return nil
	}
	params, err := k.Params.Get(free)
	if err != nil {
		return err
	}
	excused := func(fault types.FaultPauseEntryV1) bool { return fault.Height >= from && fault.Height < height }
	for _, key := range keys {
		old, err := k.Penalty.FaultPauses.Get(free, key)
		if err != nil {
			return err
		}
		row := old
		row.Entries = slices.DeleteFunc(slices.Clone(old.Entries), excused)
		row.PausedBy = slices.DeleteFunc(slices.Clone(old.PausedBy), excused)
		rule := params.Verification.FaultPauseRule(old.Kind)
		undone := len(row.PausedBy) != len(old.PausedBy) && (rule == nil || !exceedsRule(row.PausedBy, *rule))
		if undone {
			row = types.FaultPauseState{
				OperatorAddress: old.OperatorAddress, Kind: old.Kind, Entries: append(row.PausedBy, row.Entries...),
				LastPauseBlocks: old.PreviousPauseBlocks, RepeatUntilHeight: old.PreviousRepeatUntilHeight,
			}
		}
		if err := k.setFaultPause(free, key, old, row); err != nil {
			return err
		}
		if undone && old.PausedUntilHeight != 0 {
			if err := k.faultPauseEnded(ctx, key, old, types.FaultPauseEndV1_FAULT_PAUSE_END_V1_OUTAGE, height); err != nil {
				return err
			}
		}
	}
	return nil
}

// noteVerifierFault counts a missed seat or a vote that was not revealed. A Verifier that
// the audits of the order's model cannot do without goes on, except after a vote that it
// kept to itself while the others did not agree: it could have been a wrong one.
func (k Keeper) noteVerifierFault(ctx context.Context, kind types.FaultPauseKindV1, verifier string, taskID []byte, height uint64) error {
	thin := func(ctx context.Context) (*types.EventFaultPauseWaived, error) {
		return k.verifiersThin(ctx, verifier, types.NewTaskKey(taskID), height)
	}
	if kind == types.FaultPauseKindV1_FAULT_PAUSE_KIND_V1_UNREVEALED_DISPUTED {
		thin = nil
	}
	return k.noteFault(ctx, kind, verifier, types.FaultPauseEntryV1{Height: height, TaskId: v1CloneBytes(taskID)}, thin)
}

// verifiersThin says that fewer independent Verifiers than a panel needs would be in service
// for the model and environment class of an order without this one; nil if enough are.
func (k Keeper) verifiersThin(ctx context.Context, verifier string, taskKey types.TaskKey, height uint64) (*types.EventFaultPauseWaived, error) {
	panel, err := k.V1C3.Panel.Get(ctx, taskKey)
	if errIsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	params, _, err := k.v1C3TaskParams(ctx, taskKey)
	if err != nil {
		return nil, err
	}
	check, err := k.v1PoolEligibilityAt(ctx, height)
	if err != nil {
		return nil, err
	}
	operators, err := k.v1ClassPool(ctx, panel.RequiredEnvClassId)
	if err != nil {
		return nil, err
	}
	var others []v1Candidate
	for _, operator := range operators {
		if operator == verifier {
			continue
		}
		if raw, err := k.addressCodec.StringToBytes(operator); err != nil {
			continue
		} else if reference, err := k.V1C3.Reference.Has(ctx, raw); err != nil {
			return nil, err
		} else if reference {
			continue
		}
		if candidate, ok := k.v1VerifierEligible(ctx, check.hub, operator, panel.ModelId, check.minBond, check.epoch, params); ok {
			others = append(others, candidate)
		}
	}
	// With a majority of reference Verifiers one independent seat is left.
	required := uint32(1)
	if !params.Verification.ForceReferenceMajority {
		required = params.Verification.MinIndependentVerifiersPure
	}
	left := uint32(len(v1GroupEntities(others, nil)))
	if left >= required {
		return nil, nil
	}
	return &types.EventFaultPauseWaived{ModelId: v1CloneBytes(panel.ModelId), EnvironmentClass: panel.RequiredEnvClassId, InService: left, Required: required}, nil
}

// OperatorPauses returns why an operator gets no new work.
func (q *queryServer) OperatorPauses(ctx context.Context, req *types.QueryOperatorPausesRequest) (*types.QueryOperatorPausesResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "request is required")
	}
	raw, operator, err := q.k.canonicalAddress("operator_address", req.OperatorAddress)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	response := &types.QueryOperatorPausesResponse{}
	hub, err := q.k.v1C3Hub()
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	bond, _, err := hub.V1VerifierBond(ctx, operator)
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	response.PauseReasons = bond.PauseReasons
	if err := q.k.Penalty.FaultPauses.Walk(ctx, collections.NewPrefixedPairRange[types.AddrKey, uint32](types.AddrKey(raw)), func(_ faultPauseKey, row types.FaultPauseState) (bool, error) {
		response.FaultPauses = append(response.FaultPauses, row)
		return false, nil
	}); err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	material, err := q.k.Penalty.MaterialPauses.Get(ctx, types.AddrKey(raw))
	if err == nil {
		response.MaterialPause = &material
	} else if !errIsNotFound(err) {
		return nil, status.Error(codes.Internal, err.Error())
	}
	return response, nil
}
