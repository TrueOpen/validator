package keeper

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/internal/blockstep"
	"github.com/TrueOpen/node/x/emission/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// ClaimRewards pays the signer's matured rewards of every role for up to
// max_days days, oldest first, and all the order fee cash it can claim as a
// validator.
func (m *msgServer) ClaimRewards(ctx context.Context, req *types.MsgClaimRewards) (*types.MsgClaimRewardsResponse, error) {
	k := m.k
	if !k.Enabled(ctx) {
		return nil, types.ErrDisabled
	}
	claimer, err := k.addressCodec.StringToBytes(req.ClaimerAddress)
	if err != nil {
		return nil, types.ErrInvalidRequest.Wrapf("claimer_address: %v", err)
	}
	address, err := k.addressCodec.BytesToString(claimer)
	if err != nil {
		return nil, err
	}
	params, err := k.Params.Get(ctx)
	if err != nil {
		return nil, err
	}
	if req.MaxDays == 0 || req.MaxDays > params.MaxClaimDays {
		return nil, types.ErrInvalidRequest.Wrapf("max_days must be in [1, %d]", params.MaxClaimDays)
	}
	paid, err := k.claimDays(ctx, claimer, address, req.MaxDays)
	if err != nil {
		return nil, err
	}
	own, err := k.takeValidatorCash(ctx, address)
	if err != nil {
		return nil, err
	}
	paid.cash += own
	response := &types.MsgClaimRewardsResponse{
		Amount: shared.NewAmount(paid.minted + paid.cash), CashAmount: shared.NewAmount(paid.cash),
		DaysClaimed: paid.days, DaysRemaining: paid.remaining, RowsWithheld: paid.withheld, Status: shared.MutationStatusV1_MUTATION_STATUS_V1_NOOP,
	}
	if paid.days == 0 && own == 0 {
		return response, nil
	}
	response.Status = shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED
	for _, part := range []struct {
		module string
		amount uint64
	}{{types.ModuleName, paid.minted}, {types.ValidatorCashModuleName, paid.cash}} {
		if part.amount == 0 {
			continue
		}
		if err := k.bankKeeper.SendCoinsFromModuleToAccount(ctx, part.module, claimer, ledgerCoins(part.amount)); err != nil {
			return nil, err
		}
	}
	source, err := k.moduleAddress(types.ModuleName)
	if err != nil {
		return nil, err
	}
	return response, sdk.UnwrapSDKContext(ctx).EventManager().EmitTypedEvent(&types.EventRewardClaimed{
		ClaimerAddress: address, Amount: response.Amount, CashAmount: response.CashAmount, DaysClaimed: paid.days, SourceAddress: source, RowsWithheld: paid.withheld,
	})
}

type claimed struct {
	minted    uint64
	cash      uint64
	days      uint32
	remaining uint32
	// withheld counts the rewards that could not be paid, or not in full.
	withheld uint32
}

// claimDays walks the unexpired closed days. Every reward and every delegation
// is handled on its own: one that cannot be paid stays as it is for a later
// claim, is announced by an event and counted in withheld, and does not stop
// the rest. It is neither in days nor in remaining.
func (k Keeper) claimDays(ctx context.Context, claimer sdk.AccAddress, address string, maxDays uint32) (claimed, error) {
	var sum claimed
	first, last, err := k.claimableDays(ctx)
	if err != nil {
		return sum, err
	}
	roles, err := k.payeeRolesByDay(ctx, address)
	if err != nil {
		return sum, err
	}
	delegations, err := k.delegationsOf(ctx, claimer, address)
	if err != nil {
		return sum, err
	}
	for day := first; day <= last; day++ {
		record, err := k.DayRecords.Get(ctx, day)
		if errors.Is(err, collections.ErrNotFound) {
			continue
		}
		if err != nil {
			return sum, err
		}
		var due []types.RewardRole
		if record.Status == types.DayStatus_DAY_STATUS_MATURED {
			for _, role := range roles[day] {
				// An unreadable row counts as due, so that taking it reports why.
				if left, err := k.unclaimedReward(ctx, day, address, role); err != nil || left != 0 {
					due = append(due, role)
				}
			}
		}
		parts, delegated := make([]delegatorDay, len(delegations)), false
		for i := range delegations {
			if delegations[i].stopped {
				continue
			}
			if err := blockstep.Run(ctx, func(ctx context.Context) (err error) {
				parts[i], err = k.delegatorDayOf(ctx, record, delegations[i], claimer)
				return err
			}); err != nil {
				parts[i] = delegatorDay{}
				k.stopDelegation(ctx, day, &delegations[i], err)
			}
			delegated = delegated || parts[i] != delegatorDay{}
		}
		if sum.days == maxDays {
			if len(due) != 0 || delegated {
				sum.remaining++
			}
			continue
		}
		paid := false
		for _, role := range due {
			var amount, waiting uint64
			if err := blockstep.Run(ctx, func(ctx context.Context) (err error) {
				amount, waiting, err = k.takeReward(ctx, record, address, role)
				return err
			}); err != nil {
				k.announceFailure(ctx, ledgerFailure{day, "claim reward", address, role}, 0, err)
				sum.withheld++
				continue
			}
			sum.minted, paid = sum.minted+amount, true
			if waiting != 0 {
				sum.withheld++
			}
		}
		for i := range delegations {
			if delegations[i].stopped {
				continue
			}
			if err := blockstep.Run(ctx, func(ctx context.Context) error {
				return k.takeDelegatorDay(ctx, day, delegations[i].cursor.ValidatorAddress, parts[i])
			}); err != nil {
				k.stopDelegation(ctx, day, &delegations[i], err)
				continue
			}
			sum.minted, sum.cash = sum.minted+parts[i].minted, sum.cash+parts[i].cash
			paid = paid || parts[i] != delegatorDay{}
			delegations[i].pass(record)
		}
		if paid {
			sum.days++
		}
	}
	for _, delegation := range delegations {
		if delegation.stopped {
			sum.withheld++
		}
	}
	if sum.days == 0 {
		return sum, nil
	}
	for _, delegation := range delegations {
		delegation.cursor.SkippedMintedDays = slices.DeleteFunc(delegation.cursor.SkippedMintedDays, func(day uint64) bool { return day < first })
		if err := k.RewardClaimCursors.Set(ctx, collections.Join(address, delegation.cursor.ValidatorAddress), delegation.cursor); err != nil {
			return sum, err
		}
	}
	return sum, nil
}

// stopDelegation leaves the days from day on for a later claim: the position of
// a delegator is a single day, so none can be skipped.
func (k Keeper) stopDelegation(ctx context.Context, day uint64, delegation *delegationClaim, failure error) {
	delegation.stopped = true
	k.announceFailure(ctx, ledgerFailure{day, "claim delegation", delegation.cursor.DelegatorAddress, types.RewardRole_REWARD_ROLE_DELEGATOR}, 0,
		fmt.Errorf("at %s: %w", delegation.cursor.ValidatorAddress, failure))
}

// claimableDays returns the first day that is not expired and the last closed
// one. The range is empty when the first is larger.
func (k Keeper) claimableDays(ctx context.Context) (first, last uint64, err error) {
	bucket, err := k.Bucket.Get(ctx)
	if err != nil {
		return 0, 0, err
	}
	expired, err := k.sweepState(ctx, expirySweep)
	return max(expired.Day, 1), bucket.Day, err
}

func (k Keeper) payeeRolesByDay(ctx context.Context, address string) (map[uint64][]types.RewardRole, error) {
	roles := map[uint64][]types.RewardRole{}
	err := k.PayeeDays.Walk(ctx, collections.NewPrefixedTripleRange[string, uint64, uint32](address), func(key collections.Triple[string, uint64, uint32]) (bool, error) {
		roles[key.K2()] = append(roles[key.K2()], types.RewardRole(key.K3()))
		return false, nil
	})
	return roles, err
}

// unclaimedReward is the part of a matured row a claim would handle. Before the
// first touch that includes what will replace bootstrap funds.
func (k Keeper) unclaimedReward(ctx context.Context, day uint64, payee string, role types.RewardRole) (uint64, error) {
	row, err := k.RewardBalances.Get(ctx, collections.Join3(day, payee, uint32(role)))
	if err != nil && !errors.Is(err, collections.ErrNotFound) {
		return 0, err
	}
	if err != nil || row.ExpiredAmount != zeroAmount {
		sum, err := k.earnedReward(ctx, day, payee, role)
		return sum.amount, err
	}
	return rewardLeft(row)
}

// takeReward claims what is left of a row, except a part that has to wait. It
// fails when nothing but such a part is left.
func (k Keeper) takeReward(ctx context.Context, record types.DayRecord, payee string, role types.RewardRole) (paid, waiting uint64, err error) {
	row, waiting, err := k.touchReward(ctx, record, payee, role)
	if err != nil {
		return 0, 0, err
	}
	left, err := rewardLeft(row)
	if err != nil {
		return 0, 0, err
	}
	if waiting != 0 {
		if waiting >= left {
			return 0, 0, fmt.Errorf("%d waits until the bootstrap funds of the payee are replaced or taken back", left)
		}
		left -= waiting
	}
	if left == 0 {
		return 0, 0, nil
	}
	if err := addToAmount(&row.ClaimedAmount, left); err != nil {
		return 0, 0, err
	}
	return left, waiting, k.RewardBalances.Set(ctx, collections.Join3(record.Day, payee, uint32(role)), row)
}

func (k Keeper) takeValidatorCash(ctx context.Context, address string) (uint64, error) {
	row, err := k.ValidatorCashBalances.Get(ctx, address)
	if errors.Is(err, collections.ErrNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	amount, err := shared.ParseAmount(row.Amount)
	if err != nil {
		return 0, err
	}
	return amount, k.ValidatorCashBalances.Remove(ctx, address)
}

// delegationClaim is the claim position of one delegator at one validator.
type delegationClaim struct {
	validator sdk.AccAddress
	cursor    types.RewardClaimCursor
	// stopped is set when a day of it could not be claimed.
	stopped bool
	// late are days since NextMintedDay that were set aside and are not minted.
	late []uint64
}

// pass moves the position behind a day that was handled. A later day may be minted
// before one that was set aside, which the position then remembers.
func (d *delegationClaim) pass(record types.DayRecord) {
	day, matured := record.Day, record.Status == types.DayStatus_DAY_STATUS_MATURED
	if day >= d.cursor.NextCashDay {
		d.cursor.NextCashDay = day + 1
	}
	switch {
	case matured && day >= d.cursor.NextMintedDay:
		d.cursor.NextMintedDay = day + 1
		d.cursor.SkippedMintedDays = append(d.cursor.SkippedMintedDays, d.late...)
		d.late = nil
	case matured:
		d.cursor.SkippedMintedDays = slices.DeleteFunc(d.cursor.SkippedMintedDays, func(skipped uint64) bool { return skipped == day })
	case record.SetAside != nil && day >= d.cursor.NextMintedDay:
		d.late = append(d.late, day)
	}
}

// mintedDue tells whether the minted reward of a day is still to be paid.
func (d delegationClaim) mintedDue(day uint64) bool {
	return day >= d.cursor.NextMintedDay || slices.Contains(d.cursor.SkippedMintedDays, day)
}

// delegationsOf returns the positions of a delegator, by validator address. A
// validator without a stored position starts at the first day of the delegation.
func (k Keeper) delegationsOf(ctx context.Context, delegator sdk.AccAddress, address string) (claims []delegationClaim, err error) {
	source, ok := k.validatorStakes()
	if !ok {
		return nil, nil
	}
	starts, err := source.DelegationStarts(ctx, delegator)
	if err != nil {
		return nil, err
	}
	for _, start := range starts {
		validator, err := k.addressCodec.BytesToString(start.Validator)
		if err != nil {
			return nil, err
		}
		cursor, err := k.RewardClaimCursors.Get(ctx, collections.Join(address, validator))
		if errors.Is(err, collections.ErrNotFound) {
			cursor, err = types.RewardClaimCursor{
				DelegatorAddress: address, ValidatorAddress: validator, NextMintedDay: start.FirstDay, NextCashDay: start.FirstDay,
			}, nil
		}
		if err != nil {
			return nil, err
		}
		claims = append(claims, delegationClaim{validator: start.Validator, cursor: cursor})
	}
	return claims, nil
}

// delegatorDay is what one delegator gets of one validator on one day.
type delegatorDay struct {
	minted uint64
	cash   uint64
}

// delegatorDayOf returns what is due now: fees once the day is closed, minted
// rewards once it matured, and nothing that was claimed.
func (k Keeper) delegatorDayOf(ctx context.Context, record types.DayRecord, delegation delegationClaim, delegator sdk.AccAddress) (delegatorDay, error) {
	due, err := k.delegatorShareOf(ctx, record, delegation, delegator)
	if err != nil {
		return delegatorDay{}, err
	}
	if !delegation.mintedDue(record.Day) || record.Status != types.DayStatus_DAY_STATUS_MATURED {
		due.minted = 0
	}
	if record.Day < delegation.cursor.NextCashDay {
		due.cash = 0
	}
	err = k.capDelegatorDay(ctx, record.Day, delegation.cursor.ValidatorAddress, &due)
	return due, err
}

// capDelegatorDay keeps a claim within what the delegators of the day have
// left. Shares that add up to more than the total of the snapshot would
// otherwise make the last claims fail until the day expires.
func (k Keeper) capDelegatorDay(ctx context.Context, day uint64, validator string, due *delegatorDay) error {
	if due.minted == 0 && due.cash == 0 {
		return nil
	}
	row, err := k.ValidatorDayRewards.Get(ctx, collections.Join(day, validator))
	if err != nil {
		return err
	}
	for _, field := range []struct {
		total, claimed shared.Amount
		due            *uint64
	}{
		{row.DelegatorMinted, row.DelegatorMintedClaimed, &due.minted},
		{row.DelegatorCash, row.DelegatorCashClaimed, &due.cash},
	} {
		total, err := shared.ParseAmount(field.total)
		if err != nil {
			return err
		}
		claimed, err := shared.ParseAmount(field.claimed)
		if err != nil {
			return err
		}
		if claimed > total {
			return fmt.Errorf("delegators of %s claimed %d of %d on day %d", validator, claimed, total, day)
		}
		*field.due = min(*field.due, total-claimed)
	}
	return nil
}

// delegatorShareOf returns the delegator's part of a closed day, claimed or not.
func (k Keeper) delegatorShareOf(ctx context.Context, record types.DayRecord, delegation delegationClaim, delegator sdk.AccAddress) (delegatorDay, error) {
	var part delegatorDay
	row, err := k.ValidatorDayRewards.Get(ctx, collections.Join(record.Day, delegation.cursor.ValidatorAddress))
	if errors.Is(err, collections.ErrNotFound) {
		return part, nil
	}
	if err != nil {
		return part, err
	}
	total, err := types.ParseInteger(row.TotalShares)
	if err != nil || total.Sign() == 0 {
		return part, err
	}
	source, ok := k.validatorStakes()
	if !ok {
		return part, nil
	}
	text, err := source.SharesOn(ctx, delegator, delegation.validator, record.Day)
	if err != nil {
		return part, err
	}
	shares, err := types.ParseInteger(text)
	if err != nil {
		return part, err
	}
	minted, err := shared.ParseAmount(row.DelegatorMinted)
	if err != nil {
		return part, err
	}
	cash, err := shared.ParseAmount(row.DelegatorCash)
	if err != nil {
		return part, err
	}
	if !delegatorsForfeit(record, row) {
		if part.minted, err = types.ShareOfBig(minted, shares, total); err != nil {
			return part, err
		}
	}
	part.cash, err = types.ShareOfBig(cash, shares, total)
	return part, err
}

func (k Keeper) takeDelegatorDay(ctx context.Context, day uint64, validator string, part delegatorDay) error {
	if part.minted == 0 && part.cash == 0 {
		return nil
	}
	key := collections.Join(day, validator)
	row, err := k.ValidatorDayRewards.Get(ctx, key)
	if err != nil {
		return err
	}
	for _, field := range []struct {
		total   shared.Amount
		claimed *shared.Amount
		amount  uint64
	}{
		{row.DelegatorMinted, &row.DelegatorMintedClaimed, part.minted},
		{row.DelegatorCash, &row.DelegatorCashClaimed, part.cash},
	} {
		if err := addToAmount(field.claimed, field.amount); err != nil {
			return err
		}
		total, err := shared.ParseAmount(field.total)
		if err != nil {
			return err
		}
		claimed, err := shared.ParseAmount(*field.claimed)
		if err != nil {
			return err
		}
		if claimed > total {
			return fmt.Errorf("delegators of %s would claim %d of %d on day %d", validator, claimed, total, day)
		}
	}
	return k.ValidatorDayRewards.Set(ctx, key, row)
}

// OldestClaimableDay is the oldest UTC day whose rewards have not expired. The
// stakebook keeps the delegation shares of that day and later ones.
func (k Keeper) OldestClaimableDay(ctx context.Context) (uint64, error) {
	first, _, err := k.claimableDays(ctx)
	return first, err
}
