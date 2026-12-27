package keeper

import (
	"context"

	errorsmod "cosmossdk.io/errors"

	"github.com/TrueOpen/node/x/task/types"
)

// MigrateFeeRuleV3 puts fee rule 3 in force: the live parameter body moves from
// fee rule 2 to fee rule 3 with a zero routing fee and a zero model revenue, as
// a new params version with its commitment, and the fee rule 2 body is archived
// unchanged under its own version. Governance raises the two rates afterwards.
//
// Nothing in flight changes. A task keeps the fee rule frozen in its budget at
// admission, so a task admitted under fee rule 2 settles under it, pays neither
// fee and keeps its plan hash; no payee is filled in for it.
//
// A body already on a later fee rule is left alone, so the migration is safe to run
// on a chain that started on fee rule 3 or 5 and to run twice.
func (k Keeper) MigrateFeeRuleV3(ctx context.Context) error {
	current, err := k.Params.Get(ctx)
	if err != nil {
		return err
	}
	if current.Fee.FeeRuleVersion != types.TaskFeeRuleVersionV2 {
		return nil
	}
	params := current.WithFeeRuleV3()
	if err := params.Validate(); err != nil {
		return errorsmod.Wrap(err, "fee rule 3 migration: the live params body does not validate under fee rule 3")
	}
	meta, err := k.GetTaskParamsMeta(ctx)
	if err != nil {
		return err
	}
	return k.writeParamsVersion(ctx, meta, current, params)
}

// MigrateFeeRuleV5 puts fee rule 5 in force with the recommended node rates and
// renewal limits. It refuses dispatch challenge windows below the minimum of fee rule
// 5: governance has to raise them first, because MsgUpdateTaskParams checks them
// against the windows of the other modules. It is not one of the module's store migrations: a chain takes
// fee rule 5 only when an upgrade handler calls this at the upgrade height, after
// x/stakebook has its parameters and the economic hooks are bound.
//
// Tasks in flight keep the fee rule frozen in their budget and settle under it.
// A body already on fee rule 5 is left alone, so it is safe to call twice.
func (k Keeper) MigrateFeeRuleV5(ctx context.Context) error {
	current, err := k.Params.Get(ctx)
	if err != nil {
		return err
	}
	switch current.Fee.FeeRuleVersion {
	case types.TaskFeeRuleVersionV5:
		return nil
	case types.TaskFeeRuleVersionV3:
	default:
		return errorsmod.Wrapf(types.ErrInvariantBroken, "fee rule 5 migration: the live params body is on fee rule %d", current.Fee.FeeRuleVersion)
	}
	if err := k.CheckEconHooks(); err != nil {
		return err
	}
	if !k.hubKeeper.GetHubParams(sdkContextFrom(ctx)).NativeTokenEnabled {
		return errorsmod.Wrap(types.ErrFeeRule5Unavailable, "fee rule 5 migration: the native token is not enabled")
	}
	if !v1TaskEnabled(current) {
		return errorsmod.Wrap(types.ErrFeeRule5Unavailable, "fee rule 5 migration: the V1 protocol is not enabled")
	}
	params := current.WithFeeRuleV5()
	if err := params.Validate(); err != nil {
		return errorsmod.Wrap(err, "fee rule 5 migration: the live params body does not validate under fee rule 5")
	}
	if err := k.checkFeeRule5Params(ctx, params); err != nil {
		return err
	}
	meta, err := k.GetTaskParamsMeta(ctx)
	if err != nil {
		return err
	}
	if err := k.writeParamsVersion(ctx, meta, current, params); err != nil {
		return err
	}
	return k.RebuildGatewayOrders(ctx)
}
