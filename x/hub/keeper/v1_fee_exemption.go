package keeper

import (
	"context"
	"strings"

	"github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// V1FeeBypassParams returns the fee-bypass part of the Hub parameters in
// force: the message type URLs the minimum-fee exemption may cover (strictly
// sorted) and the exempt gas one block may admit.
func (k Keeper) V1FeeBypassParams(ctx context.Context) (typeURLs []string, maxGasPerBlock uint64, err error) {
	params, err := k.Params.Get(ctx)
	if err != nil {
		return nil, 0, err
	}
	return params.Phase0.FeeBypassTypeUrls, params.Phase0.MaxBypassGasPerBlock, nil
}

// ResolveActiveCortexServiceOperator resolves a transaction signer to the
// Cortex operator whose current, active service address it is and reports the
// role the operator's live service bond holds. ok is false when the signer is
// no current Cortex service address, its key is not active, or the operator
// has no live bond (status REGISTERED or ACTIVE with a positive active bond).
//
// It reads, in order, the service-address index, the operator's current
// service key and its service bond; every read is metered on ctx.
func (k Keeper) ResolveActiveCortexServiceOperator(ctx context.Context, serviceAddress string) (operatorAddress string, role types.ServiceRoleLockV1, ok bool) {
	bond, ok := k.cortexServiceBond(ctx, serviceAddress)
	if !ok || !types.IsLiveServiceBondStatus(bond.Status) || bond.ActiveBond == 0 {
		return "", 0, false
	}
	return bond.OperatorAddress, bond.RoleLock, true
}

// cortexServiceBond returns the bond, of any amount, of the operator in service whose
// current, active service address this is. A jailed operator is in service: it takes
// the orders that end the jail.
func (k Keeper) cortexServiceBond(ctx context.Context, serviceAddress string) (types.ServiceBondState, bool) {
	serviceAddress = strings.TrimSpace(serviceAddress)
	if serviceAddress == "" {
		return types.ServiceBondState{}, false
	}
	index, err := k.GetCurrentServiceAddressIndex(ctx, types.NewCurrentServiceAddressIndexKey(shared.ParticipantType_PARTICIPANT_TYPE_CORTEX, serviceAddress))
	if err != nil || index.OperatorAddress == "" {
		return types.ServiceBondState{}, false
	}
	key, err := k.GetCurrentServiceKey(ctx, shared.ParticipantTypeCortexNode, index.OperatorAddress)
	if err != nil || key.Status != types.ServiceKeyStatusActive || key.ServiceAddress != serviceAddress ||
		key.OperatorAddress != index.OperatorAddress || key.AuthorizationNonce != index.ServiceAuthorizationNonce {
		return types.ServiceBondState{}, false
	}
	bond, exists, err := k.loadServiceBond(ctx, index.OperatorAddress)
	if err != nil || !exists || !types.IsCandidateEligibleBondStatus(bond.Status) {
		return types.ServiceBondState{}, false
	}
	return bond, true
}

// V1FeeExemptCortexRole resolves a transaction signer to the Cortex operator
// whose current, active service address it is and reports the role the
// operator's service bond holds. ok is false when the signer is no current
// Cortex service address, its key is not active, or the operator is not in
// service (status REGISTERED, ACTIVE or JAILED with a positive active bond, or with
// bootstrap funds or the waived bond behind it: such a node does the same work).
//
// It reads, in order, the service-address index, the operator's current
// service key and its service bond, and the bootstrap funds of a zero bond;
// every read is metered on ctx.
func (k Keeper) V1FeeExemptCortexRole(ctx context.Context, serviceAddress string) (role types.ServiceRoleLockV1, ok bool) {
	bond, ok := k.cortexServiceBond(ctx, serviceAddress)
	if !ok {
		return 0, false
	}
	if bond.ActiveBond == 0 {
		if credit, err := k.bondCredit(ctx, bond.OperatorAddress, false); err != nil || credit == 0 {
			return 0, false
		}
	}
	return bond.RoleLock, true
}
