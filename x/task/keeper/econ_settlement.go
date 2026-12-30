package keeper

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	errorsmod "cosmossdk.io/errors"
	sdk "github.com/cosmos/cosmos-sdk/types"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// buildFeeRule5Plan is BuildSettlementPlan for a fee rule 5 task. With G the
// price of the settled units, or zero when the Worker is not paid:
//
//	user pays  = G + protocol fee(G, quota reserved at admission) + gas
//	G          = Worker net + Verifier payouts + verification pool
//	refund     = reservation - user pays
//
// When nobody could verify the order, its verify share is waived: it goes to the
// refund instead of the pool. The protocol fee is still that of G. Whether a waived
// or returned share takes its part of the protocol fee along is not decided; it does
// not matter while the fee rates are zero.
func (k Keeper) buildFeeRule5Plan(
	ctx context.Context,
	inputs settlementInputs,
	facts types.SettlementFactsV1,
	settlementID []byte,
	reimbursements []types.TaskGasReimbursementV1,
	workerGross, reserved uint64,
) (types.SettlementPlanV1, types.TaskSettlementBillV1, error) {
	fail := func(err error) (types.SettlementPlanV1, types.TaskSettlementBillV1, error) {
		return types.SettlementPlanV1{}, types.TaskSettlementBillV1{}, err
	}
	compute := uint64(0)
	if facts.Verdict == types.TaskVerdict_TASK_VERDICT_PASS && !inputs.isDisqualified(inputs.Assignment.WinnerWorker) {
		compute = workerGross
	}
	quota, err := shared.ParseAmount(inputs.Budget.QuotaReserved)
	if err != nil {
		return fail(fmt.Errorf("quota_reserved: %w", err))
	}
	split, err := types.FeeRuleV5Split(compute, quota, types.BudgetFeeRule5Rates(inputs.Budget))
	if err != nil {
		return fail(err)
	}
	feeMax, err := shared.ParseAmount(inputs.Budget.ProtocolFeeMax)
	if err != nil {
		return fail(fmt.Errorf("protocol_fee_max: %w", err))
	}
	if split.TotalFee > feeMax {
		return fail(fmt.Errorf("protocol fee exceeds its admission maximum"))
	}
	payouts, slot, err := feeRule5Payouts(inputs, split.Verify)
	if err != nil {
		return fail(err)
	}
	paidVerifiers, gas := uint64(0), uint64(0)
	for _, payout := range payouts {
		gross, err := shared.ParseAmount(payout.Gross)
		if err != nil {
			return fail(err)
		}
		if paidVerifiers += gross; paidVerifiers > split.Verify {
			return fail(fmt.Errorf("verifier payouts exceed the verify share"))
		}
	}
	for i, item := range reimbursements {
		amount, err := shared.ParseAmount(item.ReimbursedAmount)
		if err != nil {
			return fail(fmt.Errorf("gas reimbursement %d: %w", i, err))
		}
		var ok bool
		if gas, ok = checkedAddU64(gas, amount); !ok {
			return fail(fmt.Errorf("gas reimbursement total overflows"))
		}
	}
	waived := uint64(0)
	if inputs.V1Draw && inputs.WaiveVerifyShare {
		waived = split.Verify - paidVerifiers
	}
	spent, ok := checkedAddU64(split.UserPays-waived, gas)
	if !ok || spent > reserved {
		return fail(fmt.Errorf("settlement spend exceeds the reserved escrow"))
	}
	plan, bill, err := settlementPlanBase(ctx, inputs, facts, settlementID, reimbursements)
	if err != nil {
		return fail(err)
	}
	plan.WorkerGross, plan.WorkerNet = shared.NewAmount(split.Inference), shared.NewAmount(split.Inference)
	plan.VerifierSlotGross, plan.VerifierPayouts = shared.NewAmount(slot), payouts
	plan.RefundAmount = shared.NewAmount(reserved - spent)
	setPlanFeeRule5(&plan, inputs.Budget, split)
	if plan.GatewayFeeToSecurityFund, err = k.gatewayShareToSecurityFund(ctx, inputs.Core.TaskId); err != nil {
		return fail(err)
	}
	plan.VerifyPoolAmount = shared.NewAmount(split.Verify - paidVerifiers - waived)
	plan.WaivedVerifyShare = shared.NewAmount(waived)
	if reserved == mustAmount(inputs.Budget.OriginalReservedAmount) {
		if err := types.CheckFeeRule5Plan(plan); err != nil {
			return fail(err)
		}
	}
	return plan, bill, nil
}

func mustAmount(amount shared.Amount) uint64 {
	value, err := shared.ParseAmount(amount)
	if err != nil {
		return 0
	}
	return value
}

// feeRule5Payouts lists what the task itself pays its Verifiers, always within
// the verify share. A V1 task pays none: its Verifiers are paid by the pool.
func feeRule5Payouts(inputs settlementInputs, verify uint64) ([]types.VerifierPayoutV1, uint64, error) {
	payouts := make([]types.VerifierPayoutV1, 0, len(inputs.Round1Cluster))
	if inputs.V1Draw {
		return payouts, 0, nil
	}
	if rounds := anchorPanelPaidRounds(inputs.Anchor); inputs.AnchorOnly && len(rounds) > 0 {
		payouts, slot, _, _, _, err := appendAnchorPanelPayouts(payouts, rounds, anchorOverturnedSet(inputs.Anchor), verify, 0, 0, 0, 0, verify)
		return payouts, slot, err
	}
	selected := uint64(inputs.EffectiveResultSelectedCount())
	if len(inputs.Round1Cluster) == 0 || selected == 0 {
		return payouts, 0, nil
	}
	slot := verify / selected
	for _, member := range inputs.Round1Cluster {
		if inputs.isDisqualified(member.VerifierOperatorAddress) {
			continue
		}
		payouts = append(payouts, types.VerifierPayoutV1{
			OperatorAddress: member.VerifierOperatorAddress, SelectedVerifierIndex: member.SelectedVerifierIndex,
			Gross: shared.NewAmount(slot), Maintenance: shared.NewAmount(0), Net: shared.NewAmount(slot),
		})
	}
	return payouts, slot, nil
}

// setPlanFeeRule5 writes the split and the admission snapshots into a plan.
func setPlanFeeRule5(plan *types.SettlementPlanV1, budget types.TaskBudgetState, split types.FeeRuleV5SplitV1) {
	plan.WorkerVerifyShareGross, plan.WorkerVerifyShareMaintenance = shared.NewAmount(0), shared.NewAmount(0)
	plan.UnpaidSeatTotal, plan.RoutingFee, plan.ModelRevenue = shared.NewAmount(0), shared.NewAmount(0), shared.NewAmount(0)
	plan.ComputeAmount, plan.InQuotaAmount = shared.NewAmount(split.Gross), shared.NewAmount(split.InQuota)
	plan.FeeInQuotaBps, plan.FeeOverQuotaBps = budget.FeeInQuotaBpsSnapshot, budget.FeeOverQuotaBpsSnapshot
	plan.ProtocolFee = shared.NewAmount(split.TotalFee)
	plan.GatewayFeeBps, plan.GatewayFeePayee, plan.GatewayFee = budget.GatewayFeeBpsSnapshot, budget.RoutingFeePayee, shared.NewAmount(split.Gateway)
	plan.ValidatorFeeBps, plan.ValidatorFee = budget.ValidatorFeeBpsSnapshot, shared.NewAmount(split.Validator)
	plan.TreasuryFee, plan.VerifyShareBps = shared.NewAmount(split.Treasury), budget.VerifyRatioBpsSnapshot
	plan.VerifyPoolAmount, plan.ChannelAddress = shared.NewAmount(split.Verify), budget.ChannelAddress
	plan.WaivedVerifyShare = shared.NewAmount(0)
}

// gatewayShareToSecurityFund reports whether the Worker did what the Task Builders
// of the task left undone, under a rule that then sends their share to the
// security fund.
func (k Keeper) gatewayShareToSecurityFund(ctx context.Context, taskID []byte) (bool, error) {
	meta, err := k.V1.AuditMeta.Get(ctx, types.NewTaskKey(taskID))
	if errIsNotFound(err) {
		return false, nil
	}
	return meta.GatewayShareRule == types.UnsubmittedGatewayShareSecurityFund, err
}

// payGatewayShareToSecurityFund moves the gateway fee of such a plan and books it.
func (k Keeper) payGatewayShareToSecurityFund(ctx context.Context, plan types.SettlementPlanV1) error {
	amount, err := shared.ParseAmount(plan.GatewayFee)
	if err != nil || amount == 0 || !plan.GatewayFeeToSecurityFund {
		return err
	}
	hub, ok := k.v1C2Hub()
	if !ok {
		return errorsmod.Wrap(types.ErrInvariantBroken, "the Hub keeper does not support the security fund")
	}
	if err := k.sendFromTaskEscrow(ctx, hubtypes.SecurityFundModuleName, amount); err != nil {
		return err
	}
	return hub.CreditSecurityFund(ctx, amount)
}

// payFeeRule5Pools moves the parts of a plan that no account can claim: the
// treasury's and the validators' parts of the protocol fee, what goes to the
// verification pool and a gateway fee that goes to the security fund.
func (k Keeper) payFeeRule5Pools(ctx context.Context, plan types.SettlementPlanV1) error {
	if err := k.payGatewayShareToSecurityFund(ctx, plan); err != nil {
		return err
	}
	treasury, err := shared.ParseAmount(plan.TreasuryFee)
	if err != nil {
		return err
	}
	validators, err := shared.ParseAmount(plan.ValidatorFee)
	if err != nil {
		return err
	}
	pool, err := shared.ParseAmount(plan.VerifyPoolAmount)
	if err != nil {
		return err
	}
	if treasury != 0 {
		height, err := currentBlockHeight(ctx)
		if err != nil {
			return err
		}
		if err := k.hubKeeper.CreditTaskMaintenance(ctx, plan.SettlementId, plan.TreasuryFee, height); err != nil {
			return errorsmod.Wrap(types.ErrInvariantBroken, err.Error())
		}
		if err := k.sendFromTaskEscrow(ctx, hubtypes.TreasuryModuleName, treasury); err != nil {
			return err
		}
	}
	if pool != 0 {
		balance, err := k.v1PoolDepositFromEscrow(ctx, pool)
		if err != nil {
			return err
		}
		if err := emitTypedEvent(ctx, &types.EventAuditPoolFunded{
			TaskId: append([]byte(nil), plan.TaskId...), VerifyShare: plan.VerifyPoolAmount,
			NetworkFeeShare: shared.NewAmount(0), PoolBalance: shared.NewAmount(balance),
		}); err != nil {
			return err
		}
	}
	return k.payValidatorCash(ctx, plan.TaskId, validators)
}

// reportOrderFinal tells the day ledger about a final task and returns what the
// settlement row records: the amount that counts for emission, why the rest does
// not, and the day it was reported on (zero when the ledger was not told). If any lookup
// or the ledger itself fails, the row records no emission, the reason stays unset, the
// event of runEconHook says why, and EndBlock tries again; see econ_unreported.go.
// Payment is not affected.
func (k Keeper) reportOrderFinal(ctx context.Context, core types.TaskCoreState, budget types.TaskBudgetState, worker string, units, compute uint64, fees []V1VerifierFee) (shared.Amount, types.EmissionExclusionReasonV1, uint64) {
	var counted, day uint64
	var reason types.EmissionExclusionReasonV1
	noBasis := false
	err := k.runEconHook(ctx, "order_final", core.TaskId, func(ctx context.Context) (err error) {
		gatewayUnpaid, err := k.gatewayShareToSecurityFund(ctx, core.TaskId)
		if err != nil {
			return err
		}
		counted, reason, day, err = k.writeFlow(ctx, core, budget, worker, units, compute, fees, gatewayUnpaid)
		noBasis = errors.Is(err, errNoDispatchBasis)
		return err
	})
	if err != nil {
		if !noBasis {
			k.queueUnreported(ctx, core.TaskId, units, compute, fees)
		}
		return shared.NewAmount(0), types.EmissionExclusionReasonV1_EMISSION_EXCLUSION_REASON_V1_UNSPECIFIED, 0
	}
	return shared.NewAmount(counted), reason, day
}

// errNoDispatchBasis is for a task that no attempt can report: nothing tells how it got
// its Worker.
var errNoDispatchBasis = errors.New("the task has no dispatch basis")

// writeFlow applies the emission rules to an order and writes it to the day ledger.
func (k Keeper) writeFlow(ctx context.Context, core types.TaskCoreState, budget types.TaskBudgetState, worker string, units, compute uint64, fees []V1VerifierFee, gatewayUnpaid bool) (counted uint64, reason types.EmissionExclusionReasonV1, day uint64, err error) {
	basis, err := k.Econ.DispatchBasis.Get(ctx, types.NewTaskKey(core.TaskId))
	if errIsNotFound(err) {
		return 0, 0, 0, errNoDispatchBasis
	}
	if err != nil {
		return 0, 0, 0, err
	}
	hooks := k.econHooks()
	if err := hooks.requireWired(); err != nil {
		return 0, 0, 0, err
	}
	stream, err := k.ReadStream(ctx, core.SessionId)
	if err != nil {
		return 0, 0, 0, err
	}
	flow, err := k.orderFlow(core, budget, econPayer(stream, core.UserAddress), worker, econDay(ctx), basis.Kind)
	if err != nil {
		return 0, 0, 0, err
	}
	if counted, reason, err = k.emissionAmount(ctx, hooks, flow, basis, budget, units, compute); err != nil {
		return 0, 0, 0, err
	}
	flow.GatewayUnpaid = gatewayUnpaid
	if err := setFlowAmount(&flow, budget, counted); err != nil {
		return 0, 0, 0, err
	}
	if earns, err := k.checkerFeesEarn(ctx, basis, compute, counted); err != nil {
		return 0, 0, 0, err
	} else if !earns {
		fees = nil
	}
	for _, fee := range fees {
		if fee.Gross == 0 {
			continue
		}
		checker, _, err := k.canonicalAddress("checker", fee.Verifier)
		if err != nil {
			return 0, 0, 0, err
		}
		flow.CheckerFees = append(flow.CheckerFees, types.OrderCheckerFee{Checker: checker, Amount: fee.Gross})
	}
	if compute == 0 && len(flow.CheckerFees) == 0 {
		return counted, reason, 0, nil
	}
	return counted, reason, flow.Day, hooks.Ledger.OnOrderFinal(ctx, flow)
}

// checkerFeesEarn reports whether the check fees of an order count for emission. They
// do when the order itself does. One that was not paid has no amount to tell by: then
// what is known about its dispatch decides. The ledger
// leaves out commercial and subsidised orders and models off the whitelist.
func (k Keeper) checkerFeesEarn(ctx context.Context, basis types.TaskDispatchBasisState, compute, counted uint64) (bool, error) {
	if compute != 0 {
		return counted != 0, nil
	}
	overturned, err := k.anchorOverturned(ctx, basis)
	return !overturned && !basis.RenewalOverLimit, err
}

// orderFlow fills in whose order a flow is, without the amounts.
func (k Keeper) orderFlow(core types.TaskCoreState, budget types.TaskBudgetState, payer, worker string, day uint64, basis types.DispatchBasisKindV1) (types.OrderFlow, error) {
	flow := types.OrderFlow{TaskID: core.TaskId, Day: day, RecordDay: budget.QuotaDay, ModelID: core.ModelId, ProfileVersion: core.ProfileVersion, Basis: basis}
	for _, party := range []struct {
		name    string
		address string
		out     *sdk.AccAddress
	}{
		{"payer", payer, &flow.Payer}, {"gateway", budget.RoutingFeePayee, &flow.Gateway}, {"worker", worker, &flow.Worker},
	} {
		raw, _, err := k.canonicalAddress(party.name, party.address)
		if err != nil {
			return flow, err
		}
		*party.out = raw
	}
	return flow, nil
}

// setFlowAmount sets the compute amount a flow counts for and the Worker's part.
func setFlowAmount(flow *types.OrderFlow, budget types.TaskBudgetState, counted uint64) error {
	verify, ok := mulDivFloorRound(counted, uint64(budget.VerifyRatioBpsSnapshot), uint64(types.BasisPointsMaximum))
	if !ok {
		return fmt.Errorf("verify share overflows")
	}
	flow.ComputeAmount, flow.InferenceFee = counted, counted-verify
	return nil
}

// emissionAmount applies the per-order emission rules.
func (k Keeper) emissionAmount(ctx context.Context, hooks EconHooks, flow types.OrderFlow, basis types.TaskDispatchBasisState, budget types.TaskBudgetState, units, compute uint64) (uint64, types.EmissionExclusionReasonV1, error) {
	// The renewal group is told about every final task, whatever excludes it.
	withinGroup, err := k.settleRenewal(ctx, basis, compute)
	if err != nil {
		return 0, 0, err
	}
	if compute == 0 {
		return 0, types.EmissionExclusionReasonV1_EMISSION_EXCLUSION_REASON_V1_NOT_PAID, nil
	}
	standardSpec, listed, err := hooks.Policy.WhitelistedSpec(ctx, flow.ModelID, flow.ProfileVersion)
	if err != nil {
		return 0, 0, err
	}
	if listed {
		assignment, err := k.TaskAssignment.Get(ctx, types.NewTaskKey(flow.TaskID))
		if err != nil {
			return 0, 0, err
		}
		listed = len(standardSpec) == types.Hash32Len && bytes.Equal(standardSpec, assignment.ProfileExecutionSnapshotHash)
	}
	if !listed {
		return 0, types.EmissionExclusionReasonV1_EMISSION_EXCLUSION_REASON_V1_NOT_WHITELISTED, nil
	}
	overturned, err := k.anchorOverturned(ctx, basis)
	if err != nil {
		return 0, 0, err
	}
	if overturned || basis.Kind == types.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_COMMERCIAL {
		return 0, types.EmissionExclusionReasonV1_EMISSION_EXCLUSION_REASON_V1_COMMERCIAL, nil
	}
	if basis.RenewalOverLimit || withinGroup == 0 {
		return 0, types.EmissionExclusionReasonV1_EMISSION_EXCLUSION_REASON_V1_RENEWAL_LIMIT, nil
	}
	subsidy, err := hooks.Policy.IsSubsidyPayer(ctx, flow.Payer)
	if err != nil {
		return 0, 0, err
	}
	if subsidy {
		return 0, types.EmissionExclusionReasonV1_EMISSION_EXCLUSION_REASON_V1_SUBSIDY_PAYER, nil
	}
	counted, reason := compute, types.EmissionExclusionReasonV1_EMISSION_EXCLUSION_REASON_V1_UNSPECIFIED
	if withinGroup < counted {
		counted, reason = withinGroup, types.EmissionExclusionReasonV1_EMISSION_EXCLUSION_REASON_V1_RENEWAL_LIMIT
	}
	if limiter, ok := hooks.Policy.(types.OrderEmissionLimiter); ok {
		price, err := shared.ParseAmount(budget.PriceBid)
		if err != nil {
			return 0, 0, err
		}
		limit, err := limiter.LimitOrderAmount(ctx, flow.Payer, flow.ModelID, flow.ProfileVersion, price, units, compute)
		if err != nil {
			return 0, 0, err
		}
		if limit < counted {
			counted, reason = limit, types.EmissionExclusionReasonV1_EMISSION_EXCLUSION_REASON_V1_ORDER_LIMIT
		}
	}
	return counted, reason, nil
}

// heldCheckerFees returns the check fees that were paid when the settlement of the task
// began to wait for a billing check: one for each Verifier that had revealed. The panel
// is there until the task settles. Whether the order earns emission is known only then,
// so its check fees are reported with it.
func (k Keeper) heldCheckerFees(ctx context.Context, taskKey types.TaskKey) ([]V1VerifierFee, error) {
	budget, err := k.TaskBudget.Get(ctx, taskKey)
	if err != nil || budget.FeeRuleVersion != types.TaskFeeRuleVersionV5 {
		return nil, err
	}
	panel, err := k.V1C3.Panel.Get(ctx, taskKey)
	if errIsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	slot, _, err := k.v1PanelFees(ctx, panel)
	if err != nil {
		return nil, err
	}
	votes, err := k.v1PanelVotes(ctx, panel.TaskId)
	if err != nil {
		return nil, err
	}
	var fees []V1VerifierFee
	for _, vote := range votes {
		if vote.Revealed {
			fees = append(fees, V1VerifierFee{Verifier: vote.Verifier, Gross: slot})
		}
	}
	return fees, nil
}
