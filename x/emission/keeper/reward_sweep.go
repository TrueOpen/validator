package keeper

import (
	"context"
	"errors"
	"fmt"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/internal/blockstep"
	"github.com/TrueOpen/node/x/emission/types"
	"github.com/TrueOpen/node/x/shared/modulekit"
	shared "github.com/TrueOpen/node/x/shared/types"
)

const (
	maturitySweep = types.RewardSweepKind_REWARD_SWEEP_KIND_MATURITY
	expirySweep   = types.RewardSweepKind_REWARD_SWEEP_KIND_EXPIRY

	stepMature = "mature rewards"
	stepExpire = "expire rewards"
)

// processRewards mints the days that are due and walks their reward rows. Both
// sweeps go day by day and share one limit of rows per block.
func (k Keeper) processRewards(ctx context.Context) error {
	if _, ok := ledgerDay(ctx); !ok {
		return nil
	}
	params, err := k.Params.Get(ctx)
	if err != nil {
		return err
	}
	budget := params.MaxRewardRowsPerBlock
	modulekit.RunSteps(ctx, []modulekit.Step{
		{Name: stepMature, Run: func(ctx context.Context) error { return k.matureRewards(ctx, &budget) }},
		{Name: "mature late days", Run: func(ctx context.Context) error { return k.matureLateDays(ctx, &budget) }},
		{Name: stepExpire, Run: func(ctx context.Context) error { return k.expireRewards(ctx, &budget) }},
	}, k.onFailedStep)
	return nil
}

func (k Keeper) sweepState(ctx context.Context, kind types.RewardSweepKind) (types.RewardSweepState, error) {
	state, err := k.RewardSweeps.Get(ctx, uint32(kind))
	if !errors.Is(err, collections.ErrNotFound) {
		return state, err
	}
	bucket, err := k.Bucket.Get(ctx)
	return types.RewardSweepState{Kind: kind, Day: bucket.GenesisDay}, err
}

// sweptPayees returns the next rows of the day the sweep is in.
func (k Keeper) sweptPayees(ctx context.Context, state types.RewardSweepState, limit uint32) (keys []collections.Triple[uint64, string, uint32], err error) {
	rows := new(collections.Range[collections.Triple[uint64, string, uint32]]).StartInclusive(collections.TriplePrefix[uint64, string, uint32](state.Day))
	if state.LastPayeeAddress != "" {
		rows = rows.StartExclusive(collections.Join3(state.Day, state.LastPayeeAddress, uint32(state.LastRole)))
	}
	err = k.DayPayees.Walk(ctx, rows, func(key collections.Triple[uint64, string, uint32]) (bool, error) {
		if key.K1() != state.Day || len(keys) == int(limit) {
			return true, nil
		}
		keys = append(keys, key)
		return false, nil
	})
	return keys, err
}

// spendRow charges a finished day like a row, so that days without rows are
// bounded too.
func spendRow(budget *uint32) {
	if *budget > 0 {
		*budget--
	}
}

func nextSweepDay(state types.RewardSweepState) types.RewardSweepState {
	return types.RewardSweepState{Kind: state.Kind, Day: state.Day + 1}
}

// matureRewards mints each day once its delay has passed and then touches every
// reward row of it, so that bootstrap funds are replaced without anybody
// claiming. A day that was set aside is left to matureLateDays.
func (k Keeper) matureRewards(ctx context.Context, budget *uint32) error {
	state, err := k.sweepState(ctx, maturitySweep)
	if err != nil {
		return err
	}
	for *budget > 0 {
		record, err := k.DayRecords.Get(ctx, state.Day)
		if errors.Is(err, collections.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		done := record.SetAside != nil
		if !done {
			before := state
			if done, err = k.matureDay(ctx, record, &state, budget); err != nil {
				return err
			}
			if !done {
				if state == before {
					return nil
				}
				return k.RewardSweeps.Set(ctx, uint32(maturitySweep), state)
			}
		}
		state = nextSweepDay(state)
		if err := k.RewardSweeps.Set(ctx, uint32(maturitySweep), state); err != nil {
			return err
		}
		spendRow(budget)
	}
	return nil
}

// matureDay mints a day once it is due and touches its reward rows from state on. It
// reports whether the day is finished.
func (k Keeper) matureDay(ctx context.Context, record types.DayRecord, state *types.RewardSweepState, budget *uint32) (done bool, err error) {
	switch record.Status {
	case types.DayStatus_DAY_STATUS_PUBLISHED:
		summing, err := optional(ctx, k.RemainderCursor)
		if err != nil {
			return false, err
		}
		wait, err := k.daysToMature(ctx, record)
		if err != nil {
			return false, err
		}
		if wait != 0 || (summing != nil && summing.Day == record.Day) {
			return false, nil
		}
		if record, err = k.mintDay(ctx, record); err != nil {
			return false, err
		}
	case types.DayStatus_DAY_STATUS_MATURED:
	default:
		return false, nil
	}
	keys, err := k.sweptPayees(ctx, *state, *budget)
	if err != nil {
		return false, err
	}
	for _, key := range keys {
		role := types.RewardRole(key.K3())
		if err := blockstep.Run(ctx, func(ctx context.Context) error {
			_, waiting, err := k.touchReward(ctx, record, key.K2(), role)
			if err == nil && waiting != 0 {
				err = fmt.Errorf("%d waits for the bootstrap funds of the payee", waiting)
			}
			return err
		}); err != nil {
			// A claim tries again. The others must not wait for it.
			k.countFailure(ctx, ledgerFailure{record.Day, "settle reward", key.K2(), role}, err)
		}
		state.LastPayeeAddress, state.LastRole = key.K2(), role
		*budget--
	}
	if *budget == 0 {
		return false, nil
	}
	return k.pruneDispatchFlows(ctx, record.Day, budget)
}

// pruneDispatchFlows removes rows only the closing of the day reads.
func (k Keeper) pruneDispatchFlows(ctx context.Context, day uint64, budget *uint32) (done bool, err error) {
	var keys []collections.Quad[uint64, string, ModelKey, string]
	done = true
	if err := k.DayDispatchFlows.Walk(ctx, collections.NewPrefixedQuadRange[uint64, string, ModelKey, string](day), func(key collections.Quad[uint64, string, ModelKey, string], _ types.DayDispatchFlow) (bool, error) {
		if len(keys) == int(*budget) {
			done = false
			return true, nil
		}
		keys = append(keys, key)
		return false, nil
	}); err != nil {
		return false, err
	}
	for _, key := range keys {
		if err := k.DayDispatchFlows.Remove(ctx, key); err != nil {
			return false, err
		}
	}
	*budget -= uint32(len(keys))
	return done, nil
}

// mintDay creates everything a closed day gives out: the rewards stay in the
// emission account, the builder part is paid, and the overflow is sealed.
func (k Keeper) mintDay(ctx context.Context, record types.DayRecord) (types.DayRecord, error) {
	var values [7]uint64
	var err error
	for i, amount := range []shared.Amount{
		record.Pay, record.ValidatorTopUp, record.TeamAmount, record.InvestorAmount, record.FoundationAmount,
		record.Overflow, record.OverflowBuilderAmount,
	} {
		if values[i], err = shared.ParseAmount(amount); err != nil {
			return record, err
		}
	}
	rewards, rewardOverflow := shared.CheckedSumUint64(values[:2]...)
	builders, builderOverflow := shared.CheckedSumUint64(values[2:5]...)
	sealed, sealedOverflow := shared.CheckedSumUint64(values[5:]...)
	if rewardOverflow || builderOverflow || sealedOverflow {
		return record, fmt.Errorf("the amounts of day %d overflow", record.Day)
	}
	if err := k.mint(ctx, types.MintSource_MINT_SOURCE_SUPPLY_SIDE, record.Day, rewards, 0, types.ModuleName); err != nil {
		return record, err
	}
	if err := k.mint(ctx, types.MintSource_MINT_SOURCE_BUILDER_SIDE, record.Day, 0, builders, types.ModuleName); err != nil {
		return record, err
	}
	if err := k.payBuilders(ctx, record); err != nil {
		return record, err
	}
	if err := k.mint(ctx, types.MintSource_MINT_SOURCE_OVERFLOW, record.Day, values[5], values[6], types.OverflowVaultModuleName); err != nil {
		return record, err
	}
	if err := k.bookVault(ctx, sealed); err != nil {
		return record, err
	}
	_, unowned, err := k.dayPools(ctx, record)
	if err != nil {
		return record, err
	}
	if record.SetAside != nil {
		// No later day took the remainder.
		remainder, err := shared.ParseAmount(record.RemainderCarried)
		if err != nil {
			return record, err
		}
		unowned += remainder
	}
	if err := k.moveToVault(ctx, types.ModuleName, unowned); err != nil {
		return record, err
	}
	latest, _, err := k.latestDay(ctx)
	if err != nil {
		return record, err
	}
	record.MaturedFullDays = latest.FullDays
	record.Status, record.MaturedHeight = types.DayStatus_DAY_STATUS_MATURED, uint64(sdk.UnwrapSDKContext(ctx).BlockHeight())
	if err := k.DayRecords.Set(ctx, record.Day, record); err != nil {
		return record, err
	}
	validators := record.ValidatorAmount
	if err := addToAmount(&validators, values[1]); err != nil {
		return record, err
	}
	source, err := k.moduleAddress(types.ModuleName)
	if err != nil {
		return record, err
	}
	return record, sdk.UnwrapSDKContext(ctx).EventManager().EmitTypedEvent(&types.EventRewardMatured{
		Day: record.Day, GpuAmount: record.GpuAmount, ValidatorAmount: validators, GatewayAmount: record.GatewayAmount, SourceAddress: source,
	})
}

// expireRewards moves what nobody claimed to the vault and removes the rows of
// the day. The day record and the model rows stay.
func (k Keeper) expireRewards(ctx context.Context, budget *uint32) error {
	state, err := k.sweepState(ctx, expirySweep)
	if err != nil {
		return err
	}
	matured, err := k.sweepState(ctx, maturitySweep)
	if err != nil {
		return err
	}
	for *budget > 0 && state.Day < matured.Day {
		record, err := k.DayRecords.Get(ctx, state.Day)
		if errors.Is(err, collections.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		// A day that was set aside keeps its time to be claimed, counted from when it is
		// minted, and the days after it wait: a claim walks the days from here on.
		if record.Status != types.DayStatus_DAY_STATUS_MATURED {
			return nil
		}
		if wait, err := k.daysToExpire(ctx, record); err != nil || wait != 0 {
			return err
		}
		keys, err := k.sweptPayees(ctx, state, *budget)
		if err != nil {
			return err
		}
		for _, key := range keys {
			role := types.RewardRole(key.K3())
			if err := blockstep.Run(ctx, func(ctx context.Context) error { return k.expireRow(ctx, record, key.K2(), role) }); err != nil {
				// The row and its coins stay where they are.
				k.countFailure(ctx, ledgerFailure{record.Day, "expire reward", key.K2(), role}, err)
			}
			state.LastPayeeAddress, state.LastRole = key.K2(), role
			*budget--
		}
		if *budget != 0 {
			state = nextSweepDay(state)
			spendRow(budget)
		}
		if err := k.RewardSweeps.Set(ctx, uint32(expirySweep), state); err != nil {
			return err
		}
	}
	return nil
}

func (k Keeper) expireRow(ctx context.Context, record types.DayRecord, payee string, role types.RewardRole) error {
	balance, waiting, err := k.touchReward(ctx, record, payee, role)
	if err != nil {
		return err
	}
	left, err := rewardLeft(balance)
	if err != nil {
		return err
	}
	if balance.ClaimedAmount != zeroAmount {
		// The payee has claimed this row; what is left of it had to wait.
		waiting = left
	}
	if waiting != 0 {
		// The payee could not take it, so it must not lose it.
		if err := blockstep.Run(ctx, func(ctx context.Context) error { return k.payWaiting(ctx, payee, waiting) }); err != nil {
			k.countFailure(ctx, ledgerFailure{record.Day, "pay waiting reward", payee, role}, err)
		} else {
			left -= waiting
		}
	}
	if err := k.expireToVault(ctx, types.ModuleName, record.Day, payee, role, left); err != nil {
		return err
	}
	if role == types.RewardRole_REWARD_ROLE_VALIDATOR {
		if err := k.expireDelegators(ctx, record.Day, payee); err != nil {
			return err
		}
	}
	keys, err := k.payeeRowKeys(ctx, record.Day, payee, role)
	if err != nil {
		return err
	}
	for _, key := range keys {
		if err := k.DayPayeeWeights.Remove(ctx, key); err != nil {
			return err
		}
		if err := k.PayeeModels.Remove(ctx, collections.Join4(record.Day, payee, uint32(role), key.K2())); err != nil {
			return err
		}
	}
	if err := k.RewardBalances.Remove(ctx, collections.Join3(record.Day, payee, uint32(role))); err != nil {
		return err
	}
	if err := k.DayClawbacks.Remove(ctx, collections.Join3(record.Day, payee, uint32(role))); err != nil {
		return err
	}
	if err := k.PayeeDays.Remove(ctx, collections.Join3(payee, record.Day, uint32(role))); err != nil {
		return err
	}
	return k.DayPayees.Remove(ctx, collections.Join3(record.Day, payee, uint32(role)))
}

func (k Keeper) payWaiting(ctx context.Context, payee string, amount uint64) error {
	holder, err := k.addressCodec.StringToBytes(payee)
	if err != nil {
		return err
	}
	if err := k.bankKeeper.SendCoinsFromModuleToAccount(ctx, types.ModuleName, holder, ledgerCoins(amount)); err != nil {
		return err
	}
	source, err := k.moduleAddress(types.ModuleName)
	if err != nil {
		return err
	}
	return sdk.UnwrapSDKContext(ctx).EventManager().EmitTypedEvent(&types.EventRewardClaimed{
		ClaimerAddress: payee, Amount: shared.NewAmount(amount), CashAmount: zeroAmount, DaysClaimed: 1, SourceAddress: source,
	})
}

// expireDelegators moves the unclaimed minted rewards and fees of a validator's
// delegators, rounding dust included, and removes the row.
func (k Keeper) expireDelegators(ctx context.Context, day uint64, validator string) error {
	key := collections.Join(day, validator)
	row, err := k.ValidatorDayRewards.Get(ctx, key)
	if errors.Is(err, collections.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, part := range []struct {
		module         string
		total, claimed shared.Amount
	}{
		{types.ModuleName, row.DelegatorMinted, row.DelegatorMintedClaimed},
		{types.ValidatorCashModuleName, row.DelegatorCash, row.DelegatorCashClaimed},
	} {
		total, err := shared.ParseAmount(part.total)
		if err != nil {
			return err
		}
		claimed, err := shared.ParseAmount(part.claimed)
		if err != nil {
			return err
		}
		if claimed > total {
			return fmt.Errorf("delegators of %s claimed %d of %d", validator, claimed, total)
		}
		if err := k.expireToVault(ctx, part.module, day, validator, types.RewardRole_REWARD_ROLE_DELEGATOR, total-claimed); err != nil {
			return err
		}
	}
	return k.ValidatorDayRewards.Remove(ctx, key)
}

func (k Keeper) expireToVault(ctx context.Context, fromModule string, day uint64, payee string, role types.RewardRole, amount uint64) error {
	if amount == 0 {
		return nil
	}
	if err := k.moveToVault(ctx, fromModule, amount); err != nil {
		return err
	}
	vault, err := k.moduleAddress(types.OverflowVaultModuleName)
	if err != nil {
		return err
	}
	return sdk.UnwrapSDKContext(ctx).EventManager().EmitTypedEvent(&types.EventRewardExpired{
		Day: day, PayeeAddress: payee, Role: role, Amount: shared.NewAmount(amount), DestinationAddress: vault,
	})
}
