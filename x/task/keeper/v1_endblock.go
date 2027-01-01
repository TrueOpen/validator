package keeper

import (
	"context"

	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/task/types"
)

// v1Step runs one V1 block step on its own. A step that fails writes nothing
// and is counted and reported; it never fails the block. Every step is
// deterministic, so a failure is the same on every node.
func (k Keeper) v1Step(ctx context.Context, name string, step func(context.Context) error) {
	height := uint64(sdk.UnwrapSDKContext(ctx).BlockHeight())
	if err := k.runSweepStep(ctx, "v1_"+name, height, step); err != nil {
		sdk.UnwrapSDKContext(ctx).Logger().Error("V1 block step failure could not be counted", "step", name, "error", err.Error())
	}
}

// v1EndBlock is the V1 part of EndBlock. It does nothing, and writes nothing,
// on a chain whose outage clock does not exist, which is every chain that has
// not run a V1 task. Per block it performs at most:
//
//	quarantine items        V1QuarantineItemsPerBlock (64; sent back, or closed with one settlement)
//	refund retries          V1QuarantineItemsPerBlock (each settles one closed task)
//	slow receipt expiries   V1DueItemsPerBlock
//	beacon reads            1, offered to at most max_vrf_wait_blocks + 2 anchor heights
//	draws                   max_draws_per_block (each settles or hands over one task)
//	billing hold expiries   V1DueItemsPerBlock
//	audit pool top-up       1
//	arrears payouts         max_arrears_payouts_per_block
//	revoked order flows     revocationsPerBlock
//	pruned tree nodes       max_fenwick_prune_nodes_per_block
//	review cases, freezes   V1DueItemsPerBlock each
//	orders sorted, decisions of a review carried out   freeze_sweep_orders_per_block, a quarter of it per Worker
//	either tried again      sortRetriesPerBlock each
//	refunds owed            refundsOwedPerBlock
//	Workers paid            batch_settlement_max_workers_per_block batches, or 8 single orders each
func (k Keeper) v1EndBlock(ctx context.Context) error {
	found := false
	k.v1Step(ctx, "clock", func(c context.Context) (err error) {
		_, found, err = k.v1Clock(c)
		return err
	})
	height, err := currentBlockHeight(ctx)
	if err != nil {
		return err
	}
	params, err := k.Params.Get(ctx)
	if !found {
		// A Worker can be frozen before the first order is recorded.
		if err == nil {
			k.freezeEndBlock(ctx, height, params)
		}
		return nil
	}
	if err != nil {
		return err
	}
	draws := params.Verification.MaxDrawsPerBlock
	if draws == 0 {
		draws = types.RecommendedMaxDrawsPerBlock
	}
	arrears := params.Cleanup.MaxArrearsPayoutsPerBlock
	if arrears == 0 {
		arrears = types.RecommendedMaxArrearsPayoutsPerBlock
	}
	prune := params.Cleanup.MaxFenwickPruneNodesPerBlock
	if prune == 0 {
		prune = types.RecommendedMaxFenwickPruneNodesPerBlock
	}
	k.v1Step(ctx, "auto_outage", func(c context.Context) error { return k.v1AutoOutageCheck(c, height, params) })
	k.v1Step(ctx, "quarantine", func(c context.Context) error {
		return k.v1ProcessQuarantine(c, height, types.V1QuarantineItemsPerBlock)
	})
	k.v1Step(ctx, "refund_retries", func(c context.Context) error {
		return k.v1RetryRefunds(c, height, types.V1QuarantineItemsPerBlock)
	})
	k.v1Step(ctx, "slow_receipts", func(c context.Context) error { return k.v1ExpireSlowReceipts(c, height, types.V1DueItemsPerBlock) })
	k.v1Step(ctx, "collect_beacons", func(c context.Context) error { return k.v1CollectBeacons(c, height, params) })
	k.v1Step(ctx, "draws", func(c context.Context) error { return k.v1ProcessDraws(c, height, draws) })
	k.v1Step(ctx, "billing_holds", func(c context.Context) error { return k.v1ExpireBillingHolds(c, height, types.V1DueItemsPerBlock) })
	k.v1Step(ctx, "pool_top_up", func(c context.Context) error { return k.v1PoolTopUp(c, height, params) })
	k.v1Step(ctx, "arrears", func(c context.Context) error { return k.v1PoolPayArrears(c, height, arrears) })
	k.v1Step(ctx, "revocations", func(c context.Context) error { return k.processRevocations(c, height) })
	k.v1Step(ctx, "unreported_orders", func(c context.Context) error { return k.processUnreported(c, height) })
	k.v1Step(ctx, "prune", func(c context.Context) error {
		return k.v1PruneWorkerPeriods(c, height, prune, params.Verification.BatchSettlementPeriodBlocks)
	})
	k.v1C2EndBlock(ctx, height, params)
	k.v1C3EndBlock(ctx, height)
	k.v1RecheckEndBlock(ctx, height, params)
	// Last: what this block concluded holds the pay of this block.
	k.freezeEndBlock(ctx, height, params)
	return nil
}

func (k Keeper) freezeEndBlock(ctx context.Context, height uint64, params types.TaskParamsV1) {
	if !params.Verification.FreezeOn() {
		return
	}
	// Before the time limits of the cases: a penalty takes them over.
	k.v1Step(ctx, "penalty_waits", func(c context.Context) error { return k.endPenaltyWaits(c, params, height, types.V1C2DueItemsPerBlock) })
	k.v1Step(ctx, "c2_pending_effects", func(c context.Context) error {
		return k.v1ProcessPendingEffects(c, height, types.V1MaxPendingEffectsPerBlock)
	})
	k.v1Step(ctx, "review_wake", func(c context.Context) error { return k.wakeReviews(c, height, types.V1DueItemsPerBlock) })
	k.v1Step(ctx, "freeze_wake", func(c context.Context) error { return k.wakeFreezes(c, height, types.V1DueItemsPerBlock) })
	k.v1Step(ctx, "freeze_retries", func(c context.Context) error { return k.retrySorting(c, height, sortRetriesPerBlock) })
	k.v1Step(ctx, "review_retries", func(c context.Context) error { return k.retryReviewed(c, height, sortRetriesPerBlock) })
	k.v1Step(ctx, "freeze_sweep", func(c context.Context) error {
		return k.sweepFrozenOrders(c, height, int(params.Verification.FreezeSweepOrdersPerBlock))
	})
	k.v1Step(ctx, "refunds_owed", func(c context.Context) error { return k.payRefundsOwed(c, height) })
	k.v1Step(ctx, "worker_pay", func(c context.Context) error {
		return k.processWorkerPay(c, height, workerBatchPaymentsPerBlock(params))
	})
}
