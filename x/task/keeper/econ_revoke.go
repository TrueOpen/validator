package keeper

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

const (
	// revocationsPerBlock bounds the overturned tasks one EndBlock handles.
	revocationsPerBlock = 16
	// revocationRetryBlocks is how long a failed revocation waits.
	revocationRetryBlocks = uint64(600)
	// renewalScanOrders bounds the later orders of a session searched for renewals
	// of an overturned task. A renewal beyond it that has not settled is still
	// refused at settlement by anchorOverturned.
	renewalScanOrders = uint64(256)
)

// overturnDispatchBasis takes the emission of a task away after a dispatch
// challenge against its gateway was upheld: how its Worker was chosen is no longer
// proven, so the task counts as COMMERCIAL. The money paid for the task stays with
// everyone. The renewals anchored to it and what x/emission has already recorded
// are left to EndBlock, so the challenge has a small fixed cost and cannot fail
// for the size of a session or for the state of another module.
//
// A challenge about a record of another gateway, or about a task that was never
// recorded, changes nothing.
func (k Keeper) overturnDispatchBasis(ctx context.Context, taskID []byte, builder string) {
	_ = k.runEconHook(ctx, "overturn_basis", taskID, func(ctx context.Context) error {
		key := types.NewTaskKey(taskID)
		basis, err := k.Econ.DispatchBasis.Get(ctx, key)
		if errIsNotFound(err) || err == nil && basis.Kind == types.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_COMMERCIAL {
			return nil
		}
		if err != nil {
			return err
		}
		record, err := k.readDispatchRecord(ctx, taskID)
		if err != nil || record.BuilderAddress != builder {
			return err
		}
		return k.setBasisOverturned(ctx, key)
	})
}

// setBasisOverturned makes a task COMMERCIAL and queues it for this block.
func (k Keeper) setBasisOverturned(ctx context.Context, key types.TaskKey) error {
	if err := k.Econ.DispatchBasis.Set(ctx, key, types.TaskDispatchBasisState{
		TaskId: bytes.Clone(key), Kind: types.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_COMMERCIAL, AnchorTaskIdOrZero32: make([]byte, types.Hash32Len),
	}); err != nil {
		return err
	}
	height, err := currentBlockHeight(ctx)
	if err != nil {
		return err
	}
	return k.queueRevocation(ctx, key, height)
}

// barFromEmission remembers that a gateway dispatched an order twice, if the chain
// has no record of the order yet. A record that shows only one of the two acceptances
// is COMMERCIAL then. The row goes at closeHeight, when no record of the order can
// come any more; the revocation queue carries that work.
func (k Keeper) barFromEmission(ctx context.Context, taskID []byte, builder string, closeHeight uint64) {
	_ = k.runEconHook(ctx, "bar_from_emission", taskID, func(ctx context.Context) error {
		params, err := k.Params.Get(ctx)
		if err != nil || params.Fee.FeeRuleVersion != types.TaskFeeRuleVersionV5 {
			return err
		}
		key := types.NewTaskKey(taskID)
		if recorded, err := k.DispatchRecord.Has(ctx, key); err != nil || recorded {
			return err
		}
		gateway, err := k.v1C3AddrKey("gateway", builder)
		if err != nil {
			return err
		}
		if err := k.Econ.BarredOrders.Set(ctx, collections.Join(key, gateway)); err != nil {
			return err
		}
		return k.queueRevocation(ctx, key, closeHeight+1)
	})
}

func (k Keeper) barredFromEmission(ctx context.Context, taskID []byte, builder string) (bool, error) {
	gateway, err := k.v1C3AddrKey("gateway", builder)
	if err != nil {
		return false, err
	}
	return k.Econ.BarredOrders.Has(ctx, collections.Join(types.NewTaskKey(taskID), gateway))
}

func (k Keeper) queueRevocation(ctx context.Context, key types.TaskKey, height uint64) error {
	return k.Econ.PendingRevocations.Set(ctx, collections.Join(height, key))
}

// anchorOverturned reports whether the anchor of a renewal lost its own basis.
func (k Keeper) anchorOverturned(ctx context.Context, basis types.TaskDispatchBasisState) (bool, error) {
	if basis.Kind != types.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_RENEWAL {
		return false, nil
	}
	anchor, err := k.Econ.DispatchBasis.Get(ctx, types.NewTaskKey(basis.AnchorTaskIdOrZero32))
	if errIsNotFound(err) {
		// Removed with its task, which happens only after its challenges ended.
		return false, nil
	}
	return err == nil && anchor.Kind != types.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_DRAWN, err
}

// processRevocations is the EndBlock step. A task whose revocation fails is tried
// again later, and keeps its rows until it succeeds.
func (k Keeper) processRevocations(ctx context.Context, height uint64) error {
	iter, err := k.Econ.PendingRevocations.Iterate(ctx, collections.NewPrefixUntilPairRange[uint64, types.TaskKey](height))
	if err != nil {
		return err
	}
	due := make([]collections.Pair[uint64, types.TaskKey], 0, revocationsPerBlock)
	for ; iter.Valid() && len(due) < revocationsPerBlock; iter.Next() {
		row, err := iter.Key()
		if err != nil {
			_ = iter.Close()
			return err
		}
		due = append(due, collections.Join(row.K1(), bytes.Clone(row.K2())))
	}
	if err := iter.Close(); err != nil {
		return err
	}
	for _, row := range due {
		if err := k.Econ.PendingRevocations.Remove(ctx, row); err != nil {
			return err
		}
		if err := k.Econ.BarredOrders.Clear(ctx, collections.NewPrefixedPairRange[types.TaskKey, types.AddrKey](row.K2())); err != nil {
			return err
		}
		if err := k.runEconHook(ctx, "revoke_order_flow", row.K2(), func(ctx context.Context) error {
			if err := k.overturnRenewals(ctx, row.K2()); err != nil {
				return err
			}
			return k.revokeRecordedFlow(ctx, row.K2())
		}); err != nil {
			if err := k.queueRevocation(ctx, row.K2(), height+revocationRetryBlocks); err != nil {
				return err
			}
		}
	}
	return nil
}

// overturnRenewals overturns the renewals anchored to a task. They are later
// orders of the same session.
func (k Keeper) overturnRenewals(ctx context.Context, anchor types.TaskKey) error {
	basis, err := k.Econ.DispatchBasis.Get(ctx, anchor)
	if err != nil && !errIsNotFound(err) {
		return err
	}
	if err == nil && basis.Kind != types.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_COMMERCIAL {
		// The row was queued by barFromEmission for a gateway that did not record it.
		return nil
	}
	core, err := k.TaskCore.Get(ctx, anchor)
	if errIsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	stream, err := k.ReadStream(ctx, core.SessionId)
	if errIsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for i := uint64(1); i <= renewalScanOrders; i++ {
		sequence, overflow := checkedAddUint64(core.OrderSequence, i)
		if overflow || sequence >= stream.NextExpectedSequence {
			return nil
		}
		id, err := types.DeriveTaskIDFromRawSession(core.SessionId, sequence)
		if err != nil {
			return err
		}
		basis, err := k.Econ.DispatchBasis.Get(ctx, types.NewTaskKey(id[:]))
		if errIsNotFound(err) {
			continue
		}
		if err != nil {
			return err
		}
		if basis.Kind == types.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_RENEWAL && bytes.Equal(basis.AnchorTaskIdOrZero32, anchor) {
			if err := k.setBasisOverturned(ctx, types.NewTaskKey(id[:])); err != nil {
				return err
			}
		}
	}
	return nil
}

// revocationOwed returns the settlement of an overturned task that x/emission
// still counts. It needs no row of its own: the settlement holds the amount until
// the amount is revoked.
func (k Keeper) revocationOwed(ctx context.Context, key types.TaskKey) (types.TaskSettlementState, bool, error) {
	basis, err := k.Econ.DispatchBasis.Get(ctx, key)
	if errIsNotFound(err) || err == nil && basis.Kind != types.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_COMMERCIAL {
		return types.TaskSettlementState{}, false, nil
	}
	if err != nil {
		return types.TaskSettlementState{}, false, err
	}
	settlement, err := k.ReadTaskSettlement(ctx, key)
	if errIsNotFound(err) {
		return settlement, false, nil
	}
	return settlement, err == nil && mustAmount(settlement.EmissionAmount) != 0, err
}

// revokeRecordedFlow has x/emission take back what a settled task was recorded
// with. A dispatch challenge finds the gateway at fault, so the Worker owes nothing
// for what is minted already. The Checkers keep theirs: they did audit it.
func (k Keeper) revokeRecordedFlow(ctx context.Context, key types.TaskKey) error {
	settlement, owed, err := k.revocationOwed(ctx, key)
	if err != nil || !owed {
		return err
	}
	ledger := k.econHooks().Ledger
	if ledger == nil {
		return types.ErrFeeRule5Unavailable
	}
	core, err := k.TaskCore.Get(ctx, key)
	if err != nil {
		return err
	}
	budget, err := k.TaskBudget.Get(ctx, key)
	if err != nil {
		return err
	}
	stream, err := k.ReadStream(ctx, core.SessionId)
	if err != nil {
		return err
	}
	flow, err := k.orderFlow(core, budget, econPayer(stream, core.UserAddress), settlement.GetWorkerOperatorAddress(),
		settlement.EmissionDay, types.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_DRAWN)
	if err != nil {
		return err
	}
	flow.GatewayUnpaid = settlement.GatewayFeeToSecurityFund
	amount := mustAmount(settlement.EmissionAmount)
	if err := setFlowAmount(&flow, budget, amount); err != nil {
		return err
	}
	outcome := types.AttributeValueRevoked
	if err := ledger.RevokeOrderFlow(ctx, flow, flow.Gateway); errors.Is(err, types.ErrFlowNotRevocable) {
		// Trying again would not help.
		outcome = types.AttributeValueNotRevocable
		sdkContextFrom(ctx).Logger().Error("the emission of an overturned order cannot be taken back",
			"task_id", hex.EncodeToString(key), "day", flow.Day, "amount", amount, "error", err.Error())
	} else if err != nil {
		return err
	}
	settlement.EmissionAmount = shared.NewAmount(0)
	settlement.EmissionExclusionReason = types.EmissionExclusionReasonV1_EMISSION_EXCLUSION_REASON_V1_COMMERCIAL
	if err := k.WriteTaskSettlement(ctx, key, settlement); err != nil {
		return err
	}
	sdkContextFrom(ctx).EventManager().EmitEvent(sdk.NewEvent(types.EventTypeOrderFlowRevoked,
		sdk.NewAttribute(types.AttributeKeyEconHookTask, hex.EncodeToString(key)),
		sdk.NewAttribute(types.AttributeKeyRevokedDay, strconv.FormatUint(flow.Day, 10)),
		sdk.NewAttribute(types.AttributeKeyRevokedAmount, strconv.FormatUint(amount, 10)),
		sdk.NewAttribute(types.AttributeKeyRevokedOutcome, outcome)))
	return nil
}

// forfeitDayReward takes the day's reward of a role from an operator in the step
// that slashes it for cheating on a task. The day is the one the task was reported
// on. A failure changes nothing about the penalty.
func (k Keeper) forfeitDayReward(ctx context.Context, taskID []byte, operator string, checker bool) {
	if len(taskID) != types.Hash32Len {
		return
	}
	settlement, err := k.ReadTaskSettlement(ctx, types.NewTaskKey(taskID))
	if err == nil && settlement.FeeRuleVersion != types.TaskFeeRuleVersionV5 {
		return
	}
	if err != nil {
		// Without the row the fee rule of the task is not known. Before fee rule 5
		// there is nothing to forfeit.
		if params, paramsErr := k.Params.Get(ctx); paramsErr != nil || params.Fee.FeeRuleVersion != types.TaskFeeRuleVersionV5 {
			return
		}
	}
	waiting := false
	if k.runEconHook(ctx, "forfeit_unreported_order", taskID, func(ctx context.Context) (err error) {
		waiting, err = k.forfeitUnreported(ctx, types.NewTaskKey(taskID), operator, checker)
		return err
	}) != nil {
		return
	}
	_ = k.runEconHook(ctx, "forfeit_day_reward", taskID, func(ctx context.Context) error {
		if err != nil {
			return err
		}
		day := settlement.EmissionDay
		if day == 0 && waiting {
			// The order has no day of its own yet. For its Worker it is the day it took
			// the order on. A Checker is paid for the day of the audit, which its
			// penalty has.
			if checker {
				return nil
			}
			budget, err := k.TaskBudget.Get(ctx, types.NewTaskKey(taskID))
			if err != nil {
				return err
			}
			day = budget.QuotaDay
		}
		if day == 0 {
			return fmt.Errorf("the task was not reported to the day ledger")
		}
		return k.forfeitReward(ctx, day, operator, checker)
	})
}

func (k Keeper) forfeitReward(ctx context.Context, day uint64, operator string, checker bool) error {
	ledger := k.econHooks().Ledger
	if ledger == nil {
		return types.ErrFeeRule5Unavailable
	}
	payee, _, err := k.canonicalAddress("operator", operator)
	if err != nil {
		return err
	}
	return ledger.ForfeitDayReward(ctx, day, payee, checker)
}

// forfeitsReward reports whether a Verifier fault is cheating, which also costs the
// reward of the day: a wrong vote, and a vote the Verifier committed to and then hid
// while the other votes disagreed. The second one is found under the exemptions of
// v1PanelResolve and no others: not when the panel had an infrastructure outage, when
// the task's class was paused or uncovered since the panel was drawn, when the panel
// had no block to reveal in, or when the other votes agree. The outage clock extends
// the window by the time the chain stood still. A missed vote is never cheating.
func forfeitsReward(kind types.V1VerifierFaultKindV1) bool {
	return kind == types.V1VerifierFaultKindV1_V1_VERIFIER_FAULT_KIND_V1_WRONG_VOTE ||
		kind == types.V1VerifierFaultKindV1_V1_VERIFIER_FAULT_KIND_V1_UNREVEALED_AS_WRONG
}

// noteForfeitDay keeps the day a Verifier fault was found on with its penalty. The
// penalty is executed a publication window later, when the task may be gone. A wrong
// vote is judged in the block that reports the audit to the day ledger, so the day is
// the one the Checkers of the task are paid for.
func (k Keeper) noteForfeitDay(ctx context.Context, penalty types.V1VerifierPendingPenaltyState) error {
	if !forfeitsReward(penalty.Kind) {
		return nil
	}
	budget, err := k.TaskBudget.Get(ctx, types.NewTaskKey(penalty.TaskId))
	if errIsNotFound(err) || err == nil && budget.FeeRuleVersion != types.TaskFeeRuleVersionV5 {
		return nil
	}
	if err != nil {
		return err
	}
	return k.Econ.ForfeitDays.Set(ctx, penalty.PenaltyId, econDay(ctx))
}

// forfeitCheckerReward takes the day's Checker reward for an executed penalty. After an
// import the noted day is gone and the settlement row, if it is still there, tells it.
func (k Keeper) forfeitCheckerReward(ctx context.Context, penalty types.V1VerifierPendingPenaltyState) error {
	if !forfeitsReward(penalty.Kind) {
		return nil
	}
	day, err := k.Econ.ForfeitDays.Get(ctx, penalty.PenaltyId)
	if errIsNotFound(err) {
		k.forfeitDayReward(ctx, penalty.TaskId, penalty.Verifier, true)
		return nil
	}
	if err != nil {
		return err
	}
	_ = k.runEconHook(ctx, "forfeit_day_reward", penalty.TaskId, func(ctx context.Context) error {
		waiting, err := k.forfeitUnreported(ctx, types.NewTaskKey(penalty.TaskId), penalty.Verifier, true)
		if err != nil {
			return err
		}
		if err := k.forfeitReward(ctx, day, penalty.Verifier, true); err != nil && !waiting {
			return err
		}
		return nil
	})
	return nil
}

// rebuildRevocations queues every COMMERCIAL task at genesis. The queue is not
// exported; a task with nothing to revoke leaves it in the first pass.
func (k Keeper) rebuildRevocations(ctx context.Context, bases []types.TaskDispatchBasisState) error {
	height := uint64(max(sdkContextFrom(ctx).BlockHeight(), 0))
	for _, basis := range bases {
		if basis.Kind != types.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_COMMERCIAL {
			continue
		}
		if err := k.queueRevocation(ctx, types.NewTaskKey(basis.TaskId), height); err != nil {
			return err
		}
	}
	return nil
}
