package keeper

import (
	"context"
	"fmt"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/task/types"
)

// exportV1C3Genesis exports the C3 rows into v1_consequences.v1_panel. The
// in-flight counts, the deadline, queue, pool and penalty indexes are derived
// and rebuilt at import.
func (k Keeper) exportV1C3Genesis(ctx context.Context, genesis *types.GenesisState) error {
	out := types.V1PanelGenesisState{}
	empty := true
	seq, err := k.V1C3.Seq.Get(ctx)
	if err == nil {
		out.Seq, empty = seq, false
	} else if !errIsNotFound(err) {
		return err
	}
	if out.Seq.NextPenaltyId == 0 {
		out.Seq.NextPenaltyId = 1
	}
	walk := func(n int) {
		if n > 0 {
			empty = false
		}
	}
	if err := k.V1C3.Panel.Walk(ctx, nil, func(_ types.TaskKey, v types.V1PanelAssignmentState) (bool, error) {
		out.Panels = append(out.Panels, v)
		return false, nil
	}); err != nil {
		return err
	}
	walk(len(out.Panels))
	if err := k.V1C3.Vote.Walk(ctx, nil, func(_ collections.Pair[types.Hash32Key, types.AddrKey], v types.V1PanelVoteState) (bool, error) {
		out.Votes = append(out.Votes, v)
		return false, nil
	}); err != nil {
		return err
	}
	walk(len(out.Votes))
	if err := k.V1C3.Backlog.Walk(ctx, nil, func(_ collections.Pair[types.Hash32Key, types.Hash32Key], v types.ModelEnvVerifyBacklogState) (bool, error) {
		out.Backlogs = append(out.Backlogs, v)
		return false, nil
	}); err != nil {
		return err
	}
	walk(len(out.Backlogs))
	if err := k.V1C3.Standing.Walk(ctx, nil, func(_ types.AddrKey, v types.V1VerifierStandingState) (bool, error) {
		out.Standings = append(out.Standings, v)
		return false, nil
	}); err != nil {
		return err
	}
	walk(len(out.Standings))
	if err := k.V1C3.Penalty.Walk(ctx, nil, func(_ uint64, v types.V1VerifierPendingPenaltyState) (bool, error) {
		out.PendingPenalties = append(out.PendingPenalties, v)
		return false, nil
	}); err != nil {
		return err
	}
	walk(len(out.PendingPenalties))
	if err := k.V1C3.Reference.Walk(ctx, nil, func(_ types.AddrKey, v types.ReferenceVerifierState) (bool, error) {
		out.ReferenceVerifiers = append(out.ReferenceVerifiers, v)
		return false, nil
	}); err != nil {
		return err
	}
	walk(len(out.ReferenceVerifiers))
	if err := k.V1C3.ExemptValidator.Walk(ctx, nil, func(_ string, v types.ExemptValidatorState) (bool, error) {
		out.ExemptValidators = append(out.ExemptValidators, v)
		return false, nil
	}); err != nil {
		return err
	}
	walk(len(out.ExemptValidators))
	if err := k.V1C3.EnvClass.Walk(ctx, nil, func(_ types.AddrKey, v types.OperatorEnvClassState) (bool, error) {
		out.OperatorEnvClasses = append(out.OperatorEnvClasses, v)
		return false, nil
	}); err != nil {
		return err
	}
	walk(len(out.OperatorEnvClasses))
	if err := k.V1C3.TaskEnv.Walk(ctx, nil, func(_ types.TaskKey, v types.V1TaskEnvClassState) (bool, error) {
		out.TaskEnvClasses = append(out.TaskEnvClasses, v)
		return false, nil
	}); err != nil {
		return err
	}
	walk(len(out.TaskEnvClasses))
	if err := k.V1C3.PoolSnapshot.Walk(ctx, nil, func(_ collections.Triple[types.Hash32Key, types.Hash32Key, uint64], v types.V1PoolSnapshotState) (bool, error) {
		out.PoolSnapshots = append(out.PoolSnapshots, v)
		return false, nil
	}); err != nil {
		return err
	}
	walk(len(out.PoolSnapshots))
	if err := k.V1C3.DrawRound.Walk(ctx, nil, func(_ types.Hash32Key, v types.V1PanelDrawRoundState) (bool, error) {
		out.DrawRounds = append(out.DrawRounds, v)
		return false, nil
	}); err != nil {
		return err
	}
	walk(len(out.DrawRounds))
	if empty {
		return nil
	}
	if genesis.V1Consequences == nil {
		seq, err := k.v1Seq(ctx)
		if err != nil {
			return err
		}
		genesis.V1Consequences = &types.V1ConsequenceGenesisState{Seq: seq}
	}
	genesis.V1Consequences.V1Panel = &out
	return nil
}

// initV1C3Genesis imports the C3 rows and rebuilds the derived stores.
func (k Keeper) initV1C3Genesis(ctx context.Context, genesis types.GenesisState) error {
	if genesis.V1Consequences == nil || genesis.V1Consequences.V1Panel == nil {
		return nil
	}
	in := genesis.V1Consequences.V1Panel
	if err := types.ValidateV1C3Genesis(*in); err != nil {
		return err
	}
	stateHeight := uint64(max(sdk.UnwrapSDKContext(ctx).BlockHeight(), 0))
	if stateHeight > 0 {
		stateHeight--
	}
	if err := k.V1C3.Seq.Set(ctx, in.Seq); err != nil {
		return err
	}
	for _, frozen := range in.TaskEnvClasses {
		if err := k.V1C3.TaskEnv.Set(ctx, types.NewTaskKey(frozen.TaskId), frozen); err != nil {
			return err
		}
	}
	checkFrozenParams := genesis.Params.Verification.V1ProtocolEnabled || len(genesis.TaskCores) > 0
	for _, panel := range in.Panels {
		taskKey := types.NewTaskKey(panel.TaskId)
		if checkFrozenParams {
			if hasCore, err := k.TaskCore.Has(ctx, taskKey); err != nil {
				return err
			} else if hasCore {
				frozenParams, err := k.ParamsForTask(ctx, taskKey)
				if err != nil {
					return err
				}
				if frozenParams.Verification.ForceReferenceMajority && panel.DrawRule != types.V1PanelDrawRuleSampled {
					return fmt.Errorf("V1 panel of task %x uses draw_rule %d under force_reference_majority", panel.TaskId, panel.DrawRule)
				}
			}
		}
		if err := k.v1SavePanel(ctx, panel, 0); err != nil {
			return err
		}
		if panel.Stage == types.V1PanelStageV1_V1_PANEL_STAGE_V1_AWAITING_ASSIGNMENT {
			if panel.DrawRule == types.V1PanelDrawRuleRounds {
				lock, err := k.V1C2.MaterialLock.Get(ctx, taskKey)
				if err != nil && !errIsNotFound(err) {
					return err
				}
				if err == nil {
					_, hasFrozen, ferr := k.v1FrozenTaskEnv(ctx, taskKey)
					if ferr != nil {
						return ferr
					}
					wantQueued := hasFrozen && lock.Phase == types.V1MaterialPhaseV1_V1_MATERIAL_PHASE_V1_LOCKED
					if (panel.QueuedHeight != 0) != wantQueued {
						return fmt.Errorf("V1 panel of task %x draw queue state disagrees with its material lock", panel.TaskId)
					}
				}
				if err := k.V1C3.Unseated.Set(ctx, types.NewV1UnseatedKey(panel)); err != nil {
					return err
				}
				if panel.QueuedHeight != 0 {
					if err := k.V1C3.DrawQueue.Set(ctx, types.NewV1DrawQueueKey(panel)); err != nil {
						return err
					}
				}
			} else {
				if err := k.V1C3.AssignQueue.Set(ctx, types.NewV1PanelQueueKey(panel)); err != nil {
					return err
				}
			}
		}
		// A standing substitute the panel may still wake is an open
		// obligation (CHAINFIX1). The votes are imported after the panels,
		// so a release here finds no seat to keep.
		if v1SubstitutesWakeable(panel) {
			if err := k.v1SyncSubstituteIndex(ctx, panel); err != nil {
				return err
			}
		}
	}
	for _, round := range in.DrawRounds {
		if stateHeight > 0 && round.AnchorHeight > stateHeight {
			return fmt.Errorf("V1 panel draw round anchor height %d exceeds genesis state height %d", round.AnchorHeight, stateHeight)
		}
		if err := k.V1C3.DrawRound.Set(ctx, types.V1PanelPairID(round.ModelId, round.EnvClassId), round); err != nil {
			return err
		}
	}
	for _, vote := range in.Votes {
		raw, err := k.v1C3AddrKey("verifier", vote.Verifier)
		if err != nil {
			return err
		}
		if err := k.V1C3.Vote.Set(ctx, collections.Join(types.Hash32Key(vote.TaskId), raw), vote); err != nil {
			return err
		}
		if err := k.V1C3.VerifierTaskIdx.Set(ctx, collections.Join(raw, types.Hash32Key(vote.TaskId))); err != nil {
			return err
		}
		if vote.HoldsInflight {
			if err := k.v1AddInflight(ctx, raw, 1); err != nil {
				return err
			}
		}
	}
	for _, backlog := range in.Backlogs {
		if err := k.v1SetBacklog(ctx, backlog); err != nil {
			return err
		}
	}
	for _, standing := range in.Standings {
		raw, err := k.v1C3AddrKey("verifier", standing.Verifier)
		if err != nil {
			return err
		}
		if err := k.V1C3.Standing.Set(ctx, raw, standing); err != nil {
			return err
		}
	}
	for _, penalty := range in.PendingPenalties {
		raw, err := k.v1C3AddrKey("verifier", penalty.Verifier)
		if err != nil {
			return err
		}
		if err := k.V1C3.Penalty.Set(ctx, penalty.PenaltyId, penalty); err != nil {
			return err
		}
		if end := v1VerifierWaitEnd(penalty, genesis.Params.Verification); end != 0 {
			if err := k.Penalty.VerifierWaitDue.Set(ctx, collections.Join(end, penalty.PenaltyId)); err != nil {
				return err
			}
		}
		if !penalty.ManualHold {
			if err := k.V1C3.PenaltyDue.Set(ctx, collections.Join(penalty.ExecuteAtHeight, penalty.PenaltyId)); err != nil {
				return err
			}
		}
		if err := k.V1C3.VerifierPenaltyIdx.Set(ctx, collections.Join(raw, penalty.PenaltyId)); err != nil {
			return err
		}
	}
	for _, ref := range in.ReferenceVerifiers {
		raw, err := k.v1C3AddrKey("operator", ref.OperatorAddress)
		if err != nil {
			return err
		}
		if err := k.V1C3.Reference.Set(ctx, raw, ref); err != nil {
			return err
		}
	}
	for _, validator := range in.ExemptValidators {
		if err := k.V1C3.ExemptValidator.Set(ctx, validator.ValidatorAddress, validator); err != nil {
			return err
		}
	}
	for _, env := range in.OperatorEnvClasses {
		raw, err := k.v1C3AddrKey("operator", env.OperatorAddress)
		if err != nil {
			return err
		}
		if err := k.V1C3.EnvClass.Set(ctx, raw, env); err != nil {
			return err
		}
		if env.InPool {
			if err := k.V1C3.EnvPool.Set(ctx, collections.Join(types.Hash32Key(types.V1EnvClassHash(env.EnvClassId)), raw)); err != nil {
				return err
			}
		}
	}
	for _, snapshot := range in.PoolSnapshots {
		if err := k.V1C3.PoolSnapshot.Set(ctx, v1PoolSnapshotKey(snapshot.ModelId, snapshot.EnvClassId, snapshot.Height), snapshot); err != nil {
			return err
		}
	}
	return nil
}
