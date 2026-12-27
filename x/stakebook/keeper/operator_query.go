package keeper

import (
	"bytes"
	"context"
	"errors"
	"sort"

	"cosmossdk.io/collections"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/stakebook/types"
)

const (
	defaultOperatorPage = 50
	maxOperatorPage     = 200
)

func operatorPage(limit uint32) int {
	if limit == 0 {
		return defaultOperatorPage
	}
	return int(min(limit, maxOperatorPage))
}

func (q *queryServer) operatorAddress(field, value string) error {
	if _, err := q.k.operatorAddress(field, value); err != nil {
		return status.Error(codes.InvalidArgument, err.Error())
	}
	return nil
}

func (q *queryServer) validatorView(ctx context.Context, book *validatorBook, params types.StakebookParamsV1) (types.ValidatorView, error) {
	now, err := operatorNow(ctx)
	if err != nil {
		return types.ValidatorView{}, err
	}
	self, err := book.self()
	if err != nil {
		return types.ValidatorView{}, err
	}
	meets, err := q.k.validatorMeets(ctx, book)
	if err != nil {
		return types.ValidatorView{}, err
	}
	err = q.k.takesDelegation(ctx, book)
	if err != nil && !errors.Is(err, types.ErrValidatorUnavailable) {
		return types.ValidatorView{}, err
	}
	accepts := err == nil
	limit := delegationCap(params, self)
	remaining := uint64(0)
	if limit > book.delegated && accepts {
		remaining = limit - book.delegated
	}
	return types.ValidatorView{
		Stake: settledCommission(book.row, params, now), DelegationCap: shared.NewAmount(limit),
		DelegationRemaining: shared.NewAmount(remaining), MeetsThreshold: meets,
		AcceptsDelegation: accepts,
	}, nil
}

// Validators pages over the validators by address.
func (q *queryServer) Validators(ctx context.Context, req *types.QueryValidatorsRequest) (*types.QueryValidatorsResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "empty request")
	}
	from := new(collections.Range[string])
	if req.StartAfter != "" {
		if err := q.operatorAddress("start_after", req.StartAfter); err != nil {
			return nil, err
		}
		from = from.StartExclusive(req.StartAfter)
	}
	params, err := q.k.Params.Get(ctx)
	if err != nil {
		return nil, err
	}
	limit, page := operatorPage(req.Limit), &types.QueryValidatorsResponse{}
	err = q.k.ValidatorStakes.Walk(ctx, from, func(_ string, row types.ValidatorStake) (bool, error) {
		if len(page.Validators) == limit {
			page.Next = page.Validators[limit-1].Stake.ValidatorAddress
			return true, nil
		}
		book, err := parseValidator(row)
		if err != nil {
			return true, err
		}
		view, err := q.validatorView(ctx, book, params)
		page.Validators = append(page.Validators, view)
		return false, err
	})
	if err != nil {
		return nil, err
	}
	return page, nil
}

// Delegations pages over the validators the delegator has shares of or is leaving.
func (q *queryServer) Delegations(ctx context.Context, req *types.QueryDelegationsRequest) (*types.QueryDelegationsResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "empty request")
	}
	if err := q.operatorAddress("delegator_address", req.DelegatorAddress); err != nil {
		return nil, err
	}
	from := collections.NewPrefixedPairRange[string, string](req.DelegatorAddress)
	if req.StartAfter != "" {
		if err := q.operatorAddress("start_after", req.StartAfter); err != nil {
			return nil, err
		}
		from = from.StartExclusive(req.StartAfter)
	}
	limit := operatorPage(req.Limit)
	validators, err := q.delegatedValidators(ctx, from, limit+1)
	if err != nil {
		return nil, err
	}
	page := &types.QueryDelegationsResponse{}
	if len(validators) > limit {
		validators = validators[:limit]
		page.Next = validators[limit-1]
	}
	for _, validator := range validators {
		view, err := q.delegationView(ctx, req.DelegatorAddress, validator)
		if err != nil {
			return nil, err
		}
		page.Delegations = append(page.Delegations, view)
	}
	return page, nil
}

// delegatedValidators merges the delegations and the unbondings of one delegator
// in store order, which is the order of the address bytes.
func (q *queryServer) delegatedValidators(ctx context.Context, from *collections.PairRange[string, string], limit int) ([]string, error) {
	raw := map[string][]byte{}
	add := func(count *int, validator string) (bool, error) {
		address, err := q.k.addressCodec.StringToBytes(validator)
		raw[validator] = address
		*count++
		return *count == limit, err
	}
	bonded, leaving := 0, 0
	if err := q.k.Delegations.Walk(ctx, from, func(key delegationKey, _ types.Delegation) (bool, error) {
		return add(&bonded, key.K2())
	}); err != nil {
		return nil, err
	}
	if err := q.k.DelegationUnbondings.Walk(ctx, from, func(key delegationKey, _ types.DelegationUnbonding) (bool, error) {
		return add(&leaving, key.K2())
	}); err != nil {
		return nil, err
	}
	validators := make([]string, 0, len(raw))
	for validator := range raw {
		validators = append(validators, validator)
	}
	sort.Slice(validators, func(i, j int) bool { return bytes.Compare(raw[validators[i]], raw[validators[j]]) < 0 })
	return validators[:min(len(validators), limit)], nil
}

func (q *queryServer) delegationView(ctx context.Context, delegator, validator string) (types.DelegationView, error) {
	now, err := operatorNow(ctx)
	if err != nil {
		return types.DelegationView{}, err
	}
	shares, err := q.k.delegationShares(ctx, delegator, validator)
	if err != nil {
		return types.DelegationView{}, err
	}
	book, _, err := q.k.loadValidator(ctx, validator)
	if err != nil {
		return types.DelegationView{}, err
	}
	leaving, err := q.k.unbondingRow(ctx, delegator, validator)
	if err != nil {
		return types.DelegationView{}, err
	}
	redelegations, _, err := q.k.carriedRedelegations(ctx, delegator, validator, now)
	if err != nil {
		return types.DelegationView{}, err
	}
	return types.DelegationView{
		Delegation: types.Delegation{DelegatorAddress: delegator, ValidatorAddress: validator, Shares: shares.String()},
		Value:      shared.NewAmount(sharesValue(shares, book.delegated, book.shares)),
		Unbonding:  leaving.Entries, Redelegations: redelegations,
	}, nil
}

// DelegationCapacity returns how much more a validator can take.
func (q *queryServer) DelegationCapacity(ctx context.Context, req *types.QueryDelegationCapacityRequest) (*types.QueryDelegationCapacityResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "empty request")
	}
	if err := q.operatorAddress("validator_address", req.ValidatorAddress); err != nil {
		return nil, err
	}
	params, err := q.k.Params.Get(ctx)
	if err != nil {
		return nil, err
	}
	book, _, err := q.k.loadValidator(ctx, req.ValidatorAddress)
	if err != nil {
		return nil, err
	}
	view, err := q.validatorView(ctx, book, params)
	if err != nil {
		return nil, err
	}
	return &types.QueryDelegationCapacityResponse{
		Cap: view.DelegationCap, DelegatedTotal: book.row.DelegatedTotal, Remaining: view.DelegationRemaining,
	}, nil
}

// BondSlots returns both slots and the standard line of a gateway, a validator or a
// channel; a channel has no line. The stake of a GPU node and how its income is
// paid are kept by other modules.
func (q *queryServer) BondSlots(ctx context.Context, req *types.QueryBondSlotsRequest) (*types.QueryBondSlotsResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "empty request")
	}
	if err := q.operatorAddress("address", req.Address); err != nil {
		return nil, err
	}
	params, err := q.k.Params.Get(ctx)
	if err != nil {
		return nil, err
	}
	line, err := operatorThreshold(params)
	if err != nil {
		return nil, err
	}
	zero := shared.NewAmount(0)
	response := &types.QueryBondSlotsResponse{Real: zero, Bootstrap: zero, StandardLine: zero, Shortfall: zero}
	real := uint64(0)
	switch req.Role {
	case types.StakeRole_STAKE_ROLE_GATEWAY:
		book, err := q.k.loadGateway(ctx, req.Address)
		if err != nil {
			return nil, err
		}
		real, response.Real, response.Bootstrap = book.real, book.row.Real, book.row.Bootstrap
	case types.StakeRole_STAKE_ROLE_VALIDATOR:
		book, _, err := q.k.loadValidator(ctx, req.Address)
		if err != nil {
			return nil, err
		}
		real, response.Real, response.Bootstrap = book.real, book.row.SelfReal, book.row.SelfBootstrap
	case types.StakeRole_STAKE_ROLE_CHANNEL:
		found, err := q.k.ChannelStakes.Has(ctx, req.Address)
		if err != nil || !found {
			return response, err
		}
		stake, err := q.k.ChannelStakes.Get(ctx, req.Address)
		if err != nil {
			return nil, err
		}
		response.Real, response.Bootstrap = stake.Real, stake.Bootstrap
		return response, nil
	case types.StakeRole_STAKE_ROLE_GPU:
		return nil, status.Error(codes.Unimplemented, "the bond slots of a GPU node are not connected yet")
	default:
		return nil, status.Errorf(codes.InvalidArgument, "role %d", req.Role)
	}
	response.StandardLine = shared.NewAmount(line)
	if line > real {
		response.Shortfall = shared.NewAmount(line - real)
	}
	response.AutoCompoundBps, err = q.k.autoCompoundBps(ctx, req.Address, req.Role)
	return response, err
}

// GatewayStake returns one gateway's stake and the threshold for new orders.
func (q *queryServer) GatewayStake(ctx context.Context, req *types.QueryGatewayStakeRequest) (*types.QueryGatewayStakeResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "empty request")
	}
	if err := q.operatorAddress("gateway_address", req.GatewayAddress); err != nil {
		return nil, err
	}
	params, err := q.k.Params.Get(ctx)
	if err != nil {
		return nil, err
	}
	threshold, err := operatorThreshold(params)
	if err != nil {
		return nil, err
	}
	book, err := q.k.loadGateway(ctx, req.GatewayAddress)
	if err != nil {
		return nil, err
	}
	gateway, err := q.k.addressCodec.StringToBytes(req.GatewayAddress)
	if err != nil {
		return nil, err
	}
	meets, err := q.k.gatewayMeets(ctx, gateway, book)
	if err != nil {
		return nil, err
	}
	return &types.QueryGatewayStakeResponse{Stake: book.row, Threshold: shared.NewAmount(threshold), MeetsThreshold: meets}, nil
}

// addOperatorPositions appends the address's gateway and validator stakes and
// adds its delegations and all of their unbonding to the totals of the Positions
// query.
func (k Keeper) addOperatorPositions(ctx context.Context, address string, positions *types.QueryPositionsResponse) error {
	delegated, err := shared.ParseAmount(positions.DelegatedTotal)
	if err != nil {
		return err
	}
	unbonding, err := shared.ParseAmount(positions.UnbondingTotal)
	if err != nil {
		return err
	}
	everything := func(types.UnbondingEntry) bool { return true }
	addStake := func(role types.StakeRole, real, bootstrap shared.Amount, entries []types.UnbondingEntry) error {
		sum, err := entriesTotal(entries, everything)
		if err != nil {
			return err
		}
		positions.Stakes = append(positions.Stakes, types.StakePosition{Role: role, Real: real, Bootstrap: bootstrap, Unbonding: entries})
		unbonding, err = sumUnits(unbonding, sum)
		return err
	}
	if found, err := k.ValidatorStakes.Has(ctx, address); err != nil {
		return err
	} else if found {
		row, err := k.ValidatorStakes.Get(ctx, address)
		if err != nil {
			return err
		}
		if err := addStake(types.StakeRole_STAKE_ROLE_VALIDATOR, row.SelfReal, row.SelfBootstrap, row.Unbonding); err != nil {
			return err
		}
	}
	if found, err := k.GatewayStakes.Has(ctx, address); err != nil {
		return err
	} else if found {
		row, err := k.GatewayStakes.Get(ctx, address)
		if err != nil {
			return err
		}
		if err := addStake(types.StakeRole_STAKE_ROLE_GATEWAY, row.Real, row.Bootstrap, row.Unbonding); err != nil {
			return err
		}
	}
	if err := k.Delegations.Walk(ctx, collections.NewPrefixedPairRange[string, string](address), func(key delegationKey, row types.Delegation) (bool, error) {
		shares, err := parseShares(row.Shares)
		if err != nil {
			return true, err
		}
		book, _, err := k.loadValidator(ctx, key.K2())
		if err != nil {
			return true, err
		}
		delegated, err = sumUnits(delegated, sharesValue(shares, book.delegated, book.shares))
		return false, err
	}); err != nil {
		return err
	}
	if err := k.DelegationUnbondings.Walk(ctx, collections.NewPrefixedPairRange[string, string](address), func(_ delegationKey, row types.DelegationUnbonding) (bool, error) {
		sum, err := entriesTotal(row.Entries, everything)
		if err != nil {
			return true, err
		}
		unbonding, err = sumUnits(unbonding, sum)
		return false, err
	}); err != nil {
		return err
	}
	positions.DelegatedTotal, positions.UnbondingTotal = shared.NewAmount(delegated), shared.NewAmount(unbonding)
	return nil
}
