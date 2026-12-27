package keeper

import (
	"context"
	"errors"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/TrueOpen/node/x/emission/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// Rewards lists the rewards of the days that are closed and not expired.
func (q *queryServer) Rewards(ctx context.Context, req *types.QueryRewardsRequest) (*types.QueryRewardsResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "empty request")
	}
	limit, err := queryLimit(req.Limit)
	if err != nil {
		return nil, err
	}
	k := q.k
	holder, err := k.addressCodec.StringToBytes(req.Address)
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "address: %v", err)
	}
	address, err := k.addressCodec.BytesToString(holder)
	if err != nil {
		return nil, err
	}
	first, last, err := k.claimableDays(ctx)
	if err != nil {
		return nil, err
	}
	roles, err := k.payeeRolesByDay(ctx, address)
	if err != nil {
		return nil, err
	}
	delegations, err := k.delegationsOf(ctx, holder, address)
	if err != nil {
		return nil, err
	}
	var totals rewardTotals
	response := &types.QueryRewardsResponse{}
	listed, lowest := 0, uint64(0)
	for day := last; day >= first; day-- {
		record, err := k.DayRecords.Get(ctx, day)
		if errors.Is(err, collections.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var rows []types.RewardRow
		for _, role := range roles[day] {
			row, err := k.rewardRow(ctx, record, address, role, &totals)
			if err != nil {
				return nil, err
			}
			rows = appendRow(rows, row)
		}
		row, err := k.delegatorRow(ctx, record, delegations, holder, &totals)
		if err != nil {
			return nil, err
		}
		rows = appendRow(rows, row)
		if len(rows) == 0 || (req.StartBefore != 0 && day >= req.StartBefore) {
			continue
		}
		if listed == limit {
			response.Next = lowest
			continue
		}
		listed, lowest = listed+1, day
		response.Rewards = append(response.Rewards, rows...)
	}
	cash, err := k.ValidatorCashBalances.Get(ctx, address)
	if err == nil {
		own, err := shared.ParseAmount(cash.Amount)
		if err != nil {
			return nil, err
		}
		totals.cash += own
	} else if !errors.Is(err, collections.ErrNotFound) {
		return nil, err
	}
	debt, err := k.rewardDebt(ctx, address)
	if err != nil {
		return nil, err
	}
	// A debt of the payee is taken from its own rewards first; those it has as a
	// delegator are not touched.
	totals.claimable -= min(debt, totals.own)
	response.TotalClaimable, response.TotalPending = shared.NewAmount(totals.claimable), shared.NewAmount(totals.pending)
	response.OutstandingDebt = shared.NewAmount(debt)
	response.ClaimableCash = shared.NewAmount(totals.cash)
	return response, nil
}

// own is the part of claimable that is not a delegator's.
type rewardTotals struct{ claimable, own, pending, cash uint64 }

// appendRow leaves out rows that hold nothing.
func appendRow(rows []types.RewardRow, row types.RewardRow) []types.RewardRow {
	if row.Amount == zeroAmount && row.CashAmount == zeroAmount {
		return rows
	}
	return append(rows, row)
}

func (k Keeper) newRewardRow(ctx context.Context, record types.DayRecord, role types.RewardRole) (types.RewardRow, error) {
	matureTime, expiryTime, err := k.rewardTimes(ctx, record)
	return types.RewardRow{
		Day: record.Day, Role: role, State: types.RewardState_REWARD_STATE_PENDING,
		MatureTime: matureTime, ExpiryTime: expiryTime,
		Amount: zeroAmount, CashAmount: zeroAmount, ConvertedAmount: zeroAmount, CompoundedAmount: zeroAmount, ClaimedAmount: zeroAmount,
	}, err
}

// rewardTimes returns when a reward matures and expires if the chain runs
// without a halt from now on. A halt moves both back.
func (k Keeper) rewardTimes(ctx context.Context, record types.DayRecord) (mature, expiry uint64, err error) {
	latest, _, err := k.latestDay(ctx)
	if err != nil {
		return 0, 0, err
	}
	delay, claim := uint64(record.Params.RewardDelayDays), uint64(record.Params.ClaimExpiryDays)
	ran := latest.RunningDays - min(latest.RunningDays, record.RunningDays)
	if record.Status == types.DayStatus_DAY_STATUS_SET_ASIDE {
		ran = 0 // counted from its settlement
	}
	matureDay := shared.SaturatingAddUint64(latest.Day, delay)
	matureDay -= min(matureDay, ran)
	if record.Status != types.DayStatus_DAY_STATUS_MATURED {
		matureDay = max(matureDay, latest.Day)
		return dayStart(matureDay), dayStart(shared.SaturatingAddUint64(matureDay, claim)), nil
	}
	left, err := k.daysToExpire(ctx, record)
	return dayStart(matureDay), dayStart(shared.SaturatingAddUint64(latest.Day, left)), err
}

func (k Keeper) rewardRow(ctx context.Context, record types.DayRecord, payee string, role types.RewardRole, totals *rewardTotals) (types.RewardRow, error) {
	row, err := k.newRewardRow(ctx, record, role)
	if err != nil {
		return row, err
	}
	if role == types.RewardRole_REWARD_ROLE_VALIDATOR {
		reward, err := k.ValidatorDayRewards.Get(ctx, collections.Join(record.Day, payee))
		if err != nil {
			return row, err
		}
		cash, err := shared.ParseAmount(reward.CashAmount)
		if err != nil {
			return row, err
		}
		delegators, err := shared.ParseAmount(reward.DelegatorCash)
		if err != nil {
			return row, err
		}
		if delegators <= cash {
			row.CashAmount = shared.NewAmount(cash - delegators)
		}
	}
	sum, err := k.earnedReward(ctx, record.Day, payee, role)
	if err != nil {
		return row, err
	}
	revoked, err := k.revokedPart(ctx, record.Day, payee, role)
	if err != nil {
		return row, err
	}
	sum.amount -= min(sum.amount, revoked)
	row.Amount = shared.NewAmount(sum.amount)
	if sum.amount == 0 && sum.forfeited != 0 {
		row.Amount, row.State = shared.NewAmount(sum.forfeited), types.RewardState_REWARD_STATE_FORFEITED
		return row, nil
	}
	if record.Status != types.DayStatus_DAY_STATUS_MATURED {
		totals.pending += sum.amount
		return row, nil
	}
	row.State = types.RewardState_REWARD_STATE_CLAIMABLE
	balance, err := k.RewardBalances.Get(ctx, collections.Join3(record.Day, payee, uint32(role)))
	if errors.Is(err, collections.ErrNotFound) {
		totals.claimable, totals.own = totals.claimable+sum.amount, totals.own+sum.amount
		return row, nil
	}
	if err != nil {
		return row, err
	}
	row.ConvertedAmount, row.CompoundedAmount, row.ClaimedAmount = balance.ConvertedAmount, balance.CompoundedAmount, balance.ClaimedAmount
	left, err := rewardLeft(balance)
	if err != nil {
		return row, err
	}
	totals.claimable, totals.own = totals.claimable+left, totals.own+left
	switch {
	case left != 0:
	case balance.ClaimedAmount == zeroAmount:
		row.State = types.RewardState_REWARD_STATE_CONVERTED
	default:
		row.State = types.RewardState_REWARD_STATE_CLAIMED
	}
	return row, nil
}

// delegatorRow adds up what the address earned as a delegator of any validator.
func (k Keeper) delegatorRow(ctx context.Context, record types.DayRecord, delegations []delegationClaim, delegator sdk.AccAddress, totals *rewardTotals) (types.RewardRow, error) {
	row, err := k.newRewardRow(ctx, record, types.RewardRole_REWARD_ROLE_DELEGATOR)
	if err != nil {
		return row, err
	}
	var all, due delegatorDay
	for _, delegation := range delegations {
		part, err := k.delegatorShareOf(ctx, record, delegation, delegator)
		if err != nil {
			return row, err
		}
		left, err := k.delegatorDayOf(ctx, record, delegation, delegator)
		if err != nil {
			return row, err
		}
		all.minted, all.cash = all.minted+part.minted, all.cash+part.cash
		due.minted, due.cash = due.minted+left.minted, due.cash+left.cash
	}
	row.Amount, row.CashAmount = shared.NewAmount(all.minted), shared.NewAmount(all.cash)
	totals.cash += due.cash
	if record.Status != types.DayStatus_DAY_STATUS_MATURED {
		totals.pending += all.minted
		return row, nil
	}
	totals.claimable += due.minted
	row.ClaimedAmount = shared.NewAmount(all.minted - due.minted)
	row.State = types.RewardState_REWARD_STATE_CLAIMED
	if due.minted != 0 {
		row.State = types.RewardState_REWARD_STATE_CLAIMABLE
	}
	return row, nil
}
