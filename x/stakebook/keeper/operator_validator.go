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
// bootstrap funds that have not expired and totalShares is a canonical decimal integer. delegated and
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
	if book.bootstrap, err = k.usableBootstrapOf(ctx, book); err != nil {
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
	if book.bootstrap, err = k.usableBootstrapOf(ctx, book); err != nil {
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
		// One bad row must not cost everybody else the day. x/emission never pays
		// out more than the day has.
		current, err := k.delegationShares(ctx, delegator, validator)
		if err != nil {
			continue
		}
		text, err := k.sharesOn(ctx, delegator, validator, today)
		if err != nil {
			continue
		}
		earning, err := parseShares(text)
		if err != nil {
			continue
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
// now, by consensus power and address. The consensus set bounds the list. A
// validator whose rows cannot be read is reported and left out: it must not cost
// the others their day.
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
		if err == nil && ok {
			// x/emission reads these next and gives up the day when one fails.
			if _, _, _, _, err = k.ValidatorDaySnapshot(ctx, address); err == nil {
				_, err = k.ValidatorWeightedStake(ctx, address)
			}
		}
		if err != nil {
			reportSkipped(ctx, "list reward validators", validator.GetOperator(), err)
			continue
		}
		if ok {
			eligible = append(eligible, address)
		}
	}
	return eligible, nil
}

// RewardSigner maps a consensus address to its validator and tells whether the
// validator meets the stake threshold now. An unknown address has no validator,
// and one whose rows cannot be read is reported and not eligible.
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
	address, ok, err := k.rewardEligible(ctx, validator)
	if err != nil {
		reportSkipped(ctx, "credit block signer", validator.GetOperator(), err)
		return nil, false, nil
	}
	return address, ok, nil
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
	ok, err := k.validatorMeets(ctx, book)
	return address, ok, err
}

// validatorMeets compares the own stake with the threshold for rewards. Expired
// bootstrap funds do not count.
func (k Keeper) validatorMeets(ctx context.Context, book *validatorBook) (bool, error) {
	usable, err := k.usableBootstrapOf(ctx, book)
	if err != nil {
		return false, err
	}
	return k.meetsThreshold(ctx, book.row.ValidatorAddress, types.StakeRole_STAKE_ROLE_VALIDATOR, book.real, usable)
}

func (k Keeper) usableBootstrapOf(ctx context.Context, book *validatorBook) (uint64, error) {
	holder, err := k.addressCodec.StringToBytes(book.row.ValidatorAddress)
	if err != nil {
		return 0, err
	}
	return k.usableBootstrap(ctx, holder, types.StakeRole_STAKE_ROLE_VALIDATOR, book.bootstrap)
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

// eventOperatorRowSkipped reports a stored row that block work could not handle.
// It is no typed event: the wire release has none for it.
const eventOperatorRowSkipped = "stakebook_operator_row_skipped"

// eachRow runs work for every row on its own, so that one bad row cannot hold up
// the others. What a failed row wrote is undone.
func eachRow[K any](ctx context.Context, name string, rows []K, work func(ctx context.Context, row K) error) {
	eachRowOr(ctx, name, rows, work, func(context.Context, K) error { return nil })
}

// eachRowOr is eachRow that calls drop for a row whose work failed. A queue takes
// the row out there; it would otherwise come first again in every block.
func eachRowOr[K any](ctx context.Context, name string, rows []K, work, drop func(ctx context.Context, row K) error) {
	for _, row := range rows {
		run := func(work func(ctx context.Context, row K) error, failed func(err error)) {
			step := modulekit.Step{Name: name, Run: func(ctx context.Context) error { return work(ctx, row) }}
			modulekit.RunSteps(ctx, []modulekit.Step{step}, func(_ context.Context, _ string, err error) { failed(err) })
		}
		report := func(err error) {
			reportSkipped(ctx, name, rowName(row), err)
		}
		run(work, func(err error) {
			report(err)
			run(drop, report)
		})
	}
}

func reportSkipped(ctx context.Context, step, row string, err error) {
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	sdkCtx.Logger().Error("operator row skipped", "module", types.ModuleName, "step", step, "row", row, "err", err)
	sdkCtx.EventManager().EmitEvent(sdk.NewEvent(eventOperatorRowSkipped, sdk.NewAttribute("step", step), sdk.NewAttribute("row", row)))
}

// rowName writes a key the same way on every node.
func rowName(row any) string {
	switch key := row.(type) {
	case string:
		return key
	case collections.Pair[uint64, uint64]:
		return fmt.Sprintf("%d/%d", key.K1(), key.K2())
	case collections.Triple[uint64, string, string]:
		return fmt.Sprintf("%d/%s/%s", key.K1(), key.K2(), key.K3())
	case departureKey:
		return fmt.Sprintf("%s/%d/%d", key.K1(), key.K2(), key.K3())
	}
	return ""
}

// someKeys reads up to limit keys without their values, which may be unreadable.
func someKeys[K, V any](iter collections.Iterator[K, V], limit int) (keys []K, err error) {
	defer iter.Close()
	for ; iter.Valid() && len(keys) < limit; iter.Next() {
		key, err := iter.Key()
		if err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	return keys, nil
}

// unreadable tells a missing or undecodable row from a failure of the store.
func unreadable(err error) bool {
	return errors.Is(err, collections.ErrNotFound) || errors.Is(err, collections.ErrEncoding)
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
	iter, err := k.ValidatorStakes.Iterate(ctx, from)
	if err != nil {
		return err
	}
	rows, err := someKeys(iter, maxExitChecksPerBlock)
	if err != nil {
		return err
	}
	eachRow(ctx, "track validator exits", rows, func(ctx context.Context, name string) error {
		row, err := k.ValidatorStakes.Get(ctx, name)
		if err != nil {
			return err
		}
		address, err := k.addressCodec.StringToBytes(name)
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
		case row.Exited:
			// Governance admitted it again.
			row.Exited = false
			return k.ValidatorStakes.Set(ctx, name, row)
		}
		return nil
	})
	if len(rows) == maxExitChecksPerBlock {
		return k.ExitCursor.Set(ctx, rows[len(rows)-1])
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
	var due []collections.Pair[uint64, uint64]
	if err := k.RedelegationQueue.Walk(ctx, nil, func(key collections.Pair[uint64, uint64]) (bool, error) {
		if key.K1() > now || len(due) == maxMaturedPerBlock {
			return true, nil
		}
		due = append(due, key)
		return false, nil
	}); err != nil {
		return err
	}
	eachRowOr(ctx, "mature redelegations", due, func(ctx context.Context, key collections.Pair[uint64, uint64]) error {
		entry, err := k.Redelegations.Get(ctx, key.K2())
		if err != nil {
			return err
		}
		return k.removeRedelegation(ctx, entry)
	}, func(ctx context.Context, key collections.Pair[uint64, uint64]) error {
		// No slash can lose anything by this: a matured entry is out of reach of
		// every later slash, and none is being applied now. The index rows that
		// cannot be found without the entry stay behind; their readers skip them.
		if err := k.Redelegations.Remove(ctx, key.K2()); err != nil {
			return err
		}
		return k.RedelegationQueue.Remove(ctx, key)
	})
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
	eachRowOr(ctx, "prune delegation checkpoints", due, func(ctx context.Context, key collections.Triple[uint64, string, string]) error {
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
		return k.CheckpointQueue.Remove(ctx, key)
	}, func(ctx context.Context, key collections.Triple[uint64, string, string]) error {
		// The checkpoints stay as they are. The next one of the same delegation
		// that is pruned takes them along.
		return k.CheckpointQueue.Remove(ctx, key)
	})
	return nil
}
