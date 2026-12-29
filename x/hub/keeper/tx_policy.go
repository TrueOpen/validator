package keeper

import (
	"context"
	"errors"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// TxPolicy returns the transaction policy in force; a chain that never set one
// has the zero policy, which is off.
func (k Keeper) TxPolicy(ctx context.Context) (types.TxPolicyState, error) {
	state, err := k.TxPolicyRecord.Get(ctx)
	if errors.Is(err, collections.ErrNotFound) {
		return types.TxPolicyState{}, nil
	}
	return state, err
}

func (m *msgServer) UpdateTxPolicy(ctx context.Context, req *types.MsgUpdateTxPolicy) (*types.MsgUpdateTxPolicyResponse, error) {
	if err := m.k.assertAuthority(req.GetAuthority()); err != nil {
		return nil, err
	}
	state, err := m.k.TxPolicy(ctx)
	if err != nil {
		return nil, err
	}
	if state.Version != req.ExpectedVersion {
		return nil, types.ErrExpectedVersionMismatch.Wrapf("the transaction policy is at version %d, not %d", state.Version, req.ExpectedVersion)
	}
	if err := req.Params.Validate(); err != nil {
		return nil, err
	}
	if err := state.Params.ValidateStep(req.Params); err != nil {
		return nil, err
	}
	next := types.TxPolicyState{Version: state.Version + 1, Params: req.Params}
	if err := m.k.TxPolicyRecord.Set(ctx, next); err != nil {
		return nil, err
	}
	return &types.MsgUpdateTxPolicyResponse{Version: next.Version, Status: shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED}, nil
}

func quotaKey(kind types.ProtocolQuotaBucketKind, holder string) collections.Pair[uint32, string] {
	return collections.Join(uint32(kind), holder)
}

func (k Keeper) protocolQuota(ctx context.Context, kind types.ProtocolQuotaBucketKind, holder string) (types.ProtocolQuotaState, error) {
	row, err := k.ProtocolQuota.Get(ctx, quotaKey(kind, holder))
	if errors.Is(err, collections.ErrNotFound) {
		return types.ProtocolQuotaState{BucketKind: kind, HolderAddress: holder}, nil
	}
	return row, err
}

func (k Keeper) setProtocolQuota(ctx context.Context, row types.ProtocolQuotaState, used, height uint64) error {
	row.UsedGas, row.UpdatedHeight = used, height
	if row.LastReserveHeight > height {
		row.LastReserveHeight = 0
	}
	if row.UsedGas == 0 && row.LastReserveHeight == 0 {
		return k.ProtocolQuota.Remove(ctx, quotaKey(row.BucketKind, row.HolderAddress))
	}
	return k.ProtocolQuota.Set(ctx, quotaKey(row.BucketKind, row.HolderAddress), row)
}

// ChargeProtocolQuota takes gas from an allowance at the height of ctx. It
// reports false, and changes nothing, when not enough is left.
func (k Keeper) ChargeProtocolQuota(ctx context.Context, params types.TxPolicyParamsV1, kind types.ProtocolQuotaBucketKind, holder string, gas uint64) (bool, error) {
	capacity, refill, _ := params.Quota(kind)
	row, err := k.protocolQuota(ctx, kind, holder)
	if err != nil {
		return false, err
	}
	height := sdkContextHeight(sdk.UnwrapSDKContext(ctx))
	used := row.UsedAt(height, capacity, refill)
	if used > capacity || gas > capacity-used {
		return false, nil
	}
	return true, k.setProtocolQuota(ctx, row, used+gas, height)
}

// UseGatewayReserve lets a gateway without allowance send one dispatch record
// now, unless it did so in the last few blocks.
func (k Keeper) UseGatewayReserve(ctx context.Context, params types.TxPolicyParamsV1, holder string) (bool, error) {
	kind := types.ProtocolQuotaBucketKind_PROTOCOL_QUOTA_BUCKET_KIND_GATEWAY
	row, err := k.protocolQuota(ctx, kind, holder)
	if err != nil {
		return false, err
	}
	height := sdkContextHeight(sdk.UnwrapSDKContext(ctx))
	if height < row.ReserveReadyAt(height, params.GatewayReserveIntervalBlocks) {
		return false, nil
	}
	used := row.UsedAt(height, params.GatewayQuotaGas, params.GatewayQuotaRefillBlocks)
	row.LastReserveHeight = height
	return true, k.setProtocolQuota(ctx, row, used, height)
}

// RefundProtocolQuota gives gas back to an allowance.
func (k Keeper) RefundProtocolQuota(ctx context.Context, params types.TxPolicyParamsV1, kind types.ProtocolQuotaBucketKind, holder string, gas uint64) error {
	row, err := k.protocolQuota(ctx, kind, holder)
	if err != nil {
		return err
	}
	if row.UpdatedHeight == 0 {
		return nil
	}
	capacity, refill, _ := params.Quota(kind)
	height := sdkContextHeight(sdk.UnwrapSDKContext(ctx))
	used := row.UsedAt(height, capacity, refill)
	return k.setProtocolQuota(ctx, row, used-min(used, gas), height)
}

// CreditUpheldChallenge returns the allowance a dispatch challenge took, once the
// challenge is upheld after its transaction. What that transaction took is not
// recorded, so it returns the most it can have been.
func (k Keeper) CreditUpheldChallenge(ctx context.Context, challenger string) error {
	policy, err := k.TxPolicy(ctx)
	if err != nil || !policy.Params.Enabled() {
		return err
	}
	holder, ok := k.ChallengeQuotaHolder(ctx, challenger)
	if !ok {
		return nil
	}
	return k.RefundProtocolQuota(ctx, policy.Params, types.ProtocolQuotaBucketKind_PROTOCOL_QUOTA_BUCKET_KIND_CHALLENGE, holder, policy.Params.MaxChallengeTxGas)
}

// ChallengeQuotaHolder returns the GPU node account behind a signer, given as the
// account itself or its current service address. The node must have the bond,
// bootstrap funds included, on which it can be given work.
func (k Keeper) ChallengeQuotaHolder(ctx context.Context, signer string) (string, bool) {
	bond, ok := k.cortexServiceBond(ctx, signer)
	if !ok {
		var exists bool
		var err error
		if bond, exists, err = k.loadServiceBond(ctx, signer); err != nil || !exists || !types.IsCandidateEligibleBondStatus(bond.Status) {
			return "", false
		}
	}
	params, err := k.Params.Get(ctx)
	if err != nil {
		return "", false
	}
	lowest, err := lowestWorkingBond(params, bond)
	if err != nil {
		return "", false
	}
	epoch := epochForHeight(sdkContextHeight(sdk.UnwrapSDKContext(ctx)), normalizedEpochLengthBlocks(params))
	effective, _, err := k.effectiveServiceBond(ctx, bond, epoch)
	if err != nil || effective == 0 || effective < lowest {
		return "", false
	}
	return bond.OperatorAddress, true
}

func (k Keeper) initTxPolicyGenesis(ctx context.Context, genesis types.GenesisState) error {
	if genesis.TxPolicy != nil {
		if err := k.TxPolicyRecord.Set(ctx, *genesis.TxPolicy); err != nil {
			return err
		}
	}
	for _, row := range genesis.ProtocolQuotas {
		if _, _, err := k.requireCanonicalAddress("holder_address", row.HolderAddress); err != nil {
			return err
		}
		if err := k.ProtocolQuota.Set(ctx, quotaKey(row.BucketKind, row.HolderAddress), row); err != nil {
			return err
		}
	}
	return nil
}

func (q queryServer) TxPolicy(ctx context.Context, _ *types.QueryTxPolicyRequest) (*types.QueryTxPolicyResponse, error) {
	state, err := q.k.TxPolicy(ctx)
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	return &types.QueryTxPolicyResponse{Policy: state, FeeDenom: q.k.GetHubParams(sdk.UnwrapSDKContext(ctx)).BusinessDenom}, nil
}

func (q queryServer) ProtocolQuota(ctx context.Context, req *types.QueryProtocolQuotaRequest) (*types.QueryProtocolQuotaResponse, error) {
	if req == nil || !types.IsQuotaBucket(req.BucketKind) {
		return nil, status.Error(codes.InvalidArgument, "bucket_kind is required")
	}
	_, holder, err := q.k.requireCanonicalAddress("holder_address", req.HolderAddress)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	policy, err := q.k.TxPolicy(ctx)
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	row, err := q.k.protocolQuota(ctx, req.BucketKind, holder)
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	capacity, refill, _ := policy.Params.Quota(req.BucketKind)
	height := sdkContextHeight(sdk.UnwrapSDKContext(ctx))
	response := &types.QueryProtocolQuotaResponse{CapacityGas: capacity, AvailableGas: capacity - min(capacity, row.UsedAt(height, capacity, refill))}
	// The next transaction runs in the next block.
	if ready := row.ReserveReadyAt(height, policy.Params.GatewayReserveIntervalBlocks); ready > height+1 {
		response.NextReserveHeight = ready
	}
	return response, nil
}
