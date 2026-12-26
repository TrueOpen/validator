package keeper

import (
	"context"
	"fmt"

	"cosmossdk.io/collections"

	"github.com/TrueOpen/node/x/task/types"
)

// initFeeRule5Genesis imports the fee rule 5 rows; nothing is written for a
// genesis without them.
func (k Keeper) initFeeRule5Genesis(ctx context.Context, genesis types.GenesisState) error {
	if genesis.FeeRule_5 == nil {
		return nil
	}
	for _, row := range genesis.FeeRule_5.DispatchBases {
		if err := setUnique(ctx, k.Econ.DispatchBasis, types.NewTaskKey(row.TaskId), row, "dispatch basis"); err != nil {
			return err
		}
	}
	for _, row := range genesis.FeeRule_5.RenewalGroups {
		if err := setUnique(ctx, k.Econ.RenewalGroups, types.NewTaskKey(row.AnchorTaskId), row, "renewal group"); err != nil {
			return err
		}
	}
	for _, row := range genesis.FeeRule_5.ImmediatePaid {
		worker, err := k.sessionAddressToStore("immediate paid worker_address", row.WorkerAddress)
		if err != nil {
			return err
		}
		if err := setUnique(ctx, k.Econ.ImmediatePaid, collections.Join(worker, row.Period), row, "immediate paid"); err != nil {
			return err
		}
	}
	return nil
}

func (k Keeper) exportFeeRule5Genesis(ctx context.Context, genesis *types.GenesisState) error {
	var rows types.FeeRule5GenesisState
	var err error
	if rows.DispatchBases, err = collectMapValues(ctx, k.Econ.DispatchBasis); err != nil {
		return err
	}
	if rows.RenewalGroups, err = collectMapValues(ctx, k.Econ.RenewalGroups); err != nil {
		return err
	}
	if rows.ImmediatePaid, err = collectMapValues(ctx, k.Econ.ImmediatePaid); err != nil {
		return err
	}
	unbooked, err := k.Econ.UnbookedCash.Get(ctx)
	if err != nil && !errIsNotFound(err) {
		return err
	}
	if unbooked != 0 {
		// The genesis has no field for it. The coins are in the export, as the
		// part of the validator_cash_pool balance x/emission has not booked.
		sdkContextFrom(ctx).Logger().Error("validator cash is not booked yet and the export cannot carry the amount", "unbooked", unbooked)
	}
	if len(rows.DispatchBases)+len(rows.RenewalGroups)+len(rows.ImmediatePaid) != 0 {
		genesis.FeeRule_5 = &rows
	}
	return nil
}

// validateGenesisFeeRule5Budget requires the accounts a fee rule 5 task pays to be
// canonical addresses of this chain, as the fee rule 3 payees are.
func (k Keeper) validateGenesisFeeRule5Budget(state types.TaskBudgetState) error {
	for _, account := range []struct{ name, value string }{
		{"task budget gateway", state.RoutingFeePayee}, {"task budget channel_address", state.ChannelAddress},
	} {
		if account.value == "" && account.value == state.ChannelAddress {
			continue
		}
		if _, canonical, err := k.canonicalAddress(account.name, account.value); err != nil || canonical != account.value {
			return fmt.Errorf("%s must be a canonical address of this chain", account.name)
		}
	}
	return nil
}
