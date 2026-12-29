package keeper

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"cosmossdk.io/collections"
	errorsmod "cosmossdk.io/errors"
	storetypes "cosmossdk.io/store/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// The admission check of a GPU node (no_bond.admission_check_rule 1): for each model
// the node asks for a check when its engine is ready, a gateway sends one order that it
// pays for and that is always verified, and the node is in the draw of the model from
// the first epoch after it passed. Until then its weight for the model is zero, so no
// record owes it an order. A check that is not passed costs nothing.

// admissionCheckRuleOn reads the rule. Off, the read costs no gas, as before it existed.
func (k Keeper) admissionCheckRuleOn(ctx context.Context) (bool, error) {
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	meter := storetypes.NewInfiniteGasMeter()
	params, err := k.Params.Get(sdk.WrapSDKContext(sdkCtx.WithGasMeter(meter)))
	if err != nil || !params.AdmissionCheckRuleOn() {
		return false, err
	}
	sdkCtx.GasMeter().ConsumeGas(meter.GasConsumed(), "hub admission check rule")
	return true, nil
}

func (k Keeper) admissionCheck(ctx context.Context, operator string, modelID []byte) (types.AdmissionCheckState, bool, error) {
	row, err := k.AdmissionCheck.Get(ctx, types.NewAdmissionCheckKey(operator, modelID))
	if errors.Is(err, collections.ErrNotFound) {
		return row, false, nil
	}
	return row, err == nil, err
}

// admissionPassed tells whether a node is in the draw of a model.
func (k Keeper) admissionPassed(ctx context.Context, params types.HubParamsV2, operator string, modelID []byte) (bool, error) {
	if !params.AdmissionCheckRuleOn() {
		return true, nil
	}
	row, _, err := k.admissionCheck(ctx, operator, modelID)
	return row.Status == types.AdmissionCheckStatus_ADMISSION_CHECK_STATUS_PASSED, err
}

func (k Keeper) setAdmissionCheckIndexes(ctx context.Context, row types.AdmissionCheckState) error {
	model := shared.Hash32Key(row.ModelId)
	if err := k.AdmissionCheckStatusIndex.Set(ctx, collections.Join3(uint64(row.Status), row.OperatorAddress, model)); err != nil {
		return err
	}
	if row.DeadlineHeight == 0 {
		return nil
	}
	return k.AdmissionCheckDeadlineIndex.Set(ctx, collections.Join3(row.DeadlineHeight, row.OperatorAddress, model))
}

func (k Keeper) removeAdmissionCheckIndexes(ctx context.Context, row types.AdmissionCheckState) error {
	model := shared.Hash32Key(row.ModelId)
	if err := k.AdmissionCheckStatusIndex.Remove(ctx, collections.Join3(uint64(row.Status), row.OperatorAddress, model)); err != nil {
		return err
	}
	if row.DeadlineHeight == 0 {
		return nil
	}
	return k.AdmissionCheckDeadlineIndex.Remove(ctx, collections.Join3(row.DeadlineHeight, row.OperatorAddress, model))
}

// changeAdmissionCheck writes next in the place of the stored row, and refreshes the
// weight of the node in the epoch that is being prepared.
func (k Keeper) changeAdmissionCheck(ctx context.Context, next types.AdmissionCheckState) error {
	if err := types.ValidateAdmissionCheck(next); err != nil {
		return errorsmod.Wrap(types.ErrInvariantBroken, err.Error())
	}
	previous, found, err := k.admissionCheck(ctx, next.OperatorAddress, next.ModelId)
	if err != nil {
		return err
	}
	if found {
		if err := k.removeAdmissionCheckIndexes(ctx, previous); err != nil {
			return err
		}
	}
	if err := k.AdmissionCheck.Set(ctx, types.NewAdmissionCheckKey(next.OperatorAddress, next.ModelId), next); err != nil {
		return err
	}
	if err := k.setAdmissionCheckIndexes(ctx, next); err != nil {
		return err
	}
	announceAdmissionCheck(ctx, previous.Status, next)
	return k.refreshCandidateWeightInputs(ctx, next.OperatorAddress)
}

// announceAdmissionCheck tells of a change. UNSPECIFIED as the new status is a deletion.
func announceAdmissionCheck(ctx context.Context, old types.AdmissionCheckStatus, row types.AdmissionCheckState) {
	mustEmitHubEvent(ctx, &types.EventAdmissionCheckChanged{
		Operator: row.OperatorAddress, ModelId: row.ModelId, OldStatus: old, NewStatus: row.Status,
		Reason: row.Reason, ProbeTaskId: row.ProbeTaskId, RetryHeight: row.RetryHeight,
	})
}

// DropAdmissionChecks deletes the checks of a node that left the service or declared
// another environment class. It has to ask again.
func (k Keeper) DropAdmissionChecks(ctx context.Context, operator string, reason types.AdmissionCheckReason) error {
	on, err := k.admissionCheckRuleOn(ctx)
	if err != nil || !on {
		return err
	}
	dropped, err := k.dropAdmissionChecks(ctx, operator, reason)
	if err != nil || !dropped {
		return err
	}
	return k.refreshCandidateWeightInputs(ctx, operator)
}

func (k Keeper) dropAdmissionChecks(ctx context.Context, operator string, reason types.AdmissionCheckReason) (bool, error) {
	iter, err := k.AdmissionCheck.Iterate(ctx, collections.NewPrefixedPairRange[string, shared.Hash32Key](operator))
	if err != nil {
		return false, err
	}
	// The supported models of a node bound its rows.
	rows, err := iter.Values()
	if err != nil {
		return false, err
	}
	for _, row := range rows {
		if err := k.removeAdmissionCheckIndexes(ctx, row); err != nil {
			return false, err
		}
		if err := k.AdmissionCheck.Remove(ctx, types.NewAdmissionCheckKey(operator, row.ModelId)); err != nil {
			return false, err
		}
		old := row.Status
		row.Status, row.Reason, row.RetryHeight = types.AdmissionCheckStatus_ADMISSION_CHECK_STATUS_UNSPECIFIED, reason, 0
		announceAdmissionCheck(ctx, old, row)
	}
	return len(rows) != 0, nil
}

// AdmissionCheckWaits tells whether the node waits for the check order of the model.
func (k Keeper) AdmissionCheckWaits(ctx context.Context, operator string, modelID []byte) (bool, error) {
	on, err := k.admissionCheckRuleOn(ctx)
	if err != nil || !on {
		return false, err
	}
	row, _, err := k.admissionCheck(ctx, operator, modelID)
	return row.Status == types.AdmissionCheckStatus_ADMISSION_CHECK_STATUS_PENDING, err
}

// StartAdmissionCheck books a recorded check order.
func (k Keeper) StartAdmissionCheck(ctx context.Context, operator string, modelID, taskID []byte, height uint64) error {
	params, err := k.Params.Get(ctx)
	if err != nil {
		return err
	}
	row, _, err := k.admissionCheck(ctx, operator, modelID)
	if err != nil {
		return err
	}
	if !params.AdmissionCheckRuleOn() || row.Status != types.AdmissionCheckStatus_ADMISSION_CHECK_STATUS_PENDING {
		return errorsmod.Wrap(types.ErrInvalidModelCapability, "the node waits for no admission check of the model")
	}
	deadline, err := checkedAdd(height, params.NoBond.AdmissionCheckDeadlineBlocks)
	if err != nil {
		return err
	}
	row.Status, row.Reason = types.AdmissionCheckStatus_ADMISSION_CHECK_STATUS_TESTING, types.AdmissionCheckReason_ADMISSION_CHECK_REASON_UNSPECIFIED
	row.ProbeTaskId, row.DeadlineHeight, row.UpdatedHeight = bytes.Clone(taskID), deadline, height
	return k.changeAdmissionCheck(ctx, row)
}

// ConcludeAdmissionCheck ends the check with what its order showed: UNSPECIFIED passes,
// RESULT_REFUSED and NO_RESULT do not, and any other reason says nothing about the node,
// which waits for another order. A check that has ended meanwhile stays as it is.
func (k Keeper) ConcludeAdmissionCheck(ctx context.Context, operator string, modelID, taskID []byte, reason types.AdmissionCheckReason, height uint64) error {
	row, _, err := k.admissionCheck(ctx, operator, modelID)
	if err != nil {
		return err
	}
	if row.Status != types.AdmissionCheckStatus_ADMISSION_CHECK_STATUS_TESTING || !bytes.Equal(row.ProbeTaskId, taskID) {
		return nil
	}
	return k.endAdmissionCheck(ctx, row, reason, height)
}

func (k Keeper) endAdmissionCheck(ctx context.Context, row types.AdmissionCheckState, reason types.AdmissionCheckReason, height uint64) error {
	row.Reason, row.DeadlineHeight, row.UpdatedHeight = reason, 0, height
	switch reason {
	case types.AdmissionCheckReason_ADMISSION_CHECK_REASON_UNSPECIFIED:
		row.Status = types.AdmissionCheckStatus_ADMISSION_CHECK_STATUS_PASSED
	case types.AdmissionCheckReason_ADMISSION_CHECK_REASON_RESULT_REFUSED, types.AdmissionCheckReason_ADMISSION_CHECK_REASON_NO_RESULT:
		params, err := k.Params.Get(ctx)
		if err != nil {
			return err
		}
		row.Status = types.AdmissionCheckStatus_ADMISSION_CHECK_STATUS_FAILED
		if row.RetryHeight, err = checkedAdd(height, max(params.NoBond.GetAdmissionCheckRetryBlocks(), 1)); err != nil {
			return err
		}
	default:
		row.Status = types.AdmissionCheckStatus_ADMISSION_CHECK_STATUS_PENDING
	}
	if row.Status != types.AdmissionCheckStatus_ADMISSION_CHECK_STATUS_PENDING && row.Attempts != ^uint32(0) {
		row.Attempts++
	}
	return k.changeAdmissionCheck(ctx, row)
}

// ProcessAdmissionCheckDeadlines ends the running checks that are late, so that a check
// order without a conclusion does not keep a node waiting.
func (k Keeper) ProcessAdmissionCheckDeadlines(ctx context.Context, height, limit uint64) (uint64, error) {
	iter, err := k.AdmissionCheckDeadlineIndex.Iterate(ctx, nil)
	if err != nil {
		return 0, err
	}
	var due []types.AdmissionCheckIndexKey
	for ; iter.Valid() && uint64(len(due)) < limit; iter.Next() {
		key, err := iter.Key()
		if err != nil {
			_ = iter.Close()
			return 0, err
		}
		if key.K1() > height {
			break
		}
		due = append(due, key)
	}
	if err := iter.Close(); err != nil {
		return 0, err
	}
	for i, key := range due {
		row, found, err := k.admissionCheck(ctx, key.K2(), key.K3())
		if err == nil && (!found || row.DeadlineHeight != key.K1()) {
			err = errorsmod.Wrap(types.ErrInvariantBroken, "admission check deadline names no running check")
		}
		if err == nil {
			err = k.endAdmissionCheck(ctx, row, types.AdmissionCheckReason_ADMISSION_CHECK_REASON_EXPIRED, height)
		}
		if err != nil {
			return uint64(i + 1), err
		}
	}
	return uint64(len(due)), nil
}

// admissionEnvClassView is the part of the Task module that knows the environment
// class a node declared.
type admissionEnvClassView interface {
	// AdmissionEnvClass returns the class, or an error when an order of the model
	// could not be verified on it.
	AdmissionEnvClass(ctx context.Context, operator string, modelID []byte) (string, error)
}

// RequestAdmissionCheck asks for the check of one model.
func (m msgServer) RequestAdmissionCheck(ctx context.Context, req *types.MsgRequestAdmissionCheck) (*types.MsgRequestAdmissionCheckResponse, error) {
	refuse := func(reason string) error { return errorsmod.Wrap(types.ErrInvalidModelCapability, reason) }
	if req == nil || len(req.ModelId) != shared.Hash32KeySize {
		return nil, refuse("operator_address and a raw model_id are required")
	}
	_, operator, err := m.k.requireCanonicalAddress("operator_address", req.OperatorAddress)
	if err != nil {
		return nil, err
	}
	params, err := m.k.Params.Get(ctx)
	if err != nil {
		return nil, err
	}
	if !params.AdmissionCheckRuleOn() {
		return nil, refuse("this chain has no admission check")
	}
	bond, exists, err := m.k.loadServiceBond(ctx, operator)
	if err != nil {
		return nil, err
	}
	if !exists || !types.IsCandidateEligibleBondStatus(bond.Status) {
		return nil, refuse("the operator is not in service")
	}
	if req.SubmitterAddress != operator {
		served, ok := m.k.cortexServiceBond(ctx, req.SubmitterAddress)
		if !ok || served.OperatorAddress != operator {
			return nil, status.Error(codes.PermissionDenied, "submitter is neither the operator nor its current service address")
		}
	}
	if bond.RoleLock == types.ServiceRoleLockV1_SERVICE_ROLE_LOCK_V1_VERIFIER {
		return nil, refuse("an operator locked to the Verifier role takes no order")
	}
	capability, err := m.k.GetModelCapabilityState(ctx, operator, req.ModelId)
	if err != nil && !errors.Is(err, collections.ErrNotFound) {
		return nil, err
	}
	if err != nil || !capability.InferenceCapability {
		return nil, refuse("the operator does not serve the model")
	}
	view, ok := m.k.workerSettlement.(admissionEnvClassView)
	if !ok {
		return nil, refuse("the environment class of the operator is unavailable")
	}
	envClass, err := view.AdmissionEnvClass(ctx, operator, req.ModelId)
	if err != nil {
		return nil, refuse(err.Error())
	}
	row, found, err := m.k.admissionCheck(ctx, operator, req.ModelId)
	if err != nil {
		return nil, err
	}
	height := sdkContextHeight(sdk.UnwrapSDKContext(ctx))
	if found && row.Status != types.AdmissionCheckStatus_ADMISSION_CHECK_STATUS_FAILED {
		return nil, refuse("the check of the model is " + row.Status.String())
	}
	if found && height < row.RetryHeight {
		return nil, refuse(fmt.Sprintf("the check may be asked for again from height %d", row.RetryHeight))
	}
	row = types.AdmissionCheckState{
		OperatorAddress: operator, ModelId: bytes.Clone(req.ModelId), EnvClassId: envClass,
		Status: types.AdmissionCheckStatus_ADMISSION_CHECK_STATUS_PENDING, RequestedHeight: height, UpdatedHeight: height,
		ProbeTaskId: row.ProbeTaskId, Attempts: row.Attempts,
	}
	if err := m.k.changeAdmissionCheck(ctx, row); err != nil {
		return nil, err
	}
	return &types.MsgRequestAdmissionCheckResponse{AdmissionStatus: row.Status, Status: shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED}, nil
}

// AdmissionCheck returns the check of one node and model.
func (q queryServer) AdmissionCheck(ctx context.Context, req *types.QueryAdmissionCheckRequest) (*types.QueryAdmissionCheckResponse, error) {
	if req == nil || len(req.ModelId) != shared.Hash32KeySize {
		return nil, status.Error(codes.InvalidArgument, "operator_address and a raw model_id are required")
	}
	_, operator, err := q.k.requireCanonicalAddress("operator_address", req.OperatorAddress)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	params, err := q.k.Params.Get(ctx)
	if err != nil {
		return nil, status.Error(codes.Internal, "params unavailable")
	}
	response := &types.QueryAdmissionCheckResponse{Rule: params.NoBond.GetAdmissionCheckRule()}
	row, found, err := q.k.admissionCheck(ctx, operator, req.ModelId)
	if err != nil {
		return nil, status.Error(codes.Internal, "admission check unavailable")
	}
	if found {
		response.Check = &row
	}
	return response, nil
}

// AdmissionChecks pages the checks of one status.
func (q queryServer) AdmissionChecks(ctx context.Context, req *types.QueryAdmissionChecksRequest) (*types.QueryAdmissionChecksResponse, error) {
	if req == nil || req.Status == types.AdmissionCheckStatus_ADMISSION_CHECK_STATUS_UNSPECIFIED || types.AdmissionCheckStatus_name[int32(req.Status)] == "" {
		return nil, status.Error(codes.InvalidArgument, "a stored admission check status is required")
	}
	params, limit, err := q.queryPageParams(ctx, req.Page)
	if err != nil {
		return nil, err
	}
	queryHeight, rpcDigest, selectorDigest, err := queryPageDigests(sdk.UnwrapSDKContext(ctx), shared.QueryRPCHubAdmissionChecksV1, shared.EnumBE(uint32(req.Status)))
	if err != nil {
		return nil, err
	}
	keyCodec, prefix := q.k.AdmissionCheckStatusIndex.KeyCodec(), uint64(req.Status)
	var rangeValue collections.Ranger[types.AdmissionCheckIndexKey] = collections.NewPrefixedTripleRange[uint64, string, shared.Hash32Key](prefix)
	if len(req.Page.PageToken) != 0 {
		last, err := decodeQueryPageToken(req.Page.PageToken, rpcDigest, selectorDigest, queryHeight, keyCodec)
		if err != nil {
			return nil, err
		}
		if last.K1() != prefix {
			return nil, status.Error(codes.InvalidArgument, "page_token belongs to another status")
		}
		rangeValue = new(collections.Range[types.AdmissionCheckIndexKey]).StartExclusive(last).EndExclusive(collections.TriplePrefix[uint64, string, shared.Hash32Key](prefix + 1))
	}
	iter, err := q.k.AdmissionCheckStatusIndex.Iterate(ctx, rangeValue)
	if err != nil {
		return nil, status.Error(codes.Internal, "admission check index unavailable")
	}
	defer iter.Close()
	budget := pageTokenBudget{params: params, rpcDigest: rpcDigest, selectorDigest: selectorDigest, queryHeight: queryHeight}
	response := &types.QueryAdmissionChecksResponse{Rule: params.NoBond.GetAdmissionCheckRule(), Checks: []types.AdmissionCheckState{}}
	var pageKeys [][]byte
	more := false
	for ; iter.Valid(); iter.Next() {
		if uint32(len(response.Checks)) >= limit {
			more = true
			break
		}
		key, err := iter.Key()
		if err != nil {
			return nil, status.Error(codes.Internal, "admission check index key unavailable")
		}
		row, found, err := q.k.admissionCheck(ctx, key.K2(), key.K3())
		if err != nil || !found || row.Status != req.Status {
			return nil, status.Error(codes.Internal, "admission check index disagrees with the row")
		}
		candidate := append(response.Checks, row)
		if (&types.QueryAdmissionChecksResponse{Rule: response.Rule, Checks: candidate}).Size() > budget.responseByteCap() {
			more = true
			break
		}
		pageKey, err := encodeCollectionKey(keyCodec, key)
		if err != nil {
			return nil, status.Error(codes.Internal, "could not encode admission check page key")
		}
		response.Checks, pageKeys = candidate, append(pageKeys, pageKey)
	}
	if !more {
		return response, nil
	}
	rows, next, err := budget.fitRowsWithToken(len(response.Checks), pageKeysAt(pageKeys), func(rows int, token []byte) int {
		return (&types.QueryAdmissionChecksResponse{Rule: response.Rule, Checks: response.Checks[:rows], Page: shared.QueryPageResponseV1{NextPageToken: token}}).Size()
	})
	if err != nil {
		return nil, err
	}
	response.Checks, response.Page = response.Checks[:rows], shared.QueryPageResponseV1{NextPageToken: next}
	return response, nil
}

func (k Keeper) importAdmissionChecks(ctx context.Context, rows []types.AdmissionCheckState) error {
	for _, row := range rows {
		if _, canonical, err := k.requireCanonicalAddress("admission check operator_address", row.OperatorAddress); err != nil || canonical != row.OperatorAddress {
			return fmt.Errorf("admission check operator_address %q is not canonical", row.OperatorAddress)
		}
		if err := k.AdmissionCheck.Set(ctx, types.NewAdmissionCheckKey(row.OperatorAddress, row.ModelId), row); err != nil {
			return err
		}
		if err := k.setAdmissionCheckIndexes(ctx, row); err != nil {
			return err
		}
	}
	return nil
}

func (k Keeper) exportAdmissionChecks(ctx context.Context) ([]types.AdmissionCheckState, error) {
	iter, err := k.AdmissionCheck.Iterate(ctx, nil)
	if err != nil {
		return nil, err
	}
	return iter.Values()
}

// ensureServiceAccount gives a service address that comes into use an account, because the
// messages it sends carry no fee and nobody would send it money otherwise. An operator pays
// for each: a registration happens once, and a rotation has to wait until the previous key
// is no longer protected.
func (k Keeper) ensureServiceAccount(ctx context.Context, address string) error {
	waived, err := k.waivedBond(ctx)
	if err != nil || waived == 0 {
		return err
	}
	raw, err := k.addressCodec.StringToBytes(address)
	if err != nil {
		return err
	}
	accounts, ok := k.authKeeper.(interface {
		NewAccountWithAddress(ctx context.Context, addr sdk.AccAddress) sdk.AccountI
		SetAccount(ctx context.Context, acc sdk.AccountI)
	})
	if !ok || k.authKeeper.GetAccount(ctx, raw) != nil {
		return nil
	}
	accounts.SetAccount(ctx, accounts.NewAccountWithAddress(ctx, raw))
	return nil
}
