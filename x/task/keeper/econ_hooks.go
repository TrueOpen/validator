package keeper

import (
	"context"
	"encoding/hex"
	"fmt"

	errorsmod "cosmossdk.io/errors"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/internal/blockstep"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// EconHooks are the other economic modules as fee rule 5 sees them. All of them are
// required: see CheckEconHooks.
type EconHooks struct {
	Quota   types.ChannelQuotaKeeper
	Ledger  types.OrderLedgerKeeper
	Policy  types.EmissionPolicyKeeper
	Gateway types.GatewayStakeKeeper
	Review  types.ReviewAuthorityKeeper
	// KeepsV1On reports whether governance may not switch the V1 protocol off on a chain.
	KeepsV1On func(chainID string) bool
}

type econHookSlot struct{ hooks EconHooks }

// SetEconHooks binds the hooks on every Keeper copy that shares the slot. The
// app calls it once, after injection and before the first block, and then
// CheckEconHooks.
func (k Keeper) SetEconHooks(hooks EconHooks) {
	if k.econHookSlot == nil {
		panic("task keeper econHookSlot is nil")
	}
	k.econHookSlot.hooks = hooks
}

func (k Keeper) econHooks() EconHooks {
	if k.econHookSlot == nil {
		return EconHooks{}
	}
	return k.econHookSlot.hooks
}

func (h EconHooks) requireWired() error {
	for _, hook := range []struct {
		name    string
		missing bool
	}{{"Quota", h.Quota == nil}, {"Ledger", h.Ledger == nil}, {"Policy", h.Policy == nil}, {"Gateway", h.Gateway == nil}, {"Review", h.Review == nil}, {"KeepsV1On", h.KeepsV1On == nil}} {
		if hook.missing {
			return errorsmod.Wrapf(types.ErrFeeRule5Unavailable, "the economic hook %s is not bound", hook.name)
		}
	}
	return nil
}

// CheckEconHooks fails unless every economic hook is bound. An app that can run fee
// rule 5 calls it while it starts and does not start on an error.
func (k Keeper) CheckEconHooks() error { return k.econHooks().requireWired() }

// CheckGovernanceHooks fails unless the hooks are bound that limit what governance may
// change. Every app needs them, also one that never runs fee rule 5.
func (k Keeper) CheckGovernanceHooks() error {
	if hooks := k.econHooks(); hooks.Review == nil || hooks.KeepsV1On == nil {
		return fmt.Errorf("task: SetEconHooks was not called with Review and KeepsV1On")
	}
	return nil
}

// checkReviewAuthority refuses a new holder of a review power that the chain does not
// allow. An update that leaves the holders alone is not held up by it. Nobody holds the
// settlement reviews under freeze_rule 0.
func (k Keeper) checkReviewAuthority(ctx context.Context, current, next types.TaskParamsV1) error {
	penalties := next.Verification.CheatReviewAuthority != current.Verification.CheatReviewAuthority
	settlements := next.Verification.SettlementReviewAuthority != current.Verification.SettlementReviewAuthority
	if !penalties && !settlements {
		return nil
	}
	review := k.econHooks().Review
	if review == nil {
		return k.CheckGovernanceHooks()
	}
	if penalties {
		if err := review.CheckReviewAuthority(ctx, next.Verification.CheatReviewAuthority); err != nil {
			return errorsmod.Wrapf(types.ErrInvariantBroken, "verification.cheat_review_authority: %s", err)
		}
	}
	if settlements {
		if err := review.CheckSettlementReviewAuthority(ctx, next.Verification.SettlementReviewAuthority); err != nil {
			return errorsmod.Wrapf(types.ErrInvariantBroken, "verification.settlement_review_authority: %s", err)
		}
	}
	return nil
}

// requireEconHooksInForce stops the first block of a binary that lacks a hook on a
// chain that is on fee rule 5, in case the app did not call CheckEconHooks. The
// parameters are read only when a hook is missing.
func (k Keeper) requireEconHooksInForce(ctx context.Context) error {
	missing := k.CheckEconHooks()
	if missing == nil {
		return nil
	}
	params, err := k.Params.Get(ctx)
	if errIsNotFound(err) || err == nil && params.Fee.FeeRuleVersion != types.TaskFeeRuleVersionV5 {
		return nil
	}
	if err != nil {
		return err
	}
	return missing
}

// runEconHook runs one call into another economic module in a cache of its own.
// An error, or a panic that every node meets alike, discards what the call wrote,
// is logged and leaves an event; it is returned so the caller can go on without
// the result. It must never fail a task.
//
// Every other panic is passed on; blockstep.Run tells them apart. A failed read of
// the store is a fault of this node alone, and going on without the hook would
// make its state differ from the others'. Running out of gas is not a failure of
// the hook either: the submitter of a transaction picks the gas limit and could
// otherwise choose which hooks run.
func (k Keeper) runEconHook(ctx context.Context, name string, taskID []byte, fn func(context.Context) error) error {
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	failure := types.AttributeValueEconHookPanicked
	err := blockstep.Run(ctx, func(ctx context.Context) error {
		err := fn(ctx)
		failure = types.AttributeValueEconHookError
		return err
	})
	if err == nil {
		return nil
	}
	sdkCtx.Logger().Error("economic hook failed; the task goes on without it",
		"hook", name, "task_id", hex.EncodeToString(taskID), "error", err.Error())
	sdkCtx.EventManager().EmitEvent(sdk.NewEvent(types.EventTypeEconHookFailed,
		sdk.NewAttribute(types.AttributeKeyEconHook, name),
		sdk.NewAttribute(types.AttributeKeyEconHookTask, hex.EncodeToString(taskID)),
		sdk.NewAttribute(types.AttributeKeyEconHookFailure, failure)))
	return err
}

const secondsPerDay = uint64(86_400)

// econDay is the UTC day number of the block.
func econDay(ctx context.Context) uint64 {
	return blockSeconds(ctx) / secondsPerDay
}

// blockSeconds is the time of the block in Unix seconds.
func blockSeconds(ctx context.Context) uint64 {
	return uint64(max(sdk.UnwrapSDKContext(ctx).BlockTime().Unix(), 0))
}

// econPayer is the account an order's money comes from: the account that funded
// the session, or the session owner when there is none. An isolated session has
// a one-time owner, so judging by the owner would let any account escape the
// subsidy payer register.
func econPayer(stream types.StreamState, owner string) string {
	if funder := stream.GetFunder(); funder != nil && funder.Kind == types.SessionFunderKindV1_SESSION_FUNDER_KIND_V1_ACCOUNT && funder.AccountAddress != "" {
		return funder.AccountAddress
	}
	return owner
}

// feeRule5Rates reads the rates a new order freezes.
func (k Keeper) feeRule5Rates(ctx context.Context, fee types.TaskFeeParamsV1, verifyShareBps uint32) (types.FeeRuleV5Rates, error) {
	hooks := k.econHooks()
	if err := hooks.requireWired(); err != nil {
		return types.FeeRuleV5Rates{}, err
	}
	inQuota, overQuota, err := hooks.Quota.ChannelFeeRates(ctx)
	if err != nil {
		return types.FeeRuleV5Rates{}, errorsmod.Wrap(types.ErrFeeRule5Unavailable, err.Error())
	}
	rates := types.FeeRuleV5Rates{
		InQuotaBps: inQuota, OverQuotaBps: overQuota,
		GatewayBps: fee.GatewayFeeBps, ValidatorBps: fee.ValidatorFeeBps, VerifyShareBps: verifyShareBps,
	}
	if err := rates.Validate(); err != nil {
		return types.FeeRuleV5Rates{}, errorsmod.Wrap(types.ErrFeeRule5Rates, err.Error())
	}
	return rates, nil
}

// checkFeeRule5Params checks a fee rule 5 body against the total rates of
// x/stakebook, and its dispatch challenge windows, before it is put in force.
func (k Keeper) checkFeeRule5Params(ctx context.Context, params types.TaskParamsV1) error {
	fee := params.Fee
	if fee.FeeRuleVersion != types.TaskFeeRuleVersionV5 {
		return nil
	}
	rates, err := k.feeRule5Rates(ctx, fee, 0)
	if err != nil {
		return err
	}
	if err := types.ValidateFeeRule5NodeRates(rates.GatewayBps, rates.ValidatorBps, rates.InQuotaBps, rates.OverQuotaBps); err != nil {
		return errorsmod.Wrap(types.ErrFeeRule5Rates, err.Error())
	}
	if err := types.ValidateFeeRule5Windows(params.Dispatch); err != nil {
		return errorsmod.Wrap(types.ErrFeeRule5Unavailable, err.Error())
	}
	return nil
}

// feeRule5OrderCosts prices an order under fee rule 5. It writes nothing: the
// admission preview calls it too.
//
// Only a V1 protocol task is taken. There the audit pool pays every Verifier; the
// older verification rounds pay them out of the task even when the user is
// refunded, which fee rule 5 has no money for.
func (k Keeper) feeRule5OrderCosts(ctx context.Context, order types.TaskOrderV3, params types.TaskParamsV1, verifyRatioBps uint32) (types.TaskOrderCostsV1, types.FeeRuleV5Rates, error) {
	if !v1TaskEnabled(params) {
		return types.TaskOrderCostsV1{}, types.FeeRuleV5Rates{}, errorsmod.Wrap(types.ErrFeeRule5Unavailable, "fee rule 5 needs the V1 protocol")
	}
	rates, err := k.feeRule5Rates(ctx, params.Fee, verifyRatioBps)
	if err != nil {
		return types.TaskOrderCostsV1{}, rates, err
	}
	costs, err := types.TaskOrderCostsFeeRule5(order, rates)
	if err != nil {
		return costs, rates, rejectDispatch(types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_ORDER_AMOUNT_INVALID, err)
	}
	return costs, rates, nil
}

// requireGatewayStake refuses the records of a gateway whose stake does not allow
// it to dispatch. A failing check lets the records through: the Worker of an
// order has accepted it already.
func (k Keeper) requireGatewayStake(ctx context.Context, params types.TaskParamsV1, gateway string) error {
	if params.Fee.FeeRuleVersion != types.TaskFeeRuleVersionV5 {
		return nil
	}
	hook := k.econHooks().Gateway
	if hook == nil {
		return k.CheckEconHooks()
	}
	allowed := true
	err := k.runEconHook(ctx, "gateway_may_dispatch", nil, func(ctx context.Context) error {
		raw, _, err := k.canonicalAddress("gateway", gateway)
		if err != nil {
			return err
		}
		allowed, err = hook.GatewayMayDispatch(ctx, raw)
		return err
	})
	if err == nil && !allowed {
		return errorsmod.Wrap(types.ErrFeeRule5Unavailable, "the gateway's stake does not allow it to dispatch")
	}
	return nil
}

// admitFeeRule5Task writes the fee rule 5 part of an admitted task: the quota
// held for it and how its Worker was chosen. The caller stores the budget.
func (k Keeper) admitFeeRule5Task(ctx context.Context, admission *dispatchOrderAdmission, state types.DispatchRecordState) error {
	k.reserveChannelQuota(ctx, admission)
	_ = k.runEconHook(ctx, "check_draw", admission.taskID[:], func(ctx context.Context) (err error) {
		admission.followsDraw, err = k.attemptsFollowDraw(ctx, *admission, state)
		return err
	})
	basis, err := k.deriveDispatchBasis(ctx, *admission, state)
	if err != nil {
		return err
	}
	if err := k.runEconHook(ctx, "renewal_admitted", admission.taskID[:], func(ctx context.Context) error {
		over, err := k.admitRenewal(ctx, *admission, state, basis)
		basis.RenewalOverLimit = over && basis.Kind == types.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_RENEWAL
		return err
	}); err != nil {
		basis.RenewalOverLimit = false
	}
	return k.setDispatchBasis(ctx, basis)
}

// reserveChannelQuota holds channel quota for the largest compute amount of the
// order. A failure charges the order the over-quota rate, which its max_fee
// always covers, instead of losing work the Worker has accepted.
func (k Keeper) reserveChannelQuota(ctx context.Context, admission *dispatchOrderAdmission) {
	budget := &admission.budget
	budget.QuotaDay = econDay(ctx)
	budget.ChannelAddress, budget.QuotaReserved = "", shared.NewAmount(0)
	var channel string
	var reserved uint64
	if err := k.runEconHook(ctx, "reserve_quota", admission.taskID[:], func(ctx context.Context) error {
		payer, _, err := k.canonicalAddress("payer", econPayer(admission.stream, admission.core.UserAddress))
		if err != nil {
			return err
		}
		amount, err := shared.ParseAmount(admission.core.OrderValue)
		if err != nil {
			return err
		}
		if channel, reserved, err = k.econHooks().Quota.ReserveQuota(ctx, payer, budget.QuotaDay, amount); err != nil {
			return err
		}
		if reserved > amount || (channel == "" && reserved != 0) {
			return fmt.Errorf("reserved %d of %d for channel %q", reserved, amount, channel)
		}
		if channel != "" {
			if _, canonical, err := k.canonicalAddress("channel_address", channel); err != nil || canonical != channel {
				return fmt.Errorf("channel %q is not a canonical address", channel)
			}
		}
		return nil
	}); err != nil {
		return
	}
	budget.ChannelAddress, budget.QuotaReserved = channel, shared.NewAmount(reserved)
}

// closeChannelQuota books what a final task used of its reservation. The unused
// part returns to the channel only on the day it was reserved; a later day has a
// quota of its own.
func (k Keeper) closeChannelQuota(ctx context.Context, core types.TaskCoreState, budget types.TaskBudgetState, used uint64) {
	_ = k.runEconHook(ctx, "settle_quota", budget.TaskId, func(ctx context.Context) error {
		reserved, err := shared.ParseAmount(budget.QuotaReserved)
		if err != nil || budget.ChannelAddress == "" || reserved == 0 {
			return err
		}
		quota := k.econHooks().Quota
		if quota == nil {
			return types.ErrFeeRule5Unavailable
		}
		if used != 0 {
			stream, err := k.ReadStream(ctx, core.SessionId)
			if err != nil {
				return err
			}
			return quota.SettleOrderQuota(ctx, econPayer(stream, core.UserAddress), core.TaskId, budget.ChannelAddress, budget.QuotaDay, reserved, used)
		}
		if econDay(ctx) != budget.QuotaDay {
			return nil
		}
		return quota.ReleaseQuota(ctx, budget.ChannelAddress, budget.QuotaDay, reserved)
	})
}

// payValidatorCash moves the validators' part of a task's fee to their cash pool
// and has x/emission book it. The transfer is a payment like any other. If only
// the booking fails the task still settles; the amount stays in UnbookedCash and
// is booked with the next task's.
func (k Keeper) payValidatorCash(ctx context.Context, taskID []byte, amount uint64) error {
	if amount == 0 {
		return nil
	}
	if err := k.sendFromTaskEscrow(ctx, types.ValidatorCashPoolModuleName, amount); err != nil {
		return err
	}
	earlier, err := k.Econ.UnbookedCash.Get(ctx)
	if err != nil && !errIsNotFound(err) {
		return err
	}
	due, overflow := checkedAddUint64(earlier, amount)
	if overflow {
		return errorsmod.Wrap(types.ErrInvariantBroken, "unbooked validator cash overflows")
	}
	if err := k.runEconHook(ctx, "credit_validator_cash", taskID, func(ctx context.Context) error {
		ledger := k.econHooks().Ledger
		if ledger == nil {
			return types.ErrFeeRule5Unavailable
		}
		return ledger.CreditValidatorCash(ctx, due)
	}); err != nil {
		return k.Econ.UnbookedCash.Set(ctx, due)
	}
	if earlier == 0 {
		return nil
	}
	return k.Econ.UnbookedCash.Remove(ctx)
}
