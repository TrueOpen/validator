package keeper

import (
	"context"
	"errors"

	errorsmod "cosmossdk.io/errors"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/gogoproto/proto"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/stakebook/types"
)

const (
	applied = shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED
	noop    = shared.MutationStatusV1_MUTATION_STATUS_V1_NOOP
)

func emit(ctx context.Context, event proto.Message) error {
	return sdk.UnwrapSDKContext(ctx).EventManager().EmitTypedEvent(event)
}

// DepositRealStake posts the signer's own TO1 for one role.
func (m *msgServer) DepositRealStake(ctx context.Context, req *types.MsgDepositRealStake) (*types.MsgDepositRealStakeResponse, error) {
	if !m.k.Enabled(ctx) {
		return nil, types.ErrDisabled
	}
	depositor, err := m.k.address("depositor_address", req.DepositorAddress)
	if err != nil {
		return nil, err
	}
	if err := m.k.refuseCustody(ctx, "depositor_address", depositor); err != nil {
		return nil, err
	}
	amount, err := positiveAmount(req.Amount)
	if err != nil {
		return nil, err
	}
	if req.Role != types.StakeRole_STAKE_ROLE_CHANNEL && req.BeneficiaryAddress != "" {
		return nil, errorsmod.Wrap(types.ErrInvalidStakeRole, "beneficiary_address is allowed only for the CHANNEL role")
	}
	switch req.Role {
	case types.StakeRole_STAKE_ROLE_CHANNEL:
		return m.k.depositChannelStake(ctx, depositor, req.DepositorAddress, req.BeneficiaryAddress, amount)
	case types.StakeRole_STAKE_ROLE_VALIDATOR, types.StakeRole_STAKE_ROLE_GATEWAY:
		return m.k.depositOperatorStake(ctx, depositor, req.Role, amount)
	case types.StakeRole_STAKE_ROLE_GPU:
		// The hub module holds this stake and has no entry point for it yet.
		return nil, errorsmod.Wrap(types.ErrNotImplemented, "GPU deposits")
	default:
		return nil, errorsmod.Wrapf(types.ErrInvalidStakeRole, "role %d", req.Role)
	}
}

// RequestUnbond starts the unbonding of real stake.
func (m *msgServer) RequestUnbond(ctx context.Context, req *types.MsgRequestUnbond) (*types.MsgRequestUnbondResponse, error) {
	if !m.k.Enabled(ctx) {
		return nil, types.ErrDisabled
	}
	owner, err := m.k.address("owner_address", req.OwnerAddress)
	if err != nil {
		return nil, err
	}
	amount, err := positiveAmount(req.Amount)
	if err != nil {
		return nil, err
	}
	var id, matureTime uint64
	switch req.Role {
	case types.StakeRole_STAKE_ROLE_CHANNEL:
		id, matureTime, err = m.k.requestChannelUnbond(ctx, req.OwnerAddress, amount)
	case types.StakeRole_STAKE_ROLE_VALIDATOR, types.StakeRole_STAKE_ROLE_GATEWAY:
		id, matureTime, err = m.k.requestOperatorUnbond(ctx, owner, req.Role, amount)
	case types.StakeRole_STAKE_ROLE_GPU:
		err = errorsmod.Wrap(types.ErrInvalidStakeRole, "GPU stake is released with the hub module's messages")
	default:
		err = errorsmod.Wrapf(types.ErrInvalidStakeRole, "role %d", req.Role)
	}
	if err != nil {
		return nil, err
	}
	if err := emit(ctx, &types.EventUnbondRequested{
		OwnerAddress: req.OwnerAddress, Role: req.Role, UnbondingId: id, Amount: req.Amount, MatureTime: matureTime,
	}); err != nil {
		return nil, err
	}
	return &types.MsgRequestUnbondResponse{UnbondingId: id, MatureTime: matureTime, Status: applied}, nil
}

// WithdrawUnbonded pays every matured entry of the signer in one transfer.
func (m *msgServer) WithdrawUnbonded(ctx context.Context, req *types.MsgWithdrawUnbonded) (*types.MsgWithdrawUnbondedResponse, error) {
	if !m.k.Enabled(ctx) {
		return nil, types.ErrDisabled
	}
	owner, err := m.k.address("owner_address", req.OwnerAddress)
	if err != nil {
		return nil, err
	}
	amount, entries, err := m.k.withdrawChannelUnbonded(ctx, req.OwnerAddress)
	if err != nil {
		return nil, err
	}
	// Until the operator rules exist there is nothing of theirs to pay, and that
	// must not hold back a channel's money.
	operatorCtx, writeOperator := sdk.UnwrapSDKContext(ctx).CacheContext()
	operatorAmount, operatorEntries, err := m.k.withdrawOperatorUnbonded(operatorCtx, owner)
	switch {
	case err == nil:
		writeOperator()
	case errors.Is(err, types.ErrNotImplemented):
		operatorAmount, operatorEntries = 0, 0
	default:
		return nil, err
	}
	total, overflow := shared.CheckedAddUint64(amount, operatorAmount)
	if overflow {
		return nil, errorsmod.Wrap(types.ErrInvalidStakeAmount, "matured entries exceed uint64")
	}
	entries += operatorEntries
	if entries == 0 {
		return &types.MsgWithdrawUnbondedResponse{Amount: shared.NewAmount(0), Status: noop}, nil
	}
	if err := m.k.bankKeeper.SendCoinsFromModuleToAccount(ctx, types.ModuleName, owner, nativeCoins(total)); err != nil {
		return nil, err
	}
	source, err := m.k.stakeAccount()
	if err != nil {
		return nil, err
	}
	if err := emit(ctx, &types.EventUnbondedWithdrawn{
		OwnerAddress: req.OwnerAddress, Amount: shared.NewAmount(total), SourceAddress: source,
	}); err != nil {
		return nil, err
	}
	return &types.MsgWithdrawUnbondedResponse{Amount: shared.NewAmount(total), Entries: entries, Status: applied}, nil
}
