package keeper

import (
	"context"
	"errors"

	"cosmossdk.io/collections"
	errorsmod "cosmossdk.io/errors"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/emission/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

func (m *msgServer) ClaimVested(ctx context.Context, req *types.MsgClaimVested) (*types.MsgClaimVestedResponse, error) {
	beneficiary, err := m.k.vestingMsgAddress("beneficiary_address", req.BeneficiaryAddress)
	if err != nil {
		return nil, err
	}
	amount, err := m.k.ClaimVestedFor(ctx, beneficiary, req.GrantId)
	if err != nil {
		return nil, err
	}
	grant, err := m.k.VestingGrants.Get(ctx, req.GrantId)
	if err != nil {
		return nil, err
	}
	return &types.MsgClaimVestedResponse{
		Amount: shared.NewAmount(amount), Released: grant.Released, Status: vestingStatus(amount != 0),
	}, nil
}

func (m *msgServer) ProposeBeneficiary(ctx context.Context, req *types.MsgProposeBeneficiary) (*types.MsgProposeBeneficiaryResponse, error) {
	if !m.k.Enabled(ctx) {
		return nil, types.ErrDisabled
	}
	before, err := m.k.beneficiaryChange(ctx, req.GrantId)
	if err != nil {
		return nil, err
	}
	beneficiary, err := m.k.vestingMsgAddress("beneficiary_address", req.BeneficiaryAddress)
	if err != nil {
		return nil, err
	}
	next, err := m.k.vestingMsgAddress("new_beneficiary_address", req.NewBeneficiaryAddress)
	if err != nil {
		return nil, err
	}
	if err := m.k.ProposeBeneficiaryFor(ctx, beneficiary, req.GrantId, next); err != nil {
		return nil, err
	}
	after, err := m.k.beneficiaryChange(ctx, req.GrantId)
	if err != nil {
		return nil, err
	}
	return &types.MsgProposeBeneficiaryResponse{
		Status: vestingStatus(before != after),
	}, nil
}

func (m *msgServer) AcceptBeneficiary(ctx context.Context, req *types.MsgAcceptBeneficiary) (*types.MsgAcceptBeneficiaryResponse, error) {
	next, err := m.k.vestingMsgAddress("new_beneficiary_address", req.NewBeneficiaryAddress)
	if err != nil {
		return nil, err
	}
	if err := m.k.AcceptBeneficiaryFor(ctx, next, req.GrantId); err != nil {
		return nil, err
	}
	return &types.MsgAcceptBeneficiaryResponse{Status: vestingStatus(true)}, nil
}

// VestingGrants needs no pagination: grants are only created at genesis.
func (q *queryServer) VestingGrants(ctx context.Context, req *types.QueryVestingGrantsRequest) (*types.QueryVestingGrantsResponse, error) {
	now := sdk.UnwrapSDKContext(ctx).BlockTime().Unix()
	res := &types.QueryVestingGrantsResponse{Grants: []types.VestingGrantView{}}
	add := func(grant types.VestingGrant) error {
		change, err := q.k.beneficiaryChange(ctx, grant.Id)
		if err != nil {
			return err
		}
		if change.expiry <= uint64(now) {
			grant.PendingBeneficiaryAddress = "" // expired, nobody can accept it
		}
		view, err := vestingGrantView(grant, now)
		res.Grants = append(res.Grants, view)
		return err
	}
	if req == nil || req.BeneficiaryAddress == "" {
		err := q.k.VestingGrants.Walk(ctx, nil, func(_ uint64, grant types.VestingGrant) (bool, error) {
			return false, add(grant)
		})
		if err != nil {
			return nil, err
		}
		return res, nil
	}
	beneficiary, err := q.k.vestingMsgAddress("beneficiary_address", req.BeneficiaryAddress)
	if err != nil {
		return nil, err
	}
	err = q.k.VestingByBeneficiary.Walk(ctx, collections.NewPrefixedPairRange[[]byte, uint64](beneficiary),
		func(key collections.Pair[[]byte, uint64]) (bool, error) {
			grant, err := q.k.VestingGrants.Get(ctx, key.K2())
			if err != nil {
				return true, err
			}
			return false, add(grant)
		})
	if err != nil {
		return nil, err
	}
	return res, nil
}

// vestingGrantView splits the total into released, claimable and locked.
func vestingGrantView(grant types.VestingGrant, nowUnix int64) (types.VestingGrantView, error) {
	terms, released, err := grant.Schedule()
	if err != nil {
		return types.VestingGrantView{}, err
	}
	claimable, err := terms.Claimable(released, nowUnix)
	if err != nil {
		return types.VestingGrantView{}, err
	}
	return types.VestingGrantView{
		Grant: grant, Claimable: shared.NewAmount(claimable), Locked: shared.NewAmount(terms.Total - released - claimable),
		NextReleaseTime: uint64(terms.NextReleaseUnix(nowUnix)),
	}, nil
}

// beneficiaryChange is one pending proposal, empty when there is none.
type beneficiaryChange struct {
	next              string
	effective, expiry uint64
}

func (k Keeper) beneficiaryChange(ctx context.Context, grantID uint64) (beneficiaryChange, error) {
	times, err := k.BeneficiaryChanges.Get(ctx, grantID)
	if errors.Is(err, collections.ErrNotFound) {
		return beneficiaryChange{}, nil
	}
	if err != nil {
		return beneficiaryChange{}, err
	}
	grant, err := k.VestingGrants.Get(ctx, grantID)
	if err != nil {
		return beneficiaryChange{}, err
	}
	return beneficiaryChange{next: grant.PendingBeneficiaryAddress, effective: times.K1(), expiry: times.K2()}, nil
}

func (k Keeper) vestingMsgAddress(field, value string) (sdk.AccAddress, error) {
	raw, err := k.addressCodec.StringToBytes(value)
	if err != nil {
		return nil, errorsmod.Wrapf(types.ErrInvalidBeneficiary, "%s: %s", field, err)
	}
	return raw, nil
}

func vestingStatus(applied bool) shared.MutationStatusV1 {
	if applied {
		return shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED
	}
	return shared.MutationStatusV1_MUTATION_STATUS_V1_NOOP
}
