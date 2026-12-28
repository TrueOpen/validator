package keeper

import (
	"context"
	"errors"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/stakebook/types"
)

// The gateway and validator half of the shared stake messages. The message
// server checks the switch, the address and the amount before it calls in.

// depositOperatorStake takes the coins, books them for a VALIDATOR or GATEWAY
// and emits EventRealStakeDeposited.
func (k Keeper) depositOperatorStake(ctx context.Context, depositor sdk.AccAddress, role types.StakeRole, amount uint64) (*types.MsgDepositRealStakeResponse, error) {
	address, err := k.addressCodec.BytesToString(depositor)
	if err != nil {
		return nil, err
	}
	if err := k.requireRegistered(ctx, depositor, role); err != nil {
		return nil, err
	}
	bootstrap, err := k.operatorBootstrapHeld(ctx, address, role)
	if err != nil {
		return nil, err
	}
	replaced := uint64(0)
	if bootstrap > 0 {
		book, err := k.operatorBootstrap()
		if err != nil {
			return nil, err
		}
		if replaced, err = book.ReplaceBootstrapByDeposit(ctx, depositor, uint32(role), amount); err != nil {
			return nil, err
		}
	}
	if err := k.bankKeeper.SendCoinsFromAccountToModule(ctx, depositor, types.ModuleName, operatorCoins(amount)); err != nil {
		return nil, err
	}
	real, bootstrap, err := k.addOperatorStake(ctx, address, role, amount)
	if err != nil {
		return nil, err
	}
	custody, err := k.addressCodec.BytesToString(k.authKeeper.GetModuleAddress(types.ModuleName))
	if err != nil {
		return nil, err
	}
	if err := emitOperatorEvent(ctx, &types.EventRealStakeDeposited{
		DepositorAddress: address, HolderAddress: address, Role: role,
		Amount: shared.NewAmount(amount), DestinationAddress: custody,
	}); err != nil {
		return nil, err
	}
	return &types.MsgDepositRealStakeResponse{
		Real: shared.NewAmount(real), Bootstrap: shared.NewAmount(bootstrap), BootstrapReplaced: shared.NewAmount(replaced),
		Status: shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED,
	}, nil
}

// requireRegistered refuses an address that is not registered in the role: a gateway
// or a GPU node with the hub, a validator in the consensus set. An operator registers
// before it gets stake, its own or lent. A channel does not register.
func (k Keeper) requireRegistered(ctx context.Context, operator sdk.AccAddress, role types.StakeRole) error {
	var known bool
	var err error
	switch role {
	case types.StakeRole_STAKE_ROLE_CHANNEL:
		return nil
	case types.StakeRole_STAKE_ROLE_VALIDATOR:
		validators, linkErr := k.consensusValidators()
		if linkErr != nil {
			return linkErr
		}
		_, err = validators.GetValidator(ctx, sdk.ValAddress(operator))
		if known = err == nil; errors.Is(err, stakingtypes.ErrNoValidatorFound) {
			err = nil
		}
	default:
		registry, ok := k.hubKeeper.(types.OperatorRegistry)
		if !ok {
			return types.ErrNotImplemented.Wrap("the registry of the operators")
		}
		if role == types.StakeRole_STAKE_ROLE_GATEWAY {
			known, err = registry.IsGateway(ctx, operator)
		} else {
			known, err = registry.IsGPUNode(ctx, operator)
		}
	}
	if err == nil && !known {
		return types.ErrNotRegistered.Wrapf("%s is not registered as %s", operator, role)
	}
	return err
}

func (k Keeper) operatorBootstrapHeld(ctx context.Context, address string, role types.StakeRole) (uint64, error) {
	switch role {
	case types.StakeRole_STAKE_ROLE_GATEWAY:
		book, err := k.loadGateway(ctx, address)
		return book.bootstrap, err
	case types.StakeRole_STAKE_ROLE_VALIDATOR:
		book, _, err := k.loadValidator(ctx, address)
		if err != nil {
			return 0, err
		}
		if book.row.Exited {
			return 0, types.ErrValidatorUnavailable.Wrapf("%s has left the validator set", address)
		}
		return book.bootstrap, nil
	}
	return 0, types.ErrOperatorInput.Wrapf("role %d has no operator stake", role)
}

// addOperatorStake books coins that are already in the module account and
// returns the stake after it.
func (k Keeper) addOperatorStake(ctx context.Context, address string, role types.StakeRole, amount uint64) (real, bootstrap uint64, err error) {
	if role == types.StakeRole_STAKE_ROLE_GATEWAY {
		book, err := k.loadGateway(ctx, address)
		if err != nil {
			return 0, 0, err
		}
		if book.real, err = sumUnits(book.real, amount); err != nil {
			return 0, 0, err
		}
		return book.real, book.bootstrap, k.saveGateway(ctx, book)
	}
	book, _, err := k.loadValidator(ctx, address)
	if err != nil {
		return 0, 0, err
	}
	if book.real, err = sumUnits(book.real, amount); err != nil {
		return 0, 0, err
	}
	return book.real, book.bootstrap, k.saveValidator(ctx, book)
}

// requestOperatorUnbond makes one unbonding entry. The caller emits
// EventUnbondRequested. It is open at any time: a validator below the threshold
// earns nothing but stays in the consensus set, and a gateway below it gets no
// new order. Only an operator that kept an earlier, lower threshold cannot take
// out a part (operator_floor.go).
func (k Keeper) requestOperatorUnbond(ctx context.Context, owner sdk.AccAddress, role types.StakeRole, amount uint64) (id, matureTime uint64, err error) {
	address, err := k.addressCodec.BytesToString(owner)
	if err != nil {
		return 0, 0, err
	}
	params, err := k.Params.Get(ctx)
	if err != nil {
		return 0, 0, err
	}
	leave := func(real uint64, entries []types.UnbondingEntry, days uint32) (types.UnbondingEntry, error) {
		if amount > real {
			return types.UnbondingEntry{}, types.ErrOperatorStake.Wrapf("%d of %d uto1 of real stake", amount, real)
		}
		if len(entries) >= maxOperatorEntries {
			return types.UnbondingEntry{}, types.ErrTooManyEntries.Wrapf("at most %d; withdraw the matured ones first", maxOperatorEntries)
		}
		return k.newEntry(ctx, amount, days)
	}
	switch role {
	case types.StakeRole_STAKE_ROLE_GATEWAY:
		book, err := k.loadGateway(ctx, address)
		if err != nil {
			return 0, 0, err
		}
		entry, err := leave(book.real, book.row.Unbonding, params.GatewayUnbondDays)
		if err != nil {
			return 0, 0, err
		}
		if err := k.leaveFloor(ctx, address, role, book.real, book.real-amount, book.bootstrap); err != nil {
			return 0, 0, err
		}
		book.real -= amount
		book.row.Unbonding = append(book.row.Unbonding, entry)
		return entry.Id, entry.MatureTime, k.saveGateway(ctx, book)
	case types.StakeRole_STAKE_ROLE_VALIDATOR:
		book, _, err := k.loadValidator(ctx, address)
		if err != nil {
			return 0, 0, err
		}
		entry, err := leave(book.real, book.row.Unbonding, params.ValidatorUnbondDays)
		if err != nil {
			return 0, 0, err
		}
		if err := k.leaveFloor(ctx, address, role, book.real, book.real-amount, book.bootstrap); err != nil {
			return 0, 0, err
		}
		book.real -= amount
		book.row.Unbonding = append(book.row.Unbonding, entry)
		return entry.Id, entry.MatureTime, k.saveValidator(ctx, book)
	}
	return 0, 0, types.ErrOperatorInput.Wrapf("role %d has no operator stake", role)
}

// withdrawOperatorUnbonded removes the owner's matured gateway, validator and
// delegation entries and returns their sum. It moves no coins and emits no
// event; the caller pays everything in one transfer. Entries that must wait are
// left out and are no error: those of a gateway with an unfinished order that it
// accepted before the entry matured, and those a slash that is still being applied
// has yet to reach. A row that cannot be handled is reported and does not hold
// up the others.
func (k Keeper) withdrawOperatorUnbonded(ctx context.Context, owner sdk.AccAddress) (amount uint64, entries uint32, err error) {
	address, err := k.addressCodec.BytesToString(owner)
	if err != nil {
		return 0, 0, err
	}
	now, err := operatorNow(ctx)
	if err != nil {
		return 0, 0, err
	}
	// take pays the due entries of one row and saves the others.
	take := func(name string, row func(ctx context.Context) (all []types.UnbondingEntry, due func(types.UnbondingEntry) bool, save func(kept []types.UnbondingEntry) error, err error)) {
		// No recover here: a transaction that runs out of gas must fail.
		cacheCtx, write := sdk.UnwrapSDKContext(ctx).CacheContext()
		all, due, save, err := row(cacheCtx)
		if err == nil {
			var sum uint64
			var kept []types.UnbondingEntry
			for _, entry := range all {
				if entry.MatureTime > now || !due(entry) {
					kept = append(kept, entry)
				}
			}
			if len(kept) == len(all) {
				return
			}
			if sum, err = entriesTotal(all, func(entry types.UnbondingEntry) bool { return entry.MatureTime <= now && due(entry) }); err == nil {
				sum, err = sumUnits(amount, sum)
			}
			if err == nil {
				err = save(kept)
			}
			if err == nil {
				write()
				amount = sum
				entries += uint32(len(all) - len(kept))
				return
			}
		}
		reportSkipped(ctx, "withdraw unbonded stake", name, err)
	}

	take("gateway/"+address, func(ctx context.Context) ([]types.UnbondingEntry, func(types.UnbondingEntry) bool, func([]types.UnbondingEntry) error, error) {
		book, err := k.loadGateway(ctx, address)
		free := map[uint64]bool{} // only looked up by id
		for _, entry := range book.row.Unbonding {
			free[entry.Id] = entry.MatureTime <= now && k.gatewayFinished(ctx, owner, entry.MatureTime)
		}
		return book.row.Unbonding, func(entry types.UnbondingEntry) bool { return free[entry.Id] },
			func(kept []types.UnbondingEntry) error {
				book.row.Unbonding = kept
				return k.saveGateway(ctx, book)
			}, err
	})
	take("validator/"+address, func(ctx context.Context) ([]types.UnbondingEntry, func(types.UnbondingEntry) bool, func([]types.UnbondingEntry) error, error) {
		book, _, err := k.loadValidator(ctx, address)
		if err != nil {
			return nil, nil, nil, err
		}
		return book.row.Unbonding, func(types.UnbondingEntry) bool { return true },
			func(kept []types.UnbondingEntry) error {
				book.row.Unbonding = kept
				return k.saveValidator(ctx, book)
			}, nil
	})

	iter, err := k.DelegationUnbondings.Iterate(ctx, collections.NewPrefixedPairRange[string, string](address))
	if err != nil {
		return 0, 0, err
	}
	keys, err := iter.Keys()
	if err != nil {
		return 0, 0, err
	}
	for _, key := range keys {
		take("delegation/"+address+"/"+key.K2(), func(ctx context.Context) ([]types.UnbondingEntry, func(types.UnbondingEntry) bool, func([]types.UnbondingEntry) error, error) {
			row, err := k.DelegationUnbondings.Get(ctx, key)
			if err != nil {
				return nil, nil, nil, err
			}
			held, err := k.heldBySlash(ctx, address, key.K2())
			return row.Entries, func(entry types.UnbondingEntry) bool { return !held(entry) },
				func(kept []types.UnbondingEntry) error { return k.saveUnbondings(ctx, row, kept) }, err
		})
	}
	return amount, entries, nil
}

// heldBySlash tells which unbonding entries of one delegation a slash that is
// still being applied may charge: one of this validator, or one of a validator
// the delegator came from, whose part may by now be in these entries.
func (k Keeper) heldBySlash(ctx context.Context, delegator, validator string) (func(types.UnbondingEntry) bool, error) {
	none := func(types.UnbondingEntry) bool { return false }
	if pending, err := k.anySlashJob(ctx); err != nil || !pending {
		return none, err
	}
	own, pending, err := k.slashJobOf(ctx, validator)
	if err != nil {
		return none, err
	}
	iter, err := k.RedelegationsByDest.Iterate(ctx, collections.NewSuperPrefixedTripleRange[string, string, uint64](delegator, validator))
	if err != nil {
		return none, err
	}
	keys, err := iter.Keys()
	if err != nil {
		return none, err
	}
	type claim struct{ after, slashTime uint64 }
	var claims []claim
	for _, key := range keys {
		moved, err := k.Redelegations.Get(ctx, key.K3())
		if unreadable(err) {
			continue // no slash can follow it
		}
		if err != nil {
			return none, err
		}
		job, found, err := k.slashJobOf(ctx, moved.SourceValidatorAddress)
		if err != nil {
			return none, err
		}
		if found && job.reaches(moved.Id, moved.StartTime, moved.MatureTime) {
			claims = append(claims, claim{moved.Id, job.SlashTime})
		}
	}
	return func(entry types.UnbondingEntry) bool {
		if pending && own.reaches(entry.Id, entry.StartTime, entry.MatureTime) {
			return true
		}
		for _, claim := range claims {
			if entry.Id > claim.after && entry.MatureTime > claim.slashTime {
				return true
			}
		}
		return false
	}, nil
}

// gatewayFinished reports that every order the gateway accepted before the given
// time is final. Later orders do not count, so a gateway that never stops waits
// one order lifetime at most. When nobody can tell, its matured entries wait.
func (k Keeper) gatewayFinished(ctx context.Context, gateway sdk.AccAddress, acceptedBefore uint64) bool {
	err := error(types.ErrNotImplemented)
	if orders, ok := k.hubKeeper.(types.GatewayOrderView); ok {
		var open bool
		if open, err = orders.HasOpenGatewayOrders(ctx, gateway, acceptedBefore); err == nil {
			return !open
		}
	}
	sdk.UnwrapSDKContext(ctx).Logger().Error("gateway stake kept: its open orders are unknown", "module", types.ModuleName, "gateway", gateway.String(), "err", err)
	return false
}

// GatewayMayDispatch reports whether the gateway's own stake, with the bootstrap
// funds that have not expired, is at or above the threshold for new orders. A
// gateway that needs expired funds gets no new order, so its open ones run out and
// the funds can be taken back. A chain without the native token has no such rule.
func (k Keeper) GatewayMayDispatch(ctx context.Context, gateway sdk.AccAddress) (bool, error) {
	if !k.Enabled(ctx) {
		return true, nil
	}
	address, err := k.addressCodec.BytesToString(gateway)
	if err != nil {
		return false, err
	}
	book, err := k.loadGateway(ctx, address)
	if err != nil {
		return false, err
	}
	return k.gatewayMeets(ctx, gateway, book)
}

// usableBootstrap is the part of the held bootstrap funds that has not expired.
func (k Keeper) usableBootstrap(ctx context.Context, holder sdk.AccAddress, role types.StakeRole, held uint64) (uint64, error) {
	if held == 0 {
		return 0, nil
	}
	funds, err := k.operatorBootstrap()
	if err != nil {
		return 0, err
	}
	return funds.UsableBootstrapOf(ctx, holder, uint32(role))
}

func (k Keeper) gatewayMeets(ctx context.Context, gateway sdk.AccAddress, book gatewayBook) (bool, error) {
	usable, err := k.usableBootstrap(ctx, gateway, types.StakeRole_STAKE_ROLE_GATEWAY, book.bootstrap)
	if err != nil {
		return false, err
	}
	return k.meetsThreshold(ctx, book.row.GatewayAddress, types.StakeRole_STAKE_ROLE_GATEWAY, book.real, usable)
}

// SetAutoCompound sets the part of matured rewards the signer keeps as stake.
func (m *msgServer) SetAutoCompound(ctx context.Context, req *types.MsgSetAutoCompound) (*types.MsgSetAutoCompoundResponse, error) {
	if !m.k.Enabled(ctx) {
		return nil, types.ErrDisabled
	}
	if _, err := m.k.operatorAddress("owner_address", req.OwnerAddress); err != nil {
		return nil, err
	}
	if !earnsRewards(req.Role) {
		return nil, types.ErrOperatorInput.Wrapf("role %d earns no rewards", req.Role)
	}
	if uint64(req.AutoCompoundBps) > operatorBasisPoints {
		return nil, types.ErrOperatorInput.Wrapf("auto_compound_bps must not exceed %d", operatorBasisPoints)
	}
	current, err := m.k.autoCompoundBps(ctx, req.OwnerAddress, req.Role)
	if err != nil {
		return nil, err
	}
	if current == req.AutoCompoundBps {
		return &types.MsgSetAutoCompoundResponse{Status: shared.MutationStatusV1_MUTATION_STATUS_V1_NOOP}, nil
	}
	key := collections.Join(req.OwnerAddress, uint32(req.Role))
	if req.AutoCompoundBps == 0 {
		err = m.k.AutoCompoundSettings.Remove(ctx, key)
	} else {
		err = m.k.AutoCompoundSettings.Set(ctx, key, types.AutoCompoundSetting{Address: req.OwnerAddress, Role: req.Role, AutoCompoundBps: req.AutoCompoundBps})
	}
	if err != nil {
		return nil, err
	}
	return &types.MsgSetAutoCompoundResponse{Status: shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED}, nil
}

func earnsRewards(role types.StakeRole) bool {
	switch role {
	case types.StakeRole_STAKE_ROLE_GPU, types.StakeRole_STAKE_ROLE_VALIDATOR, types.StakeRole_STAKE_ROLE_GATEWAY:
		return true
	}
	return false
}

func (k Keeper) autoCompoundBps(ctx context.Context, address string, role types.StakeRole) (uint32, error) {
	setting, err := k.AutoCompoundSettings.Get(ctx, collections.Join(address, uint32(role)))
	if errors.Is(err, collections.ErrNotFound) {
		return 0, nil
	}
	return setting.AutoCompoundBps, err
}

// CompoundReward turns the part of a matured reward the holder chose to keep into
// its own stake and returns that part, 0 without a setting. The coins come from
// sourceModule. An error means that nothing changed; the caller must confine it
// to this holder. A validator that left takes no new stake.
func (k Keeper) CompoundReward(ctx context.Context, sourceModule string, holder sdk.AccAddress, role uint32, amount uint64) (uint64, error) {
	if !k.Enabled(ctx) {
		return 0, types.ErrDisabled
	}
	if role > uint32(types.StakeRole_STAKE_ROLE_CHANNEL) || !earnsRewards(types.StakeRole(role)) {
		return 0, types.ErrOperatorInput.Wrapf("role %d earns no rewards", role)
	}
	address, err := k.addressCodec.BytesToString(holder)
	if err != nil {
		return 0, err
	}
	bps, err := k.autoCompoundBps(ctx, address, types.StakeRole(role))
	if err != nil {
		return 0, err
	}
	part := shareOfTotal(amount, uint64(bps), operatorBasisPoints)
	if part == 0 {
		return 0, nil
	}
	if types.StakeRole(role) == types.StakeRole_STAKE_ROLE_VALIDATOR {
		if book, _, err := k.loadValidator(ctx, address); err != nil || book.row.Exited {
			return 0, err
		}
	}
	cacheCtx, write := sdk.UnwrapSDKContext(ctx).CacheContext()
	if types.StakeRole(role) == types.StakeRole_STAKE_ROLE_GPU {
		hub, ok := k.hubKeeper.(serviceBondCreditor)
		if !ok {
			return 0, types.ErrNotImplemented.Wrap("credit of a service bond")
		}
		err = hub.CreditServiceBond(cacheCtx, holder, part, sourceModule)
	} else if err = k.bankKeeper.SendCoinsFromModuleToModule(cacheCtx, sourceModule, types.ModuleName, operatorCoins(part)); err == nil {
		_, _, err = k.addOperatorStake(cacheCtx, address, types.StakeRole(role), part)
	}
	if err != nil {
		return 0, err
	}
	write()
	return part, nil
}
