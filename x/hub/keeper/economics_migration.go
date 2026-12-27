package keeper

import (
	"context"
	"fmt"

	"github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// MigrateHubEconomics moves a running chain to Hub parameter schema version 4
// with the given group and the given fee for registering a model. The upgrade handler calls it after the native token and
// the stakebook are on, since every bond is reported to them here:
//   - every model starts its current status at the time of the upgrade;
//   - every operator gets the bond floors it meets now as the ones it joined
//     under, so a later raise does not take work away from it;
//   - orders already accepted hold back the cleanup of a delisted model.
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
	var models []types.ModelState
	if err := k.Model.Walk(ctx, nil, func(_ shared.Hash32Key, model types.ModelState) (bool, error) {
		models = append(models, model)
		return false, nil
	}); err != nil {
		return err
	}
	for _, model := range models {
		model.StatusSinceTime = blockSeconds(ctx)
		if err := k.importModelState(ctx, model); err != nil {
			return err
		}
	}
	bonds, err := k.exportServiceBonds(ctx)
	if err != nil {
		return err
	}
	for _, bond := range bonds {
		if err := k.WriteServiceBondValue(ctx, types.NewServiceBondKey(bond.OperatorAddress), bond); err != nil {
			return err
		}
		if err := k.notifyServiceBondChanged(ctx, bond.OperatorAddress, 0, bond.ActiveBond); err != nil {
			return err
		}
	}
	return k.rebuildAcceptedOrders(ctx)
}
