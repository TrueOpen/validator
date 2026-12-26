package keeper

import (
	"context"
	"errors"
	"fmt"
	"math/big"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"

	"github.com/TrueOpen/node/x/shared/modulekit"
	"github.com/TrueOpen/node/x/stakebook/types"
)

// Row limits of one block, per step.
const (
	maxExitChecksPerBlock = 50
	maxSlashRowsPerBlock  = 200
	maxMaturedPerBlock    = 200
	maxPrunedPerBlock     = 200

	// maxTodayRows bounds the checkpoints undoToday reads.
	maxTodayRows = 2_000
)

// The functions from here to RewardSigner are what x/emission reads.

// ValidatorDaySnapshot returns the stake that earns today. selfStake includes
// bootstrap funds and totalShares is a canonical decimal integer. delegated and
// totalShares leave out what delegators changed today, so they go with the shares
// SharesOn returns for the day even when the day is opened late.
func (k Keeper) ValidatorDaySnapshot(ctx context.Context, validator sdk.AccAddress) (selfStake, delegated uint64, totalShares string, commissionBps uint32, err error) {
	book, params, err := k.validatorNow(ctx, validator)
	if err != nil {
		return 0, 0, "", 0, err
	}
	now, err := operatorNow(ctx)
	if err != nil {
		return 0, 0, "", 0, err
	}
	if err := k.undoToday(ctx, book); err != nil {
		return 0, 0, "", 0, err
	}
	selfStake, err = book.self()
	return selfStake, book.delegated, book.shares.String(), commissionAt(book.row, params, now), err
}

// ValidatorWeightedStake is the own stake plus the delegated total that earns
// today, the latter counted up to the delegation cap.
func (k Keeper) ValidatorWeightedStake(ctx context.Context, validator sdk.AccAddress) (uint64, error) {
	book, params, err := k.validatorNow(ctx, validator)
	if err != nil {
		return 0, err
	}
	if err := k.undoToday(ctx, book); err != nil {
		return 0, err
	}
	self, err := book.self()
	if err != nil {
		return 0, err
	}
	return sumUnits(self, min(book.delegated, delegationCap(params, self)))
}

// undoToday puts the delegated total and the shares of a book back to what counts
// today, at the present value of a share. Every change of today has a checkpoint
// of tomorrow. There are none when x/emission opens a day in its first block, and
// one block's when that failed and is tried again. Past maxTodayRows the present
// numbers stand; x/emission never pays out more than the day has.
func (k Keeper) undoToday(ctx context.Context, book *validatorBook) error {
	now, err := operatorNow(ctx)
	if err != nil {
		return err
	}
	today, validator := now/operatorDaySeconds, book.row.ValidatorAddress
	var delegators []string
	rows := 0
	if err := k.CheckpointQueue.Walk(ctx, collections.NewPrefixedTripleRange[uint64, string, string](today+1),
		func(key collections.Triple[uint64, string, string]) (bool, error) {
			if key.K3() == validator {
				delegators = append(delegators, key.K2())
			}
			rows++
			return rows > maxTodayRows, nil
		}); err != nil {
		return err
	}
	if len(delegators) == 0 || rows > maxTodayRows {
		return nil
	}
	shares := new(big.Int).Set(book.shares)
	for _, delegator := range delegators {
		current, err := k.delegationShares(ctx, delegator, validator)
		if err != nil {
			return err
		}
		text, err := k.sharesOn(ctx, delegator, validator, today)
		if err != nil {
			return err
		}
		earning, err := parseShares(text)
		if err != nil {
			return err
		}
		shares.Add(shares, earning).Sub(shares, current)
	}
	if shares.Sign() < 0 {
		return types.ErrOperatorBook.Wrapf("%s had fewer shares today than its delegators", validator)
	}
	if book.shares.Sign() == 0 {
		// Everybody left today, so the value of a share is not on record. It was one
		// uto1 unless the validator was slashed, and then it no longer earns.
		if !shares.IsUint64() {
			return types.ErrOperatorBook.Wrapf("the shares of %s overflow", validator)
		}
		book.delegated = shares.Uint64()
	} else {
		book.delegated = sharesValue(shares, book.delegated, book.shares)
	}
	book.shares = shares
	return nil
}

func (k Keeper) validatorNow(ctx context.Context, validator sdk.AccAddress) (*validatorBook, types.StakebookParamsV1, error) {
	params, err := k.Params.Get(ctx)
	if err != nil {
		return nil, params, err
	}
	address, err := k.addressCodec.BytesToString(validator)
	if err != nil {
		return nil, params, err
	}
	book, _, err := k.loadValidator(ctx, address)
	return book, params, err
}

// RewardValidators lists the bonded validators that meet the stake threshold
// now, by consensus power and address. The consensus set bounds the list.
func (k Keeper) RewardValidators(ctx context.Context) ([]sdk.AccAddress, error) {
	if !k.Enabled(ctx) {
		return nil, nil
	}
	set, err := k.consensusValidators()
	if err != nil {
		return nil, err
	}
	bonded, err := set.GetBondedValidatorsByPower(ctx)
	if err != nil {
		return nil, err
	}
	var eligible []sdk.AccAddress
	for _, validator := range bonded {
		address, ok, err := k.rewardEligible(ctx, validator)
		if err != nil {
			return nil, err
		}
		if ok {
			eligible = append(eligible, address)
		}
	}
	return eligible, nil
}

// RewardSigner maps a consensus address to its validator and tells whether the
// validator meets the stake threshold now. An unknown address has no validator.
func (k Keeper) RewardSigner(ctx context.Context, consAddress []byte) (sdk.AccAddress, bool, error) {
	if !k.Enabled(ctx) {
		return nil, false, nil
	}
	set, err := k.consensusValidators()
	if err != nil {
		return nil, false, err
	}
	validator, err := set.GetValidatorByConsAddr(ctx, consAddress)
	if errors.Is(err, stakingtypes.ErrNoValidatorFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return k.rewardEligible(ctx, validator)
}

func (k Keeper) rewardEligible(ctx context.Context, validator stakingtypes.Validator) (sdk.AccAddress, bool, error) {
	operator, err := sdk.ValAddressFromBech32(validator.GetOperator())
	if err != nil {
		return nil, false, err
	}
	address := sdk.AccAddress(operator)
	book, _, err := k.validatorNow(ctx, address)
	if err != nil {
		return nil, false, err
	}
	ok, err := k.meetsThreshold(ctx, book.row.ValidatorAddress, types.StakeRole_STAKE_ROLE_VALIDATOR, book.real, book.bootstrap)
	return address, ok, err
}

// RetireValidator starts the unbonding of all real stake of a validator that left
// in an orderly way, and closes it to new stake. It punishes nobody: the stake is
// paid out when it matures, and delegators leave as they always can. Calling it
// again changes nothing. trackExits calls it; the code that retires a validator
// may also call it directly.
func (k Keeper) RetireValidator(ctx context.Context, validator sdk.AccAddress) error {
	if !k.Enabled(ctx) {
		return nil
	}
	address, err := k.addressCodec.BytesToString(validator)
	if err != nil {
		return err
	}
	book, found, err := k.loadValidator(ctx, address)
	if err != nil || !found || book.row.Exited {
		return err
	}
	book.row.Exited = true
	if book.real == 0 {
		return k.saveValidator(ctx, book)
	}
	params, err := k.Params.Get(ctx)
	if err != nil {
		return err
	}
	// The entry limit does not apply: this happens once per validator.
	entry, err := k.newEntry(ctx, book.real, params.ValidatorUnbondDays)
	if err != nil {
		return err
	}
	book.real = 0
	book.row.Unbonding = append(book.row.Unbonding, entry)
	if err := k.saveValidator(ctx, book); err != nil {
		return err
	}
	return emitOperatorEvent(ctx, &types.EventUnbondRequested{
		OwnerAddress: address, Role: types.StakeRole_STAKE_ROLE_VALIDATOR,
		UnbondingId: entry.Id, Amount: entry.Amount, MatureTime: entry.MatureTime,
	})
}

// operatorSteps is the block work of this file's rules, in order.
func (k Keeper) operatorSteps() []modulekit.Step {
	return []modulekit.Step{
		{Name: "apply validator slashes", Run: k.applySlashJobs},
		{Name: "mature redelegations", Run: k.matureRedelegations},
		{Name: "track validator exits", Run: k.trackExits},
		{Name: "prune delegation checkpoints", Run: k.pruneCheckpoints},
	}
}

// eachRow runs work for every row on its own, so that one bad row cannot hold up
// the others.
func (k Keeper) eachRow(ctx context.Context, name string, count int, work func(ctx context.Context, i int) error) {
	steps := make([]modulekit.Step, count)
	for i := range steps {
		steps[i] = modulekit.Step{Name: fmt.Sprintf("%s, row %d", name, i), Run: func(ctx context.Context) error { return work(ctx, i) }}
	}
	modulekit.RunSteps(ctx, steps, func(ctx context.Context, step string, err error) {
		sdk.UnwrapSDKContext(ctx).Logger().Error("operator row skipped", "module", types.ModuleName, "step", step, "err", err)
	})
}

// trackExits compares a bounded number of validator rows with x/staking and goes
// round. A validator without any self-bond left has been retired: only
// governance takes that away. Jailing, for being offline or for double signing,
// leaves it in place and is no exit.
func (k Keeper) trackExits(ctx context.Context) error {
	if k.links.validators == nil {
		return nil
	}
	from := new(collections.Range[string])
	cursor, err := k.ExitCursor.Get(ctx)
	if err == nil {
		from = from.StartExclusive(cursor)
	} else if !errors.Is(err, collections.ErrNotFound) {
		return err
	}
	var rows []types.ValidatorStake
	if err := k.ValidatorStakes.Walk(ctx, from, func(_ string, row types.ValidatorStake) (bool, error) {
		rows = append(rows, row)
		return len(rows) == maxExitChecksPerBlock, nil
	}); err != nil {
		return err
	}
	k.eachRow(ctx, "track validator exits", len(rows), func(ctx context.Context, i int) error {
		address, err := k.addressCodec.StringToBytes(rows[i].ValidatorAddress)
		if err != nil {
			return err
		}
		validator, err := k.links.validators.GetValidator(ctx, address)
		if errors.Is(err, stakingtypes.ErrNoValidatorFound) {
			// Not registered yet, or gone for long. Its owner can still leave.
			return nil
		}
		if err != nil {
			return err
		}
		switch registered := validator.DelegatorShares.IsPositive(); {
		case !registered:
			return k.RetireValidator(ctx, address)
		case rows[i].Exited:
			// Governance admitted it again.
			row := rows[i]
			row.Exited = false
			return k.ValidatorStakes.Set(ctx, row.ValidatorAddress, row)
		}
		return nil
	})
	if len(rows) == maxExitChecksPerBlock {
		return k.ExitCursor.Set(ctx, rows[len(rows)-1].ValidatorAddress)
	}
	if cursor == "" {
		return nil
	}
	return k.ExitCursor.Remove(ctx)
}

// matureRedelegations drops the entries whose time is over. It waits for a slash
// that is still being applied and may need them.
func (k Keeper) matureRedelegations(ctx context.Context) error {
	now, err := operatorNow(ctx)
	if err != nil {
		return err
	}
	pending, err := k.anySlashJob(ctx)
	if err != nil || pending {
		return err
	}
	var due []uint64
	if err := k.RedelegationQueue.Walk(ctx, nil, func(key collections.Pair[uint64, uint64]) (bool, error) {
		if key.K1() > now || len(due) == maxMaturedPerBlock {
			return true, nil
		}
		due = append(due, key.K2())
		return false, nil
	}); err != nil {
		return err
	}
	for _, id := range due {
		entry, err := k.Redelegations.Get(ctx, id)
		if err != nil {
			return err
		}
		if err := k.removeRedelegation(ctx, entry); err != nil {
			return err
		}
	}
	return nil
}

// pruneCheckpoints drops share checkpoints no claimable day reads. A checkpoint
// is looked at once, when its day is the oldest claimable one or earlier: every
// older one of the same delegation is then useless, and so is itself when it says
// that there are no shares.
func (k Keeper) pruneCheckpoints(ctx context.Context) error {
	if k.links.rewards == nil {
		return nil
	}
	oldest, err := k.links.rewards.OldestClaimableDay(ctx)
	if err != nil {
		return err
	}
	var due []collections.Triple[uint64, string, string]
	if err := k.CheckpointQueue.Walk(ctx, nil, func(key collections.Triple[uint64, string, string]) (bool, error) {
		if key.K1() > oldest || len(due) == maxPrunedPerBlock {
			return true, nil
		}
		due = append(due, key)
		return false, nil
	}); err != nil {
		return err
	}
	for _, key := range due {
		day, delegator, validator := key.K1(), key.K2(), key.K3()
		row, err := k.DelegationCheckpoints.Get(ctx, collections.Join3(delegator, validator, day))
		if err != nil {
			return err
		}
		upTo := new(collections.Range[checkpointKey]).StartInclusive(collections.Join3(delegator, validator, uint64(0)))
		if row.Shares == "0" {
			upTo = upTo.EndInclusive(collections.Join3(delegator, validator, day))
		} else {
			upTo = upTo.EndExclusive(collections.Join3(delegator, validator, day))
		}
		if err := k.DelegationCheckpoints.Clear(ctx, upTo); err != nil {
			return err
		}
		if err := k.CheckpointQueue.Remove(ctx, key); err != nil {
			return err
		}
	}
	return nil
}
