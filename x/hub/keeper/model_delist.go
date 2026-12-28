package keeper

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// A proposer's delisting stops new orders only. Orders accepted before it are
// served, checked and settled as if the model were still registered, so its
// support declarations stay until the last of them is final. To know that, Hub
// keeps the model of every accepted order from the Worker's reservation until
// the order gives its candidate pool back.
//
// An order whose model Hub does not know (accepted before schema version 4, or
// imported from genesis) is "unattributed". It holds back every cleanup, since
// it may belong to any model.

func (m *msgServer) DelistModel(ctx context.Context, req *types.MsgDelistModel) (*types.MsgDelistModelResponse, error) {
	model, err := m.k.loadOwnModel(ctx, req.GetProposerAddress(), req.GetModelId())
	if err != nil {
		return nil, err
	}
	if model.Status != types.ModelStatusRegistered {
		return nil, types.ErrModelNotDelistable.Wrapf("the model is %s, not REGISTERED", model.Status)
	}
	if sweeping, err := m.k.ModelSupportDeactivateCursor.Has(ctx, model.ModelId); err != nil {
		return nil, err
	} else if sweeping {
		return nil, types.ErrModelNotDelistable.Wrap("an earlier status change of the model is still being applied")
	}
	cacheCtx, commit := sdk.UnwrapSDKContext(ctx).CacheContext()
	cache := sdk.WrapSDKContext(cacheCtx)
	if err := m.k.clearModelSupportRecheck(cache, &model); err != nil {
		return nil, err
	}
	oldStatus := model.Status
	model.Status, model.StatusSource = types.ModelStatusDelisted, types.ModelStatusSource_MODEL_STATUS_SOURCE_PROPOSER
	model.UpdatedHeight = sdkContextHeight(cacheCtx)
	if err := m.k.setModelState(cache, model); err != nil {
		return nil, err
	}
	if err := m.k.EconDelistedModel.Set(cache, model.ModelId); err != nil {
		return nil, err
	}
	mustEmitHubEvent(cache, &types.EventModelStateChanged{
		ModelId: model.ModelId, OldStatus: oldStatus, NewStatus: model.Status,
		Source: model.StatusSource, Reason: types.GovernanceReason_GOVERNANCE_REASON_UNSPECIFIED,
	})
	commit()
	return &types.MsgDelistModelResponse{
		Status: shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED,
	}, nil
}

// clearModelSupportRecheck drops a support threshold change that waits to take
// effect: a model that takes no new support has no use for it.
func (k Keeper) clearModelSupportRecheck(ctx context.Context, model *types.ModelState) error {
	if model.PendingEffectiveHeight != 0 {
		if err := k.ModelSupportRecheckIndex.Remove(ctx, types.NewModelSupportRecheckIndexKey(model.PendingEffectiveHeight, model.ModelId)); err != nil && !errors.Is(err, collections.ErrNotFound) {
			return err
		}
		model.PendingSupportMinStake, model.PendingEffectiveHeight = 0, 0
	}
	if err := k.ModelSupportRecheckCursor.Remove(ctx, model.ModelId); err != nil && !errors.Is(err, collections.ErrNotFound) {
		return err
	}
	return nil
}

// ProcessDelistedModels starts the support cleanup of delisted models whose
// accepted orders are all final. It visits at most limit rows and goes on after
// the last one in the next block, so a model that waits, or fails, holds up no
// other.
func (k Keeper) ProcessDelistedModels(ctx context.Context, limit uint64) (uint64, error) {
	if _, enabled, err := k.economicsParams(ctx); err != nil || !enabled || limit == 0 {
		return 0, err
	}
	unattributed, err := keysAfter(ctx, k.EconUnattributedOrder, nil, 1)
	if err != nil {
		return 0, err
	}
	if len(unattributed) != 0 {
		return 1, nil
	}
	models, err := k.nextDelistedModels(ctx, limit)
	if err != nil {
		return 0, err
	}
	for _, modelID := range models {
		isolateItem(ctx, "delisted_models", hex.EncodeToString(modelID), func(cache context.Context) error {
			return k.cleanDelistedModel(cache, modelID)
		})
	}
	return uint64(len(models)), nil
}

func (k Keeper) cleanDelistedModel(ctx context.Context, modelID shared.Hash32Key) error {
	if open, err := k.modelOpenOrders(ctx, modelID); err != nil || open != 0 {
		return err
	}
	if sweeping, err := k.ModelSupportDeactivateCursor.Has(ctx, modelID); err != nil {
		return err
	} else if !sweeping {
		if err := k.EnqueueModelSupportDeactivation(ctx, modelID); err != nil {
			return err
		}
	}
	return k.EconDelistedModel.Remove(ctx, modelID)
}

// nextDelistedModels returns up to limit waiting models after the last one of
// the previous visit, wrapping to the first. The place is not in genesis: a new
// round from the first model does no harm.
func (k Keeper) nextDelistedModels(ctx context.Context, limit uint64) ([]shared.Hash32Key, error) {
	last, err := k.EconDelistedModelCursor.Get(ctx)
	if err != nil && !errors.Is(err, collections.ErrNotFound) {
		return nil, err
	}
	models, err := keysAfter(ctx, k.EconDelistedModel, last, limit)
	if err != nil {
		return nil, err
	}
	if len(last) != 0 && uint64(len(models)) < limit {
		first, err := keysAfter(ctx, k.EconDelistedModel, nil, limit-uint64(len(models)))
		if err != nil {
			return nil, err
		}
		for _, modelID := range first {
			if bytes.Compare(modelID, last) > 0 {
				break
			}
			models = append(models, modelID)
		}
	}
	if uint64(len(models)) == limit {
		return models, k.EconDelistedModelCursor.Set(ctx, models[len(models)-1])
	}
	if len(last) != 0 {
		return models, k.EconDelistedModelCursor.Remove(ctx)
	}
	return models, nil
}

// keysAfter returns up to limit keys after last, or from the first without one.
func keysAfter(ctx context.Context, set collections.KeySet[shared.Hash32Key], last shared.Hash32Key, limit uint64) ([]shared.Hash32Key, error) {
	var ranger collections.Ranger[shared.Hash32Key]
	if len(last) != 0 {
		ranger = new(collections.Range[shared.Hash32Key]).StartExclusive(last)
	}
	iter, err := set.Iterate(ctx, ranger)
	if err != nil {
		return nil, err
	}
	defer iter.Close()
	var keys []shared.Hash32Key
	for ; iter.Valid() && uint64(len(keys)) < limit; iter.Next() {
		key, err := iter.Key()
		if err != nil {
			return nil, err
		}
		keys = append(keys, append(shared.Hash32Key(nil), key...))
	}
	return keys, nil
}

func (k Keeper) modelOpenOrders(ctx context.Context, modelID []byte) (uint64, error) {
	count, err := k.EconModelOpenOrders.Get(ctx, modelID)
	if errors.Is(err, collections.ErrNotFound) {
		return 0, nil
	}
	return count, err
}

// noteAcceptedOrder runs when an order takes its candidate pool.
func (k Keeper) noteAcceptedOrder(ctx context.Context, taskID shared.Hash32Key) error {
	if _, enabled, err := k.economicsParams(ctx); err != nil || !enabled {
		return err
	}
	if known, err := k.EconAcceptedOrderModel.Has(ctx, taskID); err != nil || known {
		return err
	}
	return k.EconUnattributedOrder.Set(ctx, taskID)
}

// attributeAcceptedOrder runs when the Worker of an order reserves.
func (k Keeper) attributeAcceptedOrder(ctx context.Context, taskID shared.Hash32Key, modelID []byte) error {
	if _, enabled, err := k.economicsParams(ctx); err != nil || !enabled {
		return err
	}
	if known, err := k.EconAcceptedOrderModel.Has(ctx, taskID); err != nil || known {
		return err
	}
	open, err := k.modelOpenOrders(ctx, modelID)
	if err != nil {
		return err
	}
	if open, err = checkedAdd(open, 1); err != nil {
		return err
	}
	if err := k.EconModelOpenOrders.Set(ctx, modelID, open); err != nil {
		return err
	}
	if err := k.EconUnattributedOrder.Remove(ctx, taskID); err != nil {
		return err
	}
	return k.EconAcceptedOrderModel.Set(ctx, taskID, append([]byte(nil), modelID...))
}

// noteFinalOrder runs when an order has given a candidate pool back. An order
// can hold more than one; it is final with the last.
func (k Keeper) noteFinalOrder(ctx context.Context, taskID shared.Hash32Key) error {
	if _, enabled, err := k.economicsParams(ctx); err != nil || !enabled {
		return err
	}
	refs, err := k.CandidatePoolTaskRef.Iterate(ctx, collections.NewPrefixedPairRange[shared.Hash32Key, shared.Hash32Key](taskID))
	if err != nil {
		return err
	}
	held := refs.Valid()
	if err := refs.Close(); err != nil || held {
		return err
	}
	if err := k.EconUnattributedOrder.Remove(ctx, taskID); err != nil {
		return err
	}
	modelID, err := k.EconAcceptedOrderModel.Get(ctx, taskID)
	if errors.Is(err, collections.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := k.EconAcceptedOrderModel.Remove(ctx, taskID); err != nil {
		return err
	}
	open, err := k.modelOpenOrders(ctx, modelID)
	if err != nil {
		return err
	}
	if open == 0 {
		return types.ErrInvariantBroken.Wrap("open order count of a model underflows")
	}
	if open == 1 {
		return k.EconModelOpenOrders.Remove(ctx, modelID)
	}
	return k.EconModelOpenOrders.Set(ctx, modelID, open-1)
}

// rebuildAcceptedOrders marks every order that holds a candidate pool, and every
// delisted model whose cleanup has not started, after an import.
func (k Keeper) rebuildAcceptedOrders(ctx context.Context) error {
	if _, enabled, err := k.economicsParams(ctx); err != nil || !enabled {
		return err
	}
	var orders []shared.Hash32Key
	var models []types.ModelState
	if err := k.CandidatePoolTaskRef.Walk(ctx, nil, func(key types.CandidatePoolTaskRefKeyPair, _ types.CandidatePoolTaskRefState) (bool, error) {
		orders = append(orders, key.K1())
		return false, nil
	}); err != nil {
		return err
	}
	if err := k.Model.Walk(ctx, nil, func(_ shared.Hash32Key, model types.ModelState) (bool, error) {
		models = append(models, model)
		return false, nil
	}); err != nil {
		return err
	}
	for _, taskID := range orders {
		if err := k.noteAcceptedOrder(ctx, taskID); err != nil {
			return err
		}
	}
	for _, model := range models {
		if err := k.noteDelistedModel(ctx, model.ModelId, model); err != nil {
			return err
		}
	}
	return nil
}

// noteDelistedModel marks a model its proposer delisted, unless its cleanup runs.
func (k Keeper) noteDelistedModel(ctx context.Context, modelID shared.Hash32Key, model types.ModelState) error {
	if model.StatusSource != types.ModelStatusSource_MODEL_STATUS_SOURCE_PROPOSER {
		return nil
	}
	if sweeping, err := k.ModelSupportDeactivateCursor.Has(ctx, modelID); err != nil || sweeping {
		return err
	}
	return k.EconDelistedModel.Set(ctx, modelID)
}

// GetModelStatusForTask is the model status that counts for one order: an order
// accepted before its model was delisted by the proposer still sees REGISTERED.
// The Task module uses it for every check of an accepted order, and
// GetModelStatus for a new one.
func (k Keeper) GetModelStatusForTask(ctx sdk.Context, taskID, modelID []byte) types.ModelStatus {
	model, exists, err := k.loadModel(ctx, modelID)
	if err != nil || !exists {
		return types.ModelStatusUnspecified
	}
	if served, err := k.servesAcceptedOrder(ctx, model, taskID); err == nil && served {
		return types.ModelStatusRegistered
	}
	return model.Status
}

func (k Keeper) servesAcceptedOrder(ctx context.Context, model types.ModelState, taskID []byte) (bool, error) {
	if model.StatusSource != types.ModelStatusSource_MODEL_STATUS_SOURCE_PROPOSER || len(taskID) != shared.Hash32KeySize {
		return false, nil
	}
	accepted, err := k.EconAcceptedOrderModel.Get(ctx, taskID)
	if err == nil {
		return string(accepted) == string(model.ModelId), nil
	}
	if !errors.Is(err, collections.ErrNotFound) {
		return false, err
	}
	return k.EconUnattributedOrder.Has(ctx, taskID)
}
