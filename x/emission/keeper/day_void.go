package keeper

import (
	"context"
	"fmt"
	"strconv"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/internal/blockstep"
	"github.com/TrueOpen/node/x/emission/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// VoidDay ends the wait of a day that was set aside and that nobody can repair. The day
// mints no reward: its GPU nodes, gateways, validators and builders get nothing for it.
// What is still reserved for it goes back into the bucket as far as there is room, and the
// rest to the overflow vault with the overflow the day had. Order payments and the
// fees of the validators are not touched.
//
// No message leads here. An upgrade handler calls it, when a repair of the rows is not
// possible: see docs/UPGRADING_economic_model.md.
func (k Keeper) VoidDay(ctx context.Context, day uint64) error {
	return blockstep.Run(ctx, func(ctx context.Context) error { return k.voidDay(ctx, day) })
}

func (k Keeper) voidDay(ctx context.Context, day uint64) error {
	record, err := k.DayRecords.Get(ctx, day)
	if err != nil {
		return err
	}
	if record.Status != types.DayStatus_DAY_STATUS_SET_ASIDE || record.SetAside == nil {
		return types.ErrInvalidRequest.Wrapf("day %d is %s", day, record.Status)
	}
	carried, err := k.carriedInto(ctx, record)
	if err != nil {
		return err
	}
	// The rows of the validators also hold the fees of the day, so they stay.
	validators, err := k.loadValidatorWeights(ctx, day)
	if err != nil {
		return fmt.Errorf("the validator rows of day %d need a repair first: %w", day, err)
	}
	if _, err := k.splitValidatorPool(ctx, 0, record.Params.ValidatorEqualShareBps, validators); err != nil {
		return err
	}
	if err := k.clearMinted(ctx, day); err != nil {
		return err
	}
	if err := k.removeFlowRows(ctx, day); err != nil {
		return err
	}
	var result types.DayResult
	bucket, err := k.returnReserve(ctx, &record, &result)
	if err != nil {
		return err
	}
	if err := k.Bucket.Set(ctx, bucket); err != nil {
		return err
	}
	if record.ClosedHeight == 0 {
		record.ClosedHeight = uint64(sdk.UnwrapSDKContext(ctx).BlockHeight())
	}
	record.ValidatorTotalWeight, record.ValidatorTotalStakeWeight = validators.total, validators.totalStake.String()
	for _, amount := range []*shared.Amount{
		&record.QualifiedFlow, &record.Pay, &record.GatewayAmount, &record.ValidatorAmount, &record.ValidatorTopUp,
		&record.TeamAmount, &record.InvestorAmount, &record.FoundationAmount,
	} {
		*amount = zeroAmount
	}
	// Coins of the day before that no payee gets go to the vault when the day matures.
	record.GpuAmount, record.RemainderCarried = shared.NewAmount(carried), shared.NewAmount(carried)
	record.Overflow, record.OverflowBuilderAmount = shared.NewAmount(result.Overflow), shared.NewAmount(result.OverflowBuilder)
	if err := k.publishLateDay(ctx, &record); err != nil {
		return err
	}
	if err := k.DayRecords.Set(ctx, day, record); err != nil {
		return err
	}
	sdk.UnwrapSDKContext(ctx).EventManager().EmitEvent(sdk.NewEvent(types.EventTypeDayVoided,
		sdk.NewAttribute(types.AttributeKeyDay, strconv.FormatUint(day, 10)),
		sdk.NewAttribute(sdk.AttributeKeyAmount, record.SetAside.Returned.AtomicUnits)))
	return nil
}

// clearMinted takes the minted reward from every validator row of a day, also from one the
// division leaves out: such a row may have been fine when the day was settled.
func (k Keeper) clearMinted(ctx context.Context, day uint64) error {
	rows, err := k.validatorDayRows(ctx, day)
	if err != nil {
		return fmt.Errorf("the validator rows of day %d need a repair first: %w", day, err)
	}
	for _, row := range rows {
		row.MintedAmount, row.MintedEqualAmount, row.DelegatorMinted = zeroAmount, zeroAmount, zeroAmount
		if err := k.ValidatorDayRewards.Set(ctx, collections.Join(day, row.ValidatorAddress), row); err != nil {
			return err
		}
	}
	return nil
}

// carriedInto is the rounding remainder of the day before that a day has to give out.
// Those coins exist already, or will when that day is minted.
func (k Keeper) carriedInto(ctx context.Context, record types.DayRecord) (uint64, error) {
	if awaitsSettlement(record) {
		return k.withCarriedRemainder(ctx, record.Day, 0)
	}
	var pools [4]uint64
	for i, amount := range []shared.Amount{record.GpuAmount, record.GatewayAmount, record.ValidatorAmount, record.Pay} {
		var err error
		if pools[i], err = shared.ParseAmount(amount); err != nil {
			return 0, err
		}
	}
	total, overflow := shared.CheckedSumUint64(pools[:3]...)
	if overflow || total < pools[3] {
		return 0, fmt.Errorf("the pools of day %d do not add up", record.Day)
	}
	return total - pools[3], nil
}

// removeFlowRows removes what a settlement of the day would read of its orders and its
// models. It goes by the keys, because a value may be what cannot be read.
func (k Keeper) removeFlowRows(ctx context.Context, day uint64) error {
	payees, err := dayKeys(ctx, k.DayPayeeWeights, collections.NewPrefixedQuadRange[uint64, ModelKey, string, uint32](day))
	if err != nil {
		return err
	}
	for _, key := range payees {
		model, payee, role := key.K2(), key.K3(), key.K4()
		if types.RewardRole(role) == types.RewardRole_REWARD_ROLE_VALIDATOR {
			continue
		}
		if err := k.DayPayeeWeights.Remove(ctx, key); err != nil {
			return err
		}
		if err := k.PayeeModels.Remove(ctx, collections.Join4(day, payee, role, model)); err != nil {
			return err
		}
		if err := k.PayeeDays.Remove(ctx, collections.Join3(payee, day, role)); err != nil {
			return err
		}
		if err := k.DayPayees.Remove(ctx, collections.Join3(day, payee, role)); err != nil {
			return err
		}
	}
	// Before a day matures such a row only holds what revoked orders had earned.
	revoked, err := dayKeys(ctx, k.RewardBalances, collections.NewPrefixedTripleRange[uint64, string, uint32](day))
	if err != nil {
		return err
	}
	for _, key := range revoked {
		if err := k.RewardBalances.Remove(ctx, key); err != nil {
			return err
		}
	}
	models := collections.NewPrefixedPairRange[uint64, ModelKey](day)
	if err := removeRows(ctx, k.DayModelFlows, models); err != nil {
		return err
	}
	if err := removeRows(ctx, k.ModelGateSamples, models); err != nil {
		return err
	}
	if err := removeRows(ctx, k.DayDispatchFlows, collections.NewPrefixedQuadRange[uint64, string, ModelKey, string](day)); err != nil {
		return err
	}
	if err := removeRows(ctx, k.ModelGateReadings, collections.NewPrefixedTripleRange[uint64, ModelKey, uint64](day)); err != nil {
		return err
	}
	if err := k.ModelGateTotals.Remove(ctx, day); err != nil {
		return err
	}
	if err := k.ModelGateSeen.Remove(ctx, day); err != nil {
		return err
	}
	summing, err := optional(ctx, k.RemainderCursor)
	if err != nil {
		return err
	}
	if summing != nil && summing.Day == day {
		if err := k.RemainderCursor.Remove(ctx); err != nil {
			return err
		}
	}
	// What the day took of the limits of its record days is theirs again.
	if err := removeRows(ctx, k.RecordDayFlows, collections.NewPrefixedTripleRange[uint64, string, uint64](day)); err != nil {
		return err
	}
	if err := removeRows(ctx, k.DayCheckFees, collections.NewPrefixedQuadRange[uint64, ModelKey, string, string](day)); err != nil {
		return err
	}
	// The limits of another day may be under way, and part of its rows has seen what the
	// voided day used.
	return k.restartLimits(ctx)
}

func dayKeys[K, V any](ctx context.Context, rows collections.Map[K, V], of collections.Ranger[K]) ([]K, error) {
	iter, err := rows.Iterate(ctx, of)
	if err != nil {
		return nil, err
	}
	return iter.Keys()
}

func removeRows[K, V any](ctx context.Context, rows collections.Map[K, V], of collections.Ranger[K]) error {
	keys, err := dayKeys(ctx, rows, of)
	if err != nil {
		return err
	}
	for _, key := range keys {
		if err := rows.Remove(ctx, key); err != nil {
			return err
		}
	}
	return nil
}
