package keeper

import (
	"context"
	"fmt"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// MigrateHubEconomics moves a running chain to Hub parameter schema version 4
// with the given group and the given fee for registering a model. A bond module, if
// the chain has one, must be on before, since every bond is reported to it here:
//   - every model starts its current status at the time of the upgrade;
//   - every operator gets the bond floors it meets now as the ones it joined
//     under, so a later raise does not take work away from it;
//   - orders already accepted hold back the cleanup of a delisted model.
//
// Only a fault in the parameters is an error. A record that cannot be read or
// written stays as it is and an event names it, because an error here would stop
// every node at the height of the upgrade.
func (k Keeper) MigrateHubEconomics(ctx context.Context, economics types.EconomicsParamsV1, registrationFee shared.Amount) error {
	params, err := k.Params.Get(ctx)
	if err != nil {
		return err
	}
	if params.SchemaVersion >= types.HubParamsSchemaVersionV4 {
		return nil
	}
	params.SchemaVersion, params.Economics = types.HubParamsSchemaVersionV4, &economics
	params.Treasury.ModelProfileRegistrationFee = registrationFee
	// Named first and on its own: it is the one refusal no other parameter value
	// can lift, and it must come before anything is written.
	if err := params.CheckStakelessAdmissionOff(); err != nil {
		return fmt.Errorf("economics upgrade refused: %w", err)
	}
	if err := params.Validate(); err != nil {
		return err
	}
	if err := k.Params.Set(ctx, params); err != nil {
		return err
	}
	if err := k.RecommitParams(ctx); err != nil {
		return err
	}
	if err := eachStoredKey(ctx, "model", k.Model, func(ctx context.Context, id shared.Hash32Key) error {
		model, err := k.Model.Get(ctx, id)
		if err != nil {
			return err
		}
		model.StatusSinceTime = blockSeconds(ctx)
		return k.importModelState(ctx, model)
	}); err != nil {
		return err
	}
	if err := eachStoredKey(ctx, "service_bond", k.ServiceBond, func(ctx context.Context, operator string) error {
		bond, err := k.GetServiceBondState(ctx, operator)
		if err != nil {
			return err
		}
		if err := k.WriteServiceBondValue(ctx, types.NewServiceBondKey(operator), bond); err != nil {
			return err
		}
		return k.notifyServiceBondChanged(ctx, operator, 0, bond.ActiveBond)
	}); err != nil {
		return err
	}
	if err := eachStoredKey(ctx, "accepted_order", k.CandidatePoolTaskRef, func(ctx context.Context, key types.CandidatePoolTaskRefKeyPair) error {
		return k.noteAcceptedOrder(ctx, key.K1())
	}); err != nil {
		return err
	}
	return eachStoredKey(ctx, "delisted_model", k.Model, func(ctx context.Context, id shared.Hash32Key) error {
		model, err := k.Model.Get(ctx, id)
		if err != nil {
			return err
		}
		return k.noteDelistedModel(ctx, id, model)
	})
}

// eventUpgradeRecordSkipped names a record the upgrade left as it was.
const eventUpgradeRecordSkipped = "hub_upgrade_record_skipped"

// eachStoredKey runs step for every key of rows. A step that fails writes nothing,
// is reported and does not hold back the others.
func eachStoredKey[K, V any](ctx context.Context, kind string, rows collections.Map[K, V], step func(context.Context, K) error) error {
	iter, err := rows.Iterate(ctx, nil)
	if err != nil {
		return err
	}
	skip := func(key string, err error) {
		sdkCtx := sdk.UnwrapSDKContext(ctx)
		sdkCtx.Logger().Error("the upgrade left a record as it was", "kind", kind, "key", key, "error", err)
		sdkCtx.EventManager().EmitEvent(sdk.NewEvent(eventUpgradeRecordSkipped,
			sdk.NewAttribute("kind", kind), sdk.NewAttribute("key", key)))
	}
	var keys []K
	for ; iter.Valid(); iter.Next() {
		key, err := iter.Key()
		if err != nil {
			skip("", err)
			continue
		}
		keys = append(keys, key)
	}
	if err := iter.Close(); err != nil {
		return err
	}
	for _, key := range keys {
		cached, write := sdk.UnwrapSDKContext(ctx).CacheContext()
		if err := step(cached, key); err != nil {
			skip(rows.KeyCodec().Stringify(key), err)
			continue
		}
		write()
	}
	return nil
}
