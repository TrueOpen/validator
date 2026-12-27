package keeper

import (
	"bytes"
	"context"

	errorsmod "cosmossdk.io/errors"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/shared/modulekit"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/stakebook/types"
)

// protocolFeeParts reads gateway_fee_bps and validator_fee_bps of the task
// module's current TaskFeeParamsV1. The application adds it to the hub keeper it
// passes in, because this module has no task keeper.
type protocolFeeParts interface {
	ProtocolFeeParts(ctx context.Context) (gatewayBps, validatorBps uint32, err error)
}

// UpdateStakebookParams applies one governed parameter version. Unbonding
// entries keep the mature time they were made with.
func (m *msgServer) UpdateStakebookParams(ctx context.Context, req *types.MsgUpdateStakebookParams) (*types.MsgUpdateStakebookParamsResponse, error) {
	if !m.k.Enabled(ctx) {
		return nil, types.ErrDisabled
	}
	authority, err := m.k.addressCodec.StringToBytes(req.Authority)
	if err != nil || !bytes.Equal(authority, m.k.authority) {
		return nil, errorsmod.Wrap(types.ErrInvalidAuthority, "authority does not match the stakebook authority")
	}
	if err := req.Params.Validate(); err != nil {
		return nil, errorsmod.Wrap(types.ErrInvalidParams, err.Error())
	}
	if err := modulekit.ValidateAmounts(req.Params); err != nil {
		return nil, errorsmod.Wrap(types.ErrInvalidParams, err.Error())
	}
	current, err := m.k.Params.Get(ctx)
	if err != nil {
		return nil, err
	}
	meta, err := m.k.ParamsMeta.Get(ctx)
	if err != nil {
		return nil, err
	}
	if req.ExpectedVersion != meta.ParamsVersion {
		return nil, errorsmod.Wrapf(types.ErrParamsVersionMismatch, "expected_version %d, current version %d", req.ExpectedVersion, meta.ParamsVersion)
	}
	if err := m.k.checkProtocolFeeParts(ctx, current, req.Params); err != nil {
		return nil, err
	}
	if req.Params.BootstrapOperatorAddress != current.BootstrapOperatorAddress {
		if err := m.k.CheckBootstrapWiring(); err != nil {
			return nil, errorsmod.Wrap(types.ErrNotImplemented, err.Error())
		}
		if err := m.k.links.checkBootstrapOperator(ctx, req.Params.BootstrapOperatorAddress); err != nil {
			return nil, errorsmod.Wrapf(types.ErrInvalidParams, "bootstrap_operator_address: %s", err)
		}
	}
	version, overflow := shared.CheckedAddUint64(meta.ParamsVersion, 1)
	if overflow {
		return nil, errorsmod.Wrap(types.ErrInvalidParams, "params_version is used up")
	}
	if err := m.k.Params.Set(ctx, req.Params); err != nil {
		return nil, err
	}
	if err := m.k.ParamsMeta.Set(ctx, types.StakebookParamsMetaState{
		ParamsVersion: version, UpdatedHeight: uint64(sdk.UnwrapSDKContext(ctx).BlockHeight()),
	}); err != nil {
		return nil, err
	}
	if err := emit(ctx, &types.EventStakebookParamsUpdated{OldVersion: meta.ParamsVersion, NewVersion: version}); err != nil {
		return nil, err
	}
	return &types.MsgUpdateStakebookParamsResponse{NewVersion: version, Status: applied}, nil
}

// checkProtocolFeeParts keeps both protocol fee rates at or above the parts the
// gateway and the validators take. The in-quota rate is the lower of the two.
// Without a reader only a decrease of it can break the rule, so that is refused.
func (k Keeper) checkProtocolFeeParts(ctx context.Context, current, next types.StakebookParamsV1) error {
	reader, ok := k.hubKeeper.(protocolFeeParts)
	if !ok {
		if next.FeeInQuotaBps < current.FeeInQuotaBps {
			return errorsmod.Wrap(types.ErrNotImplemented, "fee_in_quota_bps cannot be lowered before it can be checked against the task module's fee parts")
		}
		return nil
	}
	gateway, validator, err := reader.ProtocolFeeParts(ctx)
	if err != nil {
		return err
	}
	if uint64(next.FeeInQuotaBps) < uint64(gateway)+uint64(validator) {
		return errorsmod.Wrapf(types.ErrInvalidParams, "fee_in_quota_bps %d is below gateway_fee_bps %d plus validator_fee_bps %d", next.FeeInQuotaBps, gateway, validator)
	}
	return nil
}
