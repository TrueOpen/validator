package keeper

import (
	"context"
	"encoding/binary"
	"errors"
	"math/big"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/stakebook/types"
)

// slashJob is what a slash still has to take from delegators that left the
// validator after the fault. Each of them loses floor(amount * Loss / Pool), the
// same part as those who stayed.
type slashJob struct {
	Loss, Pool uint64
	// The entries it reaches started after FaultTime, were made before the slash
	// (id below BeforeID) and had not matured at SlashTime.
	FaultTime, SlashTime, BeforeID uint64
	// Position of the last handled entry.
	LastStart, LastID uint64
}

func (j slashJob) reaches(id, startTime, matureTime uint64) bool {
	return id < j.BeforeID && startTime > j.FaultTime && matureTime > j.SlashTime
}

func (j slashJob) encode() ([]byte, error) { return binary.Append(nil, binary.BigEndian, j) }

func (k Keeper) slashJobOf(ctx context.Context, validator string) (job slashJob, pending bool, err error) {
	raw, err := k.SlashJobs.Get(ctx, validator)
	if errors.Is(err, collections.ErrNotFound) {
		return job, false, nil
	}
	if err != nil {
		return job, false, err
	}
	_, err = binary.Decode(raw, binary.BigEndian, &job)
	return job, true, err
}

func (k Keeper) anySlashJob(ctx context.Context) (bool, error) {
	iter, err := k.SlashJobs.Iterate(ctx, nil)
	if err != nil {
		return false, err
	}
	defer iter.Close()
	return iter.Valid(), nil
}

// SlashValidatorStake punishes a validator for a proven double sign. It must be
// called by the code that handles that evidence, once per fault, and by nothing
// else: being offline costs no stake, and the SDK's BeforeValidatorSlashed hook
// cannot tell the two apart.
//
// The slash is fractionBps of everything that answers for the fault: the
// validator's own stake with its bootstrap funds, its own unbonding stake that
// has not matured, the delegated total, and what delegators moved away after
// faultTime and has not matured. It is taken from the validator first, in the
// order real stake, unbonding stake, bootstrap funds. Only what these do not
// cover is taken from the delegators, all at the same rate. A share keeps its
// number and loses value, so those who stayed are charged in one row.
//
// Those who left have a row each. They are charged by applySlashJobs from the end
// of this block on, a bounded number per block, and their entries cannot be
// withdrawn until then. The result is the amount taken now, without that part.
// An error means that nothing changed. The consensus set is not touched.
func (k Keeper) SlashValidatorStake(ctx context.Context, validator sdk.AccAddress, fractionBps uint32, faultTime uint64) (uint64, error) {
	if !k.Enabled(ctx) {
		return 0, nil
	}
	if uint64(fractionBps) > operatorBasisPoints {
		return 0, types.ErrOperatorInput.Wrapf("a slash of %d basis points", fractionBps)
	}
	cacheCtx, write := sdk.UnwrapSDKContext(ctx).CacheContext()
	taken, err := k.slashValidator(cacheCtx, validator, uint64(fractionBps), faultTime)
	if err != nil {
		return 0, err
	}
	write()
	return taken, nil
}

func (k Keeper) slashValidator(ctx context.Context, validator sdk.AccAddress, fractionBps, faultTime uint64) (uint64, error) {
	address, err := k.addressCodec.BytesToString(validator)
	if err != nil {
		return 0, err
	}
	now, err := operatorNow(ctx)
	if err != nil {
		return 0, err
	}
	if _, pending, err := k.slashJobOf(ctx, address); err != nil {
		return 0, err
	} else if pending {
		return 0, types.ErrSlashPending.Wrap(address)
	}
	book, _, err := k.loadValidator(ctx, address)
	if err != nil {
		return 0, err
	}
	ownUnbonding, err := entriesTotal(book.row.Unbonding, unmatured(now))
	if err != nil {
		return 0, err
	}
	departed, err := k.departedSince(ctx, address, faultTime, now)
	if err != nil {
		return 0, err
	}
	pool, err := sumUnits(book.delegated, departed)
	if err != nil {
		return 0, err
	}
	base, err := sumUnits(book.real, ownUnbonding, book.bootstrap, pool)
	if err != nil {
		return 0, err
	}
	left := shareOfTotal(base, fractionBps, operatorBasisPoints)
	if left == 0 {
		return 0, nil
	}

	fromReal := min(left, book.real)
	book.real -= fromReal
	left -= fromReal
	entries, fromUnbonding, err := takeFromEntries(book.row.Unbonding, left, unmatured(now))
	if err != nil {
		return 0, err
	}
	book.row.Unbonding = entries
	left -= fromUnbonding
	fromBootstrap := min(left, book.bootstrap)
	left -= fromBootstrap
	fromDelegated := uint64(0)
	if left > 0 {
		// base >= the slash, so what is left is at most pool, and pool > 0.
		fromDelegated = shareOfTotal(book.delegated, left, pool)
		book.delegated -= fromDelegated
		if departed > 0 {
			beforeID, err := k.NextUnbondingID.Get(ctx)
			if err != nil {
				return 0, err
			}
			if err := k.setSlashJob(ctx, address, slashJob{
				Loss: left, Pool: pool, FaultTime: faultTime, SlashTime: now, BeforeID: beforeID, LastStart: faultTime, LastID: ^uint64(0),
			}); err != nil {
				return 0, err
			}
		}
	}
	if err := k.saveValidator(ctx, book); err != nil {
		return 0, err
	}
	if fromBootstrap > 0 {
		// The bootstrap book writes its part of the row itself.
		bootstrap, err := k.operatorBootstrap()
		if err != nil {
			return 0, err
		}
		if frozen, err := bootstrap.freezeBootstrap(ctx, validator, uint32(types.StakeRole_STAKE_ROLE_VALIDATOR), fromBootstrap); err != nil {
			return 0, err
		} else if frozen != fromBootstrap {
			return 0, types.ErrOperatorBook.Wrapf("the bootstrap slot gave %d of %d", frozen, fromBootstrap)
		}
	}
	if err := k.paySecurityFund(ctx, fromReal+fromUnbonding+fromDelegated); err != nil {
		return 0, err
	}
	if err := k.emitValidatorSlash(ctx, address, fromReal, fromUnbonding, fromDelegated, fromBootstrap); err != nil {
		return 0, err
	}
	return fromReal + fromUnbonding + fromBootstrap + fromDelegated, nil
}

func (k Keeper) emitValidatorSlash(ctx context.Context, validator string, real, unbonding, delegated, bootstrap uint64) error {
	fund, err := k.securityFundAddress()
	if err != nil {
		return err
	}
	return emitOperatorEvent(ctx, &types.EventStakeSlashed{
		Address: validator, Role: types.StakeRole_STAKE_ROLE_VALIDATOR,
		RealAmount: shared.NewAmount(real), UnbondingAmount: shared.NewAmount(unbonding),
		DelegatedAmount: shared.NewAmount(delegated), BootstrapFrozenAmount: shared.NewAmount(bootstrap),
		DestinationAddress: fund,
	})
}

// departedSince sums what delegators moved away from the validator after a time
// and has not matured.
func (k Keeper) departedSince(ctx context.Context, validator string, after, now uint64) (uint64, error) {
	from := new(collections.Range[departureKey]).StartExclusive(collections.Join3(validator, after, ^uint64(0)))
	iter, err := k.Departures.Iterate(ctx, from)
	if err != nil {
		return 0, err
	}
	defer iter.Close()
	total := uint64(0)
	for ; iter.Valid(); iter.Next() {
		key, err := iter.Key()
		if err != nil {
			return 0, err
		}
		if key.K1() != validator {
			break
		}
		entry, err := iter.Value()
		if err != nil {
			continue // unreadable: it cannot be charged, and must not save the validator
		}
		if entry.MatureTime <= now {
			continue
		}
		amount, err := shared.ParseAmount(entry.Amount)
		if err != nil {
			return 0, err
		}
		if total, err = sumUnits(total, amount); err != nil {
			return 0, err
		}
	}
	return total, nil
}

func (k Keeper) setSlashJob(ctx context.Context, validator string, job slashJob) error {
	raw, err := job.encode()
	if err != nil {
		return err
	}
	return k.SlashJobs.Set(ctx, validator, raw)
}

// applySlashJobs charges delegators that left a slashed validator, at most
// maxSlashRowsPerBlock of them per block.
func (k Keeper) applySlashJobs(ctx context.Context) error {
	iter, err := k.SlashJobs.Iterate(ctx, nil)
	if err != nil {
		return err
	}
	validators, err := iter.Keys()
	if err != nil {
		return err
	}
	budget := maxSlashRowsPerBlock
	for _, validator := range validators {
		if budget == 0 {
			return nil
		}
		eachRowOr(ctx, "apply validator slash", []string{validator}, func(ctx context.Context, validator string) error {
			handled, err := k.applySlashJob(ctx, validator, budget)
			budget -= handled
			return err
		}, func(ctx context.Context, validator string) error {
			// What is left of the slash is given up. The job would otherwise hold
			// the money of everyone who left this validator.
			return k.SlashJobs.Remove(ctx, validator)
		})
	}
	return nil
}

func (k Keeper) applySlashJob(ctx context.Context, validator string, budget int) (int, error) {
	job, _, err := k.slashJobOf(ctx, validator)
	if err != nil {
		return 0, err
	}
	var rows []departureKey
	from := new(collections.Range[departureKey]).StartExclusive(collections.Join3(validator, job.LastStart, job.LastID))
	iter, err := k.Departures.Iterate(ctx, from)
	if err != nil {
		return 0, err
	}
	keys, err := someKeys(iter, budget)
	if err != nil {
		return 0, err
	}
	for _, key := range keys {
		if key.K1() != validator {
			break
		}
		rows = append(rows, key)
	}
	// A row that fails goes uncharged. Holding the job up would lock the money of
	// everyone behind it.
	unbonding, delegated := uint64(0), uint64(0)
	eachRow(ctx, "charge departed delegators", rows, func(ctx context.Context, key departureKey) error {
		entry, err := k.Departures.Get(ctx, key)
		if err != nil {
			return err
		}
		if !job.reaches(entry.Id, entry.StartTime, entry.MatureTime) {
			return nil
		}
		fromUnbonding, fromDelegated, err := k.chargeDeparture(ctx, job, entry)
		if err != nil {
			return err
		}
		unbonding += fromUnbonding
		delegated += fromDelegated
		return nil
	})
	if len(rows) < budget {
		err = k.SlashJobs.Remove(ctx, validator)
	} else {
		last := rows[len(rows)-1]
		job.LastStart, job.LastID = last.K2(), last.K3()
		err = k.setSlashJob(ctx, validator, job)
	}
	if err != nil || unbonding+delegated == 0 {
		return len(rows), err
	}
	if err := k.paySecurityFund(ctx, unbonding+delegated); err != nil {
		return 0, err
	}
	return len(rows), k.emitValidatorSlash(ctx, validator, 0, unbonding, delegated, 0)
}

// chargeDeparture takes one entry's part of the slash and returns what came out of
// unbonding entries and what out of delegations.
func (k Keeper) chargeDeparture(ctx context.Context, job slashJob, entry types.RedelegationEntry) (fromUnbonding, fromDelegated uint64, err error) {
	amount, err := shared.ParseAmount(entry.Amount)
	if err != nil {
		return 0, 0, err
	}
	charge := shareOfTotal(amount, job.Loss, job.Pool)
	if charge == 0 {
		return 0, 0, nil
	}
	if entry.DestinationValidatorAddress == "" {
		fromUnbonding, err = k.chargeUnbondings(ctx, entry.DelegatorAddress, entry.SourceValidatorAddress, charge,
			func(candidate types.UnbondingEntry) bool { return candidate.Id == entry.Id })
		return fromUnbonding, 0, err
	}

	// The money moved to another validator. It is in the shares that carried it
	// or, once those were undelegated, in the unbonding entries made there since.
	moved, err := k.Redelegations.Get(ctx, entry.Id)
	if err != nil {
		return 0, 0, err
	}
	destination, _, err := k.loadValidator(ctx, moved.DestinationValidatorAddress)
	if err != nil {
		return 0, 0, err
	}
	held, err := k.delegationShares(ctx, moved.DelegatorAddress, moved.DestinationValidatorAddress)
	if err != nil {
		return 0, 0, err
	}
	carried, err := parseShares(moved.DestinationShares)
	if err != nil {
		return 0, 0, err
	}
	usable := minShares(carried, held)
	fromDelegated = min(charge, sharesValue(usable, destination.delegated, destination.shares))
	if fromDelegated > 0 {
		burn := sharesToBurn(fromDelegated, usable, destination.delegated, destination.shares)
		destination.delegated -= fromDelegated
		destination.shares = new(big.Int).Sub(destination.shares, burn)
		moved.DestinationShares = new(big.Int).Sub(carried, burn).String()
		if err := k.saveValidator(ctx, destination); err != nil {
			return 0, 0, err
		}
		if err := k.saveDelegation(ctx, moved.DelegatorAddress, moved.DestinationValidatorAddress, new(big.Int).Sub(held, burn)); err != nil {
			return 0, 0, err
		}
	}
	if charge > fromDelegated {
		fromUnbonding, err = k.chargeUnbondings(ctx, moved.DelegatorAddress, moved.DestinationValidatorAddress, charge-fromDelegated,
			func(candidate types.UnbondingEntry) bool {
				return candidate.Id > moved.Id && candidate.MatureTime > job.SlashTime
			})
		if err != nil {
			return 0, 0, err
		}
	}
	moved.Amount = shared.NewAmount(amount - fromDelegated - fromUnbonding)
	return fromUnbonding, fromDelegated, k.setRedelegation(ctx, moved)
}

func (k Keeper) chargeUnbondings(ctx context.Context, delegator, validator string, charge uint64, reach func(types.UnbondingEntry) bool) (uint64, error) {
	row, err := k.unbondingRow(ctx, delegator, validator)
	if err != nil {
		return 0, err
	}
	entries, taken, err := takeFromEntries(row.Entries, charge, reach)
	if err != nil || taken == 0 {
		return 0, err
	}
	return taken, k.saveUnbondings(ctx, row, entries)
}
