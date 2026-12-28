package keeper

import (
	"context"
	"errors"
	"math/big"

	"cosmossdk.io/collections"
	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/gogoproto/proto"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/stakebook/types"
)

const (
	operatorDaySeconds = uint64(86_400)

	// maxOperatorEntries bounds the unbonding entries of one stake or one
	// delegation, and the unmatured redelegations into one delegation. Only the
	// owner adds to its own rows.
	maxOperatorEntries = 100
)

func operatorCoins(amount uint64) sdk.Coins {
	return sdk.NewCoins(sdk.NewCoin(shared.NativeDenom, sdkmath.NewIntFromUint64(amount)))
}

func emitOperatorEvent(ctx context.Context, event proto.Message) error {
	return sdk.UnwrapSDKContext(ctx).EventManager().EmitTypedEvent(event)
}

// operatorNow is the block time in UNIX seconds.
func operatorNow(ctx context.Context) (uint64, error) {
	seconds := sdk.UnwrapSDKContext(ctx).BlockTime().Unix()
	if seconds < 0 {
		return 0, types.ErrOperatorBook.Wrapf("block time %d is before 1970", seconds)
	}
	return uint64(seconds), nil
}

func unmatured(now uint64) func(types.UnbondingEntry) bool {
	return func(entry types.UnbondingEntry) bool { return entry.MatureTime > now }
}

func (k Keeper) operatorAddress(field, value string) (sdk.AccAddress, error) {
	raw, _, err := shared.CanonicalAddress(k.addressCodec, field, value)
	if err != nil {
		return nil, types.ErrOperatorInput.Wrap(err.Error())
	}
	return raw, nil
}

func operatorAmount(amount shared.Amount) (uint64, error) {
	value, err := shared.ParseAmount(amount)
	if err != nil {
		return 0, types.ErrOperatorInput.Wrap(err.Error())
	}
	if value == 0 {
		return 0, types.ErrOperatorInput.Wrap("amount must be positive")
	}
	return value, nil
}

// nextOperatorEntryID takes the next id shared by every unbonding entry and
// redelegation of the module.
func (k Keeper) nextOperatorEntryID(ctx context.Context) (uint64, error) {
	id, err := k.NextUnbondingID.Get(ctx)
	if err != nil {
		return 0, err
	}
	next, err := sumUnits(id, 1)
	if err != nil {
		return 0, err
	}
	return id, k.NextUnbondingID.Set(ctx, next)
}

// newEntry makes an unbonding entry that starts now. Its mature time is final.
func (k Keeper) newEntry(ctx context.Context, amount uint64, days uint32) (types.UnbondingEntry, error) {
	now, err := operatorNow(ctx)
	if err != nil {
		return types.UnbondingEntry{}, err
	}
	id, err := k.nextOperatorEntryID(ctx)
	if err != nil {
		return types.UnbondingEntry{}, err
	}
	return types.UnbondingEntry{
		Id: id, Amount: shared.NewAmount(amount), StartTime: now, MatureTime: now + uint64(days)*operatorDaySeconds,
	}, nil
}

// validatorBook is one ValidatorStake with its numbers parsed, and what the
// voting snapshots were last told.
type validatorBook struct {
	row             types.ValidatorStake
	real, bootstrap uint64
	delegated       uint64
	shares          *big.Int

	wasReal, wasDelegated uint64
	wasShares             string
}

// self is the own stake, bootstrap funds included.
func (b *validatorBook) self() (uint64, error) { return sumUnits(b.real, b.bootstrap) }

// loadValidator returns an empty book for an address without a row.
func (k Keeper) loadValidator(ctx context.Context, validator string) (*validatorBook, bool, error) {
	row, err := k.ValidatorStakes.Get(ctx, validator)
	if errors.Is(err, collections.ErrNotFound) {
		params, err := k.Params.Get(ctx)
		if err != nil {
			return nil, false, err
		}
		zero := shared.NewAmount(0)
		return &validatorBook{shares: new(big.Int), wasShares: "0", row: types.ValidatorStake{
			ValidatorAddress: validator, SelfReal: zero, SelfBootstrap: zero, DelegatedTotal: zero, TotalShares: "0",
			CommissionBps: params.MinCommissionBps,
		}}, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	book, err := parseValidator(row)
	return book, true, err
}

func parseValidator(row types.ValidatorStake) (*validatorBook, error) {
	book := &validatorBook{row: row}
	var err error
	if book.real, err = shared.ParseAmount(row.SelfReal); err != nil {
		return nil, err
	}
	if book.bootstrap, err = shared.ParseAmount(row.SelfBootstrap); err != nil {
		return nil, err
	}
	if book.delegated, err = shared.ParseAmount(row.DelegatedTotal); err != nil {
		return nil, err
	}
	if book.shares, err = parseShares(row.TotalShares); err != nil {
		return nil, err
	}
	if book.shares.Cmp(units(book.delegated)) < 0 {
		return nil, types.ErrOperatorBook.Wrapf("%s has fewer shares than delegated uto1", row.ValidatorAddress)
	}
	book.wasReal, book.wasDelegated, book.wasShares = book.real, book.delegated, row.TotalShares
	return book, nil
}

// saveValidator writes the row, or removes it once nothing is left in it, and
// reports real stake that changed. The bootstrap field belongs to the bootstrap
// book and is written back as it was read.
func (k Keeper) saveValidator(ctx context.Context, book *validatorBook) error {
	book.row.SelfReal = shared.NewAmount(book.real)
	book.row.DelegatedTotal = shared.NewAmount(book.delegated)
	book.row.TotalShares = book.shares.String()
	address := book.row.ValidatorAddress
	if book.real == 0 && book.bootstrap == 0 && book.shares.Sign() == 0 && len(book.row.Unbonding) == 0 {
		if err := k.ValidatorStakes.Remove(ctx, address); err != nil {
			return err
		}
	} else if err := k.ValidatorStakes.Set(ctx, address, book.row); err != nil {
		return err
	}
	if book.real != book.wasReal {
		if err := k.recordRealStake(ctx, address, types.VotingPowerSource_VOTING_POWER_SOURCE_VALIDATOR_SELF, "", book.real, ""); err != nil {
			return err
		}
	}
	if book.delegated != book.wasDelegated || book.row.TotalShares != book.wasShares {
		if err := k.recordRealStake(ctx, address, types.VotingPowerSource_VOTING_POWER_SOURCE_DELEGATED_TO_VALIDATOR, "", book.delegated, book.row.TotalShares); err != nil {
			return err
		}
	}
	book.wasReal, book.wasDelegated, book.wasShares = book.real, book.delegated, book.row.TotalShares
	return k.noteOperatorFloor(ctx, address, types.StakeRole_STAKE_ROLE_VALIDATOR, book.real, book.bootstrap)
}

type gatewayBook struct {
	row             types.GatewayStake
	real, bootstrap uint64
}

func (k Keeper) loadGateway(ctx context.Context, gateway string) (gatewayBook, error) {
	row, err := k.GatewayStakes.Get(ctx, gateway)
	if errors.Is(err, collections.ErrNotFound) {
		zero := shared.NewAmount(0)
		return gatewayBook{row: types.GatewayStake{GatewayAddress: gateway, Real: zero, Bootstrap: zero}}, nil
	}
	if err != nil {
		return gatewayBook{}, err
	}
	book := gatewayBook{row: row}
	if book.real, err = shared.ParseAmount(row.Real); err != nil {
		return gatewayBook{}, err
	}
	book.bootstrap, err = shared.ParseAmount(row.Bootstrap)
	return book, err
}

func (k Keeper) saveGateway(ctx context.Context, book gatewayBook) error {
	before, err := shared.ParseAmount(book.row.Real)
	if err != nil {
		return err
	}
	book.row.Real = shared.NewAmount(book.real)
	address := book.row.GatewayAddress
	if book.real == 0 && book.bootstrap == 0 && len(book.row.Unbonding) == 0 {
		err = k.GatewayStakes.Remove(ctx, address)
	} else {
		err = k.GatewayStakes.Set(ctx, address, book.row)
	}
	if err != nil {
		return err
	}
	if err := k.noteOperatorFloor(ctx, address, types.StakeRole_STAKE_ROLE_GATEWAY, book.real, book.bootstrap); err != nil || before == book.real {
		return err
	}
	return k.recordRealStake(ctx, address, types.VotingPowerSource_VOTING_POWER_SOURCE_GATEWAY, "", book.real, "")
}

func (k Keeper) delegationShares(ctx context.Context, delegator, validator string) (*big.Int, error) {
	row, err := k.Delegations.Get(ctx, collections.Join(delegator, validator))
	if errors.Is(err, collections.ErrNotFound) {
		return new(big.Int), nil
	}
	if err != nil {
		return nil, err
	}
	return parseShares(row.Shares)
}

// saveDelegation writes the delegator's shares, and the same number as the
// checkpoint of the next UTC day: rewards of today still use the old one.
func (k Keeper) saveDelegation(ctx context.Context, delegator, validator string, shares *big.Int) error {
	now, err := operatorNow(ctx)
	if err != nil {
		return err
	}
	key, value := collections.Join(delegator, validator), shares.String()
	if shares.Sign() == 0 {
		err = k.Delegations.Remove(ctx, key)
	} else {
		err = k.Delegations.Set(ctx, key, types.Delegation{DelegatorAddress: delegator, ValidatorAddress: validator, Shares: value})
	}
	if err != nil {
		return err
	}
	tomorrow := now/operatorDaySeconds + 1
	if err := k.DelegationCheckpoints.Set(ctx, collections.Join3(delegator, validator, tomorrow), types.DelegationCheckpoint{
		DelegatorAddress: delegator, ValidatorAddress: validator, EffectiveDay: tomorrow, Shares: value,
	}); err != nil {
		return err
	}
	if err := k.CheckpointQueue.Set(ctx, collections.Join3(tomorrow, delegator, validator)); err != nil {
		return err
	}
	return k.recordRealStake(ctx, delegator, types.VotingPowerSource_VOTING_POWER_SOURCE_DELEGATION, validator, 0, value)
}

func (k Keeper) unbondingRow(ctx context.Context, delegator, validator string) (types.DelegationUnbonding, error) {
	row, err := k.DelegationUnbondings.Get(ctx, collections.Join(delegator, validator))
	if errors.Is(err, collections.ErrNotFound) {
		return types.DelegationUnbonding{DelegatorAddress: delegator, ValidatorAddress: validator}, nil
	}
	return row, err
}

// saveUnbondings replaces the entries of one row and keeps Departures in step.
func (k Keeper) saveUnbondings(ctx context.Context, row types.DelegationUnbonding, entries []types.UnbondingEntry) error {
	before := map[uint64]types.UnbondingEntry{} // only looked up by id
	for _, entry := range row.Entries {
		before[entry.Id] = entry
	}
	kept := map[uint64]bool{}
	for _, entry := range entries {
		kept[entry.Id] = true
		if before[entry.Id] == entry {
			continue
		}
		if err := k.setDeparture(ctx, unbondingDeparture(row.DelegatorAddress, row.ValidatorAddress, entry)); err != nil {
			return err
		}
	}
	for _, entry := range row.Entries {
		if kept[entry.Id] {
			continue
		}
		if err := k.removeDeparture(ctx, collections.Join3(row.ValidatorAddress, entry.StartTime, entry.Id)); err != nil {
			return err
		}
	}
	row.Entries = entries
	key := collections.Join(row.DelegatorAddress, row.ValidatorAddress)
	if len(entries) == 0 {
		return k.DelegationUnbondings.Remove(ctx, key)
	}
	return k.DelegationUnbondings.Set(ctx, key, row)
}

// carriedRedelegations returns the redelegations into one delegation that are not
// matured or that a slash still being applied has yet to reach, oldest first, and
// the sum of the shares they still have there.
func (k Keeper) carriedRedelegations(ctx context.Context, delegator, validator string, now uint64) ([]types.RedelegationEntry, *big.Int, error) {
	iter, err := k.RedelegationsByDest.Iterate(ctx, collections.NewSuperPrefixedTripleRange[string, string, uint64](delegator, validator))
	if err != nil {
		return nil, nil, err
	}
	keys, err := iter.Keys()
	if err != nil {
		return nil, nil, err
	}
	var entries []types.RedelegationEntry
	total := new(big.Int)
	for _, key := range keys {
		entry, err := k.Redelegations.Get(ctx, key.K3())
		if unreadable(err) {
			continue // must not lock the delegation it belongs to
		}
		if err != nil {
			return nil, nil, err
		}
		if entry.MatureTime <= now {
			job, pending, err := k.slashJobOf(ctx, entry.SourceValidatorAddress)
			if err != nil {
				return nil, nil, err
			}
			if !pending || !job.reaches(entry.Id, entry.StartTime, entry.MatureTime) {
				continue
			}
		}
		shares, err := parseShares(entry.DestinationShares)
		if err != nil {
			return nil, nil, err
		}
		entries = append(entries, entry)
		total.Add(total, shares)
	}
	return entries, total, nil
}

// operatorThreshold is the own stake a gateway needs for new orders and a
// validator for rewards.
func operatorThreshold(params types.StakebookParamsV1) (uint64, error) {
	average, err := shared.ParseAmount(params.SingleCardAverageBond)
	if err != nil {
		return 0, err
	}
	return shared.SaturatingMulUint64(average, uint64(params.OperatorThresholdMultiple)), nil
}

// delegationCap is the most a validator may hold for others. Only its real stake
// counts: bootstrap funds belong to the pool and carry no loss of its own.
func (b *validatorBook) delegationCap(params types.StakebookParamsV1) uint64 {
	return shared.SaturatingMulUint64(b.real, uint64(params.DelegationCapMultiple))
}

// commissionAt is the commission in force at a time, inside the governed range.
// An announced increase needs no block step: it applies once its time has come.
func commissionAt(row types.ValidatorStake, params types.StakebookParamsV1, now uint64) uint32 {
	commission := row.CommissionBps
	if row.PendingCommissionTime != 0 && now >= row.PendingCommissionTime {
		commission = row.PendingCommissionBps
	}
	return min(max(commission, params.MinCommissionBps), params.MaxCommissionBps)
}

// settledCommission returns the row with a due increase applied.
func settledCommission(row types.ValidatorStake, params types.StakebookParamsV1, now uint64) types.ValidatorStake {
	row.CommissionBps = commissionAt(row, params, now)
	if now >= row.PendingCommissionTime {
		row.PendingCommissionBps, row.PendingCommissionTime = 0, 0
	}
	return row
}
