package keeper

import (
	"context"
	"errors"
	"math/big"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/stakebook/types"
)

// Delegate delegates the signer's TO1 to a validator.
func (m *msgServer) Delegate(ctx context.Context, req *types.MsgDelegate) (*types.MsgDelegateResponse, error) {
	k := m.k
	if !k.Enabled(ctx) {
		return nil, types.ErrDisabled
	}
	delegator, err := k.operatorAddress("delegator_address", req.DelegatorAddress)
	if err != nil {
		return nil, err
	}
	amount, err := operatorAmount(req.Amount)
	if err != nil {
		return nil, err
	}
	book, err := k.openValidator(ctx, "validator_address", req.ValidatorAddress)
	if err != nil {
		return nil, err
	}
	if err := k.bankKeeper.SendCoinsFromAccountToModule(ctx, delegator, types.ModuleName, operatorCoins(amount)); err != nil {
		return nil, err
	}
	issued, err := k.addDelegation(ctx, book, req.DelegatorAddress, amount)
	if err != nil {
		return nil, err
	}
	if err := emitOperatorEvent(ctx, &types.EventDelegated{
		DelegatorAddress: req.DelegatorAddress, ValidatorAddress: req.ValidatorAddress, Amount: req.Amount,
	}); err != nil {
		return nil, err
	}
	return &types.MsgDelegateResponse{Shares: issued.String(), Status: shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED}, nil
}

// Undelegate starts the unbonding of delegated TO1.
func (m *msgServer) Undelegate(ctx context.Context, req *types.MsgUndelegate) (*types.MsgUndelegateResponse, error) {
	k := m.k
	if !k.Enabled(ctx) {
		return nil, types.ErrDisabled
	}
	if _, err := k.operatorAddress("delegator_address", req.DelegatorAddress); err != nil {
		return nil, err
	}
	if _, err := k.operatorAddress("validator_address", req.ValidatorAddress); err != nil {
		return nil, err
	}
	amount, err := operatorAmount(req.Amount)
	if err != nil {
		return nil, err
	}
	params, err := k.Params.Get(ctx)
	if err != nil {
		return nil, err
	}
	row, err := k.unbondingRow(ctx, req.DelegatorAddress, req.ValidatorAddress)
	if err != nil {
		return nil, err
	}
	if len(row.Entries) >= maxOperatorEntries {
		return nil, types.ErrTooManyEntries.Wrapf("at most %d; withdraw the matured ones first", maxOperatorEntries)
	}
	book, _, err := k.loadValidator(ctx, req.ValidatorAddress)
	if err != nil {
		return nil, err
	}
	if err := k.takeDelegation(ctx, book, req.DelegatorAddress, amount, false); err != nil {
		return nil, err
	}
	entry, err := k.newEntry(ctx, amount, params.ValidatorUnbondDays)
	if err != nil {
		return nil, err
	}
	if err := k.saveUnbondings(ctx, row, append(append([]types.UnbondingEntry{}, row.Entries...), entry)); err != nil {
		return nil, err
	}
	if err := emitOperatorEvent(ctx, &types.EventUnbondRequested{
		OwnerAddress: req.DelegatorAddress, ValidatorAddress: req.ValidatorAddress,
		UnbondingId: entry.Id, Amount: req.Amount, MatureTime: entry.MatureTime,
	}); err != nil {
		return nil, err
	}
	return &types.MsgUndelegateResponse{UnbondingId: entry.Id, MatureTime: entry.MatureTime, Status: shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED}, nil
}

// Redelegate moves delegated TO1 to another validator. No coin moves; until the
// entry matures the amount still answers for the source validator.
func (m *msgServer) Redelegate(ctx context.Context, req *types.MsgRedelegate) (*types.MsgRedelegateResponse, error) {
	k := m.k
	if !k.Enabled(ctx) {
		return nil, types.ErrDisabled
	}
	if _, err := k.operatorAddress("delegator_address", req.DelegatorAddress); err != nil {
		return nil, err
	}
	if _, err := k.operatorAddress("source_validator_address", req.SourceValidatorAddress); err != nil {
		return nil, err
	}
	amount, err := operatorAmount(req.Amount)
	if err != nil {
		return nil, err
	}
	if req.SourceValidatorAddress == req.DestinationValidatorAddress {
		return nil, types.ErrOperatorInput.Wrap("source and destination are the same validator")
	}
	params, err := k.Params.Get(ctx)
	if err != nil {
		return nil, err
	}
	destination, err := k.openValidator(ctx, "destination_validator_address", req.DestinationValidatorAddress)
	if err != nil {
		return nil, err
	}
	now, err := operatorNow(ctx)
	if err != nil {
		return nil, err
	}
	carried, _, err := k.carriedRedelegations(ctx, req.DelegatorAddress, req.DestinationValidatorAddress, now)
	if err != nil {
		return nil, err
	}
	if len(carried) >= maxOperatorEntries {
		return nil, types.ErrTooManyEntries.Wrapf("at most %d redelegations into one delegation", maxOperatorEntries)
	}
	source, _, err := k.loadValidator(ctx, req.SourceValidatorAddress)
	if err != nil {
		return nil, err
	}
	if err := k.takeDelegation(ctx, source, req.DelegatorAddress, amount, true); err != nil {
		return nil, err
	}
	issued, err := k.addDelegation(ctx, destination, req.DelegatorAddress, amount)
	if err != nil {
		return nil, err
	}
	entry, err := k.newEntry(ctx, amount, params.ValidatorUnbondDays)
	if err != nil {
		return nil, err
	}
	if err := k.setRedelegation(ctx, types.RedelegationEntry{
		Id: entry.Id, DelegatorAddress: req.DelegatorAddress, SourceValidatorAddress: req.SourceValidatorAddress,
		DestinationValidatorAddress: req.DestinationValidatorAddress, Amount: entry.Amount,
		DestinationShares: issued.String(), StartTime: entry.StartTime, MatureTime: entry.MatureTime,
	}); err != nil {
		return nil, err
	}
	if err := emitOperatorEvent(ctx, &types.EventRedelegated{
		DelegatorAddress: req.DelegatorAddress, SourceValidatorAddress: req.SourceValidatorAddress,
		DestinationValidatorAddress: req.DestinationValidatorAddress, Amount: req.Amount, MatureTime: entry.MatureTime,
	}); err != nil {
		return nil, err
	}
	return &types.MsgRedelegateResponse{Shares: issued.String(), Status: shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, MatureTime: entry.MatureTime}, nil
}

// openValidator returns the book of a validator that takes delegations now.
func (k Keeper) openValidator(ctx context.Context, field, validator string) (*validatorBook, error) {
	if _, err := k.operatorAddress(field, validator); err != nil {
		return nil, err
	}
	book, _, err := k.loadValidator(ctx, validator)
	if err != nil {
		return nil, err
	}
	return book, k.takesDelegation(ctx, book)
}

// takesDelegation returns ErrValidatorUnavailable when a validator takes no new
// delegation: it is not in the consensus set, is jailed, has left or has closed it.
func (k Keeper) takesDelegation(ctx context.Context, book *validatorBook) error {
	name := book.row.ValidatorAddress
	address, err := k.operatorAddress("validator_address", name)
	if err != nil {
		return err
	}
	registered, err := k.consensusValidators()
	if err != nil {
		return err
	}
	validator, err := registered.GetValidator(ctx, sdk.ValAddress(address))
	switch {
	case errors.Is(err, stakingtypes.ErrNoValidatorFound):
		return types.ErrValidatorUnavailable.Wrapf("%s is not a validator", name)
	case err != nil:
		return err
	case validator.IsJailed():
		return types.ErrValidatorUnavailable.Wrapf("%s is jailed", name)
	case book.row.Exited:
		return types.ErrValidatorUnavailable.Wrapf("%s has left the validator set", name)
	case book.row.DelegationClosed:
		return types.ErrValidatorUnavailable.Wrapf("%s has closed delegation", name)
	}
	return nil
}

// SetDelegationClosed says whether the signing validator takes new delegations. Those
// it has stay, and leave as before.
func (m *msgServer) SetDelegationClosed(ctx context.Context, req *types.MsgSetDelegationClosed) (*types.MsgSetDelegationClosedResponse, error) {
	k := m.k
	if !k.Enabled(ctx) {
		return nil, types.ErrDisabled
	}
	if _, err := k.operatorAddress("validator_address", req.ValidatorAddress); err != nil {
		return nil, err
	}
	book, found, err := k.loadValidator(ctx, req.ValidatorAddress)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, types.ErrOperatorStake.Wrapf("%s has no validator stake", req.ValidatorAddress)
	}
	if book.row.DelegationClosed == req.Closed {
		return &types.MsgSetDelegationClosedResponse{Status: shared.MutationStatusV1_MUTATION_STATUS_V1_NOOP}, nil
	}
	book.row.DelegationClosed = req.Closed
	if err := k.saveValidator(ctx, book); err != nil {
		return nil, err
	}
	if err := emitOperatorEvent(ctx, &types.EventDelegationClosedSet{ValidatorAddress: req.ValidatorAddress, Closed: req.Closed}); err != nil {
		return nil, err
	}
	return &types.MsgSetDelegationClosedResponse{Status: shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED}, nil
}

// addDelegation books amount for the delegator, whose coins are already in the
// module account, and returns the new shares.
func (k Keeper) addDelegation(ctx context.Context, book *validatorBook, delegator string, amount uint64) (*big.Int, error) {
	params, err := k.Params.Get(ctx)
	if err != nil {
		return nil, err
	}
	self, err := book.self()
	if err != nil {
		return nil, err
	}
	total, err := sumUnits(book.delegated, amount)
	if err != nil {
		return nil, err
	}
	if limit := delegationCap(params, self); total > limit {
		return nil, types.ErrDelegationCap.Wrapf("%s would hold %d uto1 of at most %d", book.row.ValidatorAddress, total, limit)
	}
	issued, err := sharesForDeposit(amount, book.delegated, book.shares)
	if err != nil {
		return nil, err
	}
	held, err := k.delegationShares(ctx, delegator, book.row.ValidatorAddress)
	if err != nil {
		return nil, err
	}
	book.delegated, book.shares = total, new(big.Int).Add(book.shares, issued)
	if err := k.saveValidator(ctx, book); err != nil {
		return nil, err
	}
	return issued, k.saveDelegation(ctx, delegator, book.row.ValidatorAddress, held.Add(held, issued))
}

// takeDelegation takes amount out of a delegation and leaves the coins where they
// are. Shares that arrived by a redelegation which has not matured go last, the
// oldest first, and cannot be moved on.
func (k Keeper) takeDelegation(ctx context.Context, book *validatorBook, delegator string, amount uint64, move bool) error {
	validator := book.row.ValidatorAddress
	held, err := k.delegationShares(ctx, delegator, validator)
	if err != nil {
		return err
	}
	if value := sharesValue(held, book.delegated, book.shares); amount > value {
		return types.ErrOperatorStake.Wrapf("%d of %d uto1 delegated", amount, value)
	}
	now, err := operatorNow(ctx)
	if err != nil {
		return err
	}
	carried, locked, err := k.carriedRedelegations(ctx, delegator, validator, now)
	if err != nil {
		return err
	}
	usable := held
	if move {
		usable = new(big.Int).Sub(held, minShares(locked, held))
		if value := sharesValue(usable, book.delegated, book.shares); amount > value {
			return types.ErrRedelegationLocked.Wrapf("%d uto1 can be moved now", value)
		}
	}
	burn := sharesToBurn(amount, usable, book.delegated, book.shares)
	left := new(big.Int).Sub(held, burn)
	excess := locked.Sub(locked, left)
	for _, entry := range carried {
		if excess.Sign() <= 0 {
			break
		}
		shares, err := parseShares(entry.DestinationShares)
		if err != nil {
			return err
		}
		cut := minShares(shares, excess)
		entry.DestinationShares = new(big.Int).Sub(shares, cut).String()
		excess = new(big.Int).Sub(excess, cut)
		if err := k.setRedelegation(ctx, entry); err != nil {
			return err
		}
	}
	book.delegated, book.shares = book.delegated-amount, new(big.Int).Sub(book.shares, burn)
	if err := k.saveValidator(ctx, book); err != nil {
		return err
	}
	return k.saveDelegation(ctx, delegator, validator, left)
}

// SharesOn returns the delegator's shares in force on a UTC day: those it had when
// the day began.
func (k Keeper) SharesOn(ctx context.Context, delegator, validator sdk.AccAddress, day uint64) (string, error) {
	from, err := k.addressCodec.BytesToString(delegator)
	if err != nil {
		return "", err
	}
	to, err := k.addressCodec.BytesToString(validator)
	if err != nil {
		return "", err
	}
	return k.sharesOn(ctx, from, to, day)
}

func (s OperatorStore) sharesOn(ctx context.Context, from, to string, day uint64) (string, error) {
	shares := "0"
	err := s.DelegationCheckpoints.Walk(ctx, new(collections.Range[checkpointKey]).
		StartInclusive(collections.Join3(from, to, uint64(0))).EndInclusive(collections.Join3(from, to, day)).Descending(),
		func(_ checkpointKey, row types.DelegationCheckpoint) (bool, error) {
			shares = row.Shares
			return true, nil
		})
	return shares, err
}

// DelegationStarts lists every validator the address has or had shares of, with
// the first day of them that is still on record.
func (k Keeper) DelegationStarts(ctx context.Context, delegator sdk.AccAddress) ([]types.DelegationStart, error) {
	address, err := k.addressCodec.BytesToString(delegator)
	if err != nil {
		return nil, err
	}
	var starts []types.DelegationStart
	last := ""
	err = k.DelegationCheckpoints.Walk(ctx, collections.NewPrefixedTripleRange[string, string, uint64](address),
		func(key checkpointKey, row types.DelegationCheckpoint) (bool, error) {
			if key.K2() == last || row.Shares == "0" {
				return false, nil
			}
			last = key.K2()
			validator, err := k.addressCodec.StringToBytes(last)
			if err != nil {
				return true, err
			}
			starts = append(starts, types.DelegationStart{Validator: validator, FirstDay: key.K3()})
			return false, nil
		})
	return starts, err
}
