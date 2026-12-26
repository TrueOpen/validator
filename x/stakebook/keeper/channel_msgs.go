package keeper

import (
	"context"
	"errors"
	"fmt"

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

// WithdrawUnbonded pays every matured entry of the signer. The channel's and the
// operator's entries are paid apart, so that a stored row that cannot be handled
// holds back nothing but itself. The message fails only when nothing was paid.
func (m *msgServer) WithdrawUnbonded(ctx context.Context, req *types.MsgWithdrawUnbonded) (*types.MsgWithdrawUnbondedResponse, error) {
	if !m.k.Enabled(ctx) {
		return nil, types.ErrDisabled
	}
	owner, err := m.k.address("owner_address", req.OwnerAddress)
	if err != nil {
		return nil, err
	}
	total, entries, err := m.k.payUnbonded(ctx, owner, []unbondedSource{
		{"channel", func(ctx context.Context) (uint64, uint32, error) {
			return m.k.withdrawChannelUnbonded(ctx, req.OwnerAddress)
		}},
		{"operator", func(ctx context.Context) (uint64, uint32, error) {
			return m.k.withdrawOperatorUnbonded(ctx, owner)
		}},
	})
	if err != nil {
		return nil, err
	}
	if entries == 0 {
		return &types.MsgWithdrawUnbondedResponse{Amount: shared.NewAmount(0), Status: noop}, nil
	}
	account, err := m.k.stakeAccount()
	if err != nil {
		return nil, err
	}
	if err := emit(ctx, &types.EventUnbondedWithdrawn{
		OwnerAddress: req.OwnerAddress, Amount: shared.NewAmount(total), SourceAddress: account,
	}); err != nil {
		return nil, err
	}
	return &types.MsgWithdrawUnbondedResponse{Amount: shared.NewAmount(total), Entries: entries, Status: applied}, nil
}

// unbondedSource takes the matured entries of one kind of stake out of the store
// and returns their sum and number.
type unbondedSource struct {
	name     string
	withdraw func(context.Context) (uint64, uint32, error)
}

// payUnbonded pays each source on its own. A source that fails keeps its rows
// and is reported; it is an error only when no other source paid.
func (k Keeper) payUnbonded(ctx context.Context, owner sdk.AccAddress, sources []unbondedSource) (total uint64, entries uint32, err error) {
	var failed error
	for _, source := range sources {
		cacheCtx, write := sdk.UnwrapSDKContext(ctx).CacheContext()
		amount, count, err := source.withdraw(cacheCtx)
		if errors.Is(err, types.ErrNotImplemented) || (err == nil && count == 0) {
			continue
		}
		sum, overflow := shared.CheckedAddUint64(total, amount)
		if err == nil && overflow {
			err = errorsmod.Wrap(types.ErrInvalidStakeAmount, "matured entries exceed uint64")
		}
		if err == nil {
			err = k.bankKeeper.SendCoinsFromModuleToAccount(cacheCtx, types.ModuleName, owner, nativeCoins(amount))
		}
		if err != nil {
			reportChannelRow(ctx, "withdraw unbonded", source.name+"/"+owner.String(), err)
			failed = errors.Join(failed, fmt.Errorf("%s: %w", source.name, err))
			continue
		}
		write()
		total, entries = sum, entries+count
	}
	if entries == 0 {
		return 0, 0, failed
	}
	return total, entries, nil
}
