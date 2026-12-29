package keeper

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"cosmossdk.io/collections"

	internaltypes "github.com/TrueOpen/node/x/hub/internal/types"
	"github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

func bondFloorSnapshotsToStore(snapshots []types.BondFloorSnapshotV1) []*internaltypes.BondFloorSnapshotStoreState {
	var stored []*internaltypes.BondFloorSnapshotStoreState
	for _, snapshot := range snapshots {
		stored = append(stored, &internaltypes.BondFloorSnapshotStoreState{
			ResourceTier: snapshot.ResourceTier, MinBondAtomicUnits: snapshot.MinBond.AtomicUnits, SnapshotHeight: snapshot.SnapshotHeight,
		})
	}
	return stored
}

func bondFloorSnapshotsFromStore(stored []*internaltypes.BondFloorSnapshotStoreState) []types.BondFloorSnapshotV1 {
	var snapshots []types.BondFloorSnapshotV1
	for _, snapshot := range stored {
		snapshots = append(snapshots, types.BondFloorSnapshotV1{
			ResourceTier: snapshot.ResourceTier, MinBond: shared.Amount{AtomicUnits: snapshot.MinBondAtomicUnits}, SnapshotHeight: snapshot.SnapshotHeight,
		})
	}
	return snapshots
}

func (k Keeper) serviceBondToStore(state types.ServiceBondState) (internaltypes.ServiceBondStoreState, error) {
	address, err := k.accountAddressToStore("service bond operator", state.OperatorAddress, false)
	if err != nil {
		return internaltypes.ServiceBondStoreState{}, err
	}
	funders := make([][]byte, 0, len(state.BondFunderAddresses))
	for _, funder := range state.BondFunderAddresses {
		stored, err := k.accountAddressToStore("service bond funder", funder, false)
		if err != nil {
			return internaltypes.ServiceBondStoreState{}, err
		}
		funders = append(funders, stored)
	}
	c3, err := k.v1C3BondToStore(state)
	if err != nil {
		return internaltypes.ServiceBondStoreState{}, err
	}
	return internaltypes.ServiceBondStoreState{
		StakeOwnerAddress: c3.StakeOwnerAddress, RevenueRecipientAddress: c3.RevenueRecipientAddress, RoleLock: c3.RoleLock,
		VerifierPaused: c3.VerifierPaused, VerifierPauseChangedHeight: c3.VerifierPauseChangedHeight,
		VerifierAutoSuspended: c3.VerifierAutoSuspended, VerifierSuspendedUntilHeight: c3.VerifierSuspendedUntilHeight,
		AuthorizedFunderAddresses: c3.AuthorizedFunderAddresses, MaxConcurrentVerifications: c3.MaxConcurrentVerifications,
		BondFunderAddresses:        funders,
		DispatchPaused:             state.DispatchPaused,
		PauseReasons:               state.PauseReasons,
		OperatorAddress:            address,
		ActiveBond:                 state.ActiveBond,
		EffectiveActiveBond:        state.EffectiveActiveBond,
		ReservedLiability:          state.ReservedLiability,
		PendingUnbondingTotal:      state.PendingUnbondingTotal,
		BondVersion:                state.BondVersion,
		EffectiveBondEpoch:         state.EffectiveBondEpoch,
		Status:                     int32(state.Status),
		JailCount:                  state.JailCount,
		NormalActionCountSinceJail: state.NormalActionCountSinceJail,
		LastStakeHeight:            state.LastStakeHeight,
		LastUnstakeHeight:          state.LastUnstakeHeight,
		BondFloorSnapshots:         bondFloorSnapshotsToStore(state.BondFloorSnapshots),
	}, nil
}

func (k Keeper) ProjectServiceBondStore(stored internaltypes.ServiceBondStoreState) (types.ServiceBondState, error) {
	address, err := k.accountAddressFromStore("service bond operator", stored.OperatorAddress, false)
	if err != nil {
		return types.ServiceBondState{}, err
	}
	var funders []string
	for _, funder := range stored.BondFunderAddresses {
		text, err := k.accountAddressFromStore("service bond funder", funder, false)
		if err != nil {
			return types.ServiceBondState{}, err
		}
		funders = append(funders, text)
	}
	c3, err := k.v1C3BondFromStore(stored)
	if err != nil {
		return types.ServiceBondState{}, err
	}
	return types.ServiceBondState{
		StakeOwnerAddress: c3.StakeOwnerAddress, RevenueRecipientAddress: c3.RevenueRecipientAddress, RoleLock: c3.RoleLock,
		VerifierPaused: c3.VerifierPaused, VerifierPauseChangedHeight: c3.VerifierPauseChangedHeight,
		VerifierAutoSuspended: c3.VerifierAutoSuspended, VerifierSuspendedUntilHeight: c3.VerifierSuspendedUntilHeight,
		AuthorizedFunderAddresses: c3.AuthorizedFunderAddresses, MaxConcurrentVerifications: c3.MaxConcurrentVerifications,
		BondFunderAddresses:        funders,
		DispatchPaused:             stored.DispatchPaused,
		PauseReasons:               stored.PauseReasons,
		OperatorAddress:            address,
		ActiveBond:                 stored.ActiveBond,
		EffectiveActiveBond:        stored.EffectiveActiveBond,
		ReservedLiability:          stored.ReservedLiability,
		PendingUnbondingTotal:      stored.PendingUnbondingTotal,
		BondVersion:                stored.BondVersion,
		EffectiveBondEpoch:         stored.EffectiveBondEpoch,
		Status:                     types.ServiceBondStatus(stored.Status),
		JailCount:                  stored.JailCount,
		NormalActionCountSinceJail: stored.NormalActionCountSinceJail,
		LastStakeHeight:            stored.LastStakeHeight,
		LastUnstakeHeight:          stored.LastUnstakeHeight,
		BondFloorSnapshots:         bondFloorSnapshotsFromStore(stored.BondFloorSnapshots),
	}, nil
}

func (k Keeper) ReadServiceBondValue(ctx context.Context, key string) (types.ServiceBondState, error) {
	stored, err := k.ServiceBond.Get(ctx, key)
	if err != nil {
		return types.ServiceBondState{}, err
	}
	state, err := k.ProjectServiceBondStore(stored)
	if err != nil {
		return types.ServiceBondState{}, err
	}
	if key != state.OperatorAddress {
		return types.ServiceBondState{}, fmt.Errorf("service bond key/address mismatch")
	}
	return state, nil
}

// WriteServiceBondValue is the one writer of a bond at run time. It also records
// the bond floors the operator meets and passes the active bond on to voting
// power; importServiceBondValue leaves both to the state it imports.
func (k Keeper) WriteServiceBondValue(ctx context.Context, key string, state types.ServiceBondState) error {
	if err := k.recordBondFloors(ctx, &state); err != nil {
		return err
	}
	previous, err := k.writeServiceBondRow(ctx, key, state)
	if err != nil {
		return err
	}
	return k.notifyServiceBondChanged(ctx, key, previous, state.ActiveBond)
}

func (k Keeper) importServiceBondValue(ctx context.Context, key string, state types.ServiceBondState) error {
	_, err := k.writeServiceBondRow(ctx, key, state)
	return err
}

// writeServiceBondRow returns the active bond it replaced.
func (k Keeper) writeServiceBondRow(ctx context.Context, key string, state types.ServiceBondState) (uint64, error) {
	if key != state.OperatorAddress {
		return 0, fmt.Errorf("service bond key/address mismatch")
	}
	if state.PauseReasons&types.WorkerPauseReasonUnbonding != 0 && state.PendingUnbondingTotal == 0 {
		// Single clearing point of the unbonding pause: every path that ends
		// the last outstanding unbonding entry writes the bond through here.
		state.SetPauseReason(types.WorkerPauseReasonUnbonding, false)
	}
	stored, err := k.serviceBondToStore(state)
	if err != nil {
		return 0, err
	}
	var previous *types.ServiceBondState
	var prevActiveBond uint64
	if prior, found, err := k.loadServiceBond(ctx, key); err != nil {
		return 0, err
	} else if found {
		previous = &prior
		prevActiveBond = prior.ActiveBond
	}
	if err := k.adjustServiceBondCustodyBalanceIfTracked(ctx, prevActiveBond, state.ActiveBond); err != nil {
		return 0, err
	}
	if err := k.ServiceBond.Set(ctx, key, stored); err != nil {
		return 0, err
	}
	// Slot admission ranks holders and waiters by bond; this is the one place
	// every bond change passes, so the indexes cannot drift from the bond.
	if err := k.rekeyCandidateSlotHolder(ctx, previous, state); err != nil {
		return 0, err
	}
	params, err := k.Params.Get(ctx)
	if err != nil {
		return 0, err
	}
	if err := k.syncUnstakedIdleIndex(ctx, params, state); err != nil {
		return 0, err
	}
	// A jailed node is still in service and works its jail off, so it keeps its checks.
	if params.AdmissionCheckRuleOn() && !types.IsCandidateEligibleBondStatus(state.Status) {
		if _, err := k.dropAdmissionChecks(ctx, state.OperatorAddress, types.AdmissionCheckReason_ADMISSION_CHECK_REASON_SERVICE_ENDED); err != nil {
			return 0, err
		}
	}
	return prevActiveBond, k.refreshCandidateWeightInputs(ctx, state.OperatorAddress)
}

func (k Keeper) exportServiceBonds(ctx context.Context) ([]types.ServiceBondState, error) {
	iter, err := k.ServiceBond.Iterate(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer iter.Close()
	states := []types.ServiceBondState{}
	for ; iter.Valid(); iter.Next() {
		entry, err := iter.KeyValue()
		if err != nil {
			return nil, err
		}
		state, err := k.ProjectServiceBondStore(entry.Value)
		if err != nil {
			return nil, err
		}
		if entry.Key != state.OperatorAddress {
			return nil, fmt.Errorf("service bond key/address mismatch")
		}
		states = append(states, state)
	}
	return states, nil
}

func (k Keeper) unbondingToStore(state types.UnbondingState) (internaltypes.UnbondingStoreState, error) {
	address, err := k.accountAddressToStore("unbonding operator", state.OperatorAddress, false)
	if err != nil {
		return internaltypes.UnbondingStoreState{}, err
	}
	return internaltypes.UnbondingStoreState{
		UnbondingId:        append([]byte(nil), state.UnbondingId...),
		OperatorAddress:    address,
		Amount:             state.Amount,
		RequestHeight:      state.RequestHeight,
		MatureHeight:       state.MatureHeight,
		Status:             int32(state.Status),
		SlashAppliedAmount: state.SlashAppliedAmount,
		MatureTime:         state.MatureTime,
	}, nil
}

func (k Keeper) ProjectUnbondingStore(stored internaltypes.UnbondingStoreState) (types.UnbondingState, error) {
	address, err := k.accountAddressFromStore("unbonding operator", stored.OperatorAddress, false)
	if err != nil {
		return types.UnbondingState{}, err
	}
	return types.UnbondingState{
		UnbondingId:        append([]byte(nil), stored.UnbondingId...),
		OperatorAddress:    address,
		Amount:             stored.Amount,
		RequestHeight:      stored.RequestHeight,
		MatureHeight:       stored.MatureHeight,
		Status:             types.UnbondingStatus(stored.Status),
		SlashAppliedAmount: stored.SlashAppliedAmount,
		MatureTime:         stored.MatureTime,
	}, nil
}

func unbondingKeyMatches(key types.UnbondingKeyPair, state types.UnbondingState) bool {
	return key.K1() == state.OperatorAddress && bytes.Equal(key.K2(), state.UnbondingId)
}

func (k Keeper) ReadUnbondingValue(ctx context.Context, key types.UnbondingKeyPair) (types.UnbondingState, error) {
	stored, err := k.Unbonding.Get(ctx, key)
	if err != nil {
		return types.UnbondingState{}, err
	}
	state, err := k.ProjectUnbondingStore(stored)
	if err != nil {
		return types.UnbondingState{}, err
	}
	if !unbondingKeyMatches(key, state) {
		return types.UnbondingState{}, fmt.Errorf("unbonding key/value mismatch")
	}
	return state, nil
}

func (k Keeper) WriteUnbondingValue(ctx context.Context, key types.UnbondingKeyPair, state types.UnbondingState) error {
	if !unbondingKeyMatches(key, state) {
		return fmt.Errorf("unbonding key/value mismatch")
	}
	if state.SlashAppliedAmount > state.Amount {
		return fmt.Errorf("service unbonding slash exceeds amount")
	}
	stored, err := k.unbondingToStore(state)
	if err != nil {
		return err
	}
	var prevRemaining uint64
	if existing, getErr := k.Unbonding.Get(ctx, key); getErr == nil {
		if existing.SlashAppliedAmount > existing.Amount {
			return fmt.Errorf("stored service unbonding slash exceeds amount")
		}
		prevRemaining = existing.Amount - existing.SlashAppliedAmount
	} else if !errors.Is(getErr, collections.ErrNotFound) {
		return getErr
	}
	newRemaining := state.Amount - state.SlashAppliedAmount
	if err := k.adjustServiceBondCustodyBalanceIfTracked(ctx, prevRemaining, newRemaining); err != nil {
		return err
	}
	return k.Unbonding.Set(ctx, key, stored)
}

func (k Keeper) exportUnbondings(ctx context.Context) ([]types.UnbondingState, error) {
	iter, err := k.Unbonding.Iterate(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer iter.Close()
	states := []types.UnbondingState{}
	for ; iter.Valid(); iter.Next() {
		entry, err := iter.KeyValue()
		if err != nil {
			return nil, err
		}
		state, err := k.ProjectUnbondingStore(entry.Value)
		if err != nil {
			return nil, err
		}
		if !unbondingKeyMatches(entry.Key, state) {
			return nil, fmt.Errorf("unbonding key/value mismatch")
		}
		states = append(states, state)
	}
	return states, nil
}

func (k Keeper) unbondingReceiptToStore(state types.UnbondingReceiptState) (internaltypes.UnbondingReceiptStoreState, error) {
	address, err := k.accountAddressToStore("unbonding receipt operator", state.OperatorAddress, false)
	if err != nil {
		return internaltypes.UnbondingReceiptStoreState{}, err
	}
	return internaltypes.UnbondingReceiptStoreState{
		UnbondingId:     append([]byte(nil), state.UnbondingId...),
		OperatorAddress: address,
		OriginalAmount:  state.OriginalAmount,
		WithdrawnAmount: state.WithdrawnAmount,
		SlashedAmount:   state.SlashedAmount,
		TerminalStatus:  int32(state.TerminalStatus),
		TerminalHeight:  state.TerminalHeight,
		ReceiptHash:     append([]byte(nil), state.ReceiptHash...),
	}, nil
}

func (k Keeper) ProjectUnbondingReceiptStore(stored internaltypes.UnbondingReceiptStoreState) (types.UnbondingReceiptState, error) {
	address, err := k.accountAddressFromStore("unbonding receipt operator", stored.OperatorAddress, false)
	if err != nil {
		return types.UnbondingReceiptState{}, err
	}
	return types.UnbondingReceiptState{
		UnbondingId:     append([]byte(nil), stored.UnbondingId...),
		OperatorAddress: address,
		OriginalAmount:  stored.OriginalAmount,
		WithdrawnAmount: stored.WithdrawnAmount,
		SlashedAmount:   stored.SlashedAmount,
		TerminalStatus:  types.UnbondingReceiptTerminalStatus(stored.TerminalStatus),
		TerminalHeight:  stored.TerminalHeight,
		ReceiptHash:     append([]byte(nil), stored.ReceiptHash...),
	}, nil
}

func (k Keeper) ReadUnbondingReceiptValue(ctx context.Context, key shared.Hash32Key) (types.UnbondingReceiptState, error) {
	stored, err := k.UnbondingReceipt.Get(ctx, key)
	if err != nil {
		return types.UnbondingReceiptState{}, err
	}
	if !bytes.Equal(key, stored.UnbondingId) {
		return types.UnbondingReceiptState{}, fmt.Errorf("unbonding receipt key/value mismatch")
	}
	return k.ProjectUnbondingReceiptStore(stored)
}

func (k Keeper) WriteUnbondingReceiptValue(ctx context.Context, key shared.Hash32Key, state types.UnbondingReceiptState) error {
	if !bytes.Equal(key, state.UnbondingId) {
		return fmt.Errorf("unbonding receipt key/value mismatch")
	}
	stored, err := k.unbondingReceiptToStore(state)
	if err != nil {
		return err
	}
	return k.UnbondingReceipt.Set(ctx, key, stored)
}

func (k Keeper) exportUnbondingReceipts(ctx context.Context) ([]types.UnbondingReceiptState, error) {
	iter, err := k.UnbondingReceipt.Iterate(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer iter.Close()
	states := []types.UnbondingReceiptState{}
	for ; iter.Valid(); iter.Next() {
		entry, err := iter.KeyValue()
		if err != nil {
			return nil, err
		}
		if !bytes.Equal(entry.Key, entry.Value.UnbondingId) {
			return nil, fmt.Errorf("unbonding receipt key/value mismatch")
		}
		state, err := k.ProjectUnbondingReceiptStore(entry.Value)
		if err != nil {
			return nil, err
		}
		states = append(states, state)
	}
	return states, nil
}
