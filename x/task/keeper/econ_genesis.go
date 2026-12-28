package keeper

import (
	"context"
	"fmt"

	"cosmossdk.io/collections"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// initFeeRule5Genesis imports the fee rule 5 rows; nothing is written for a
// genesis without them.
func (k Keeper) initFeeRule5Genesis(ctx context.Context, genesis types.GenesisState) error {
	if genesis.Params.Fee.FeeRuleVersion == types.TaskFeeRuleVersionV5 {
		if err := k.CheckEconHooks(); err != nil {
			return err
		}
		if err := types.ValidateFeeRule5Windows(genesis.Params.Dispatch); err != nil {
			return err
		}
	}
	if genesis.FeeRule_5 == nil {
		return nil
	}
	for _, row := range genesis.FeeRule_5.DispatchBases {
		if err := setUnique(ctx, k.Econ.DispatchBasis, types.NewTaskKey(row.TaskId), row, "dispatch basis"); err != nil {
			return err
		}
		if err := k.addRenewal(ctx, row); err != nil {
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
	unbooked, err := feeRule5Unbooked(genesis.FeeRule_5)
	if err != nil {
		return err
	}
	if unbooked != 0 {
		if err := k.Econ.UnbookedCash.Set(ctx, unbooked); err != nil {
			return err
		}
	}
	if err := k.importUnreported(ctx, genesis.FeeRule_5.UnreportedOrders); err != nil {
		return err
	}
	return k.rebuildRevocations(ctx, genesis.FeeRule_5.DispatchBases)
}

// feeRule5Unbooked reads unbooked_validator_cash; a genesis written before the
// field existed has none.
func feeRule5Unbooked(rows *types.FeeRule5GenesisState) (uint64, error) {
	if rows.UnbookedValidatorCash.AtomicUnits == "" {
		return 0, nil
	}
	return shared.ParseAmount(rows.UnbookedValidatorCash)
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
	if rows.UnreportedOrders, err = collectMapValues(ctx, k.Econ.UnreportedOrders); err != nil {
		return err
	}
	unbooked, err := k.Econ.UnbookedCash.Get(ctx)
	if err != nil && !errIsNotFound(err) {
		return err
	}
	rows.UnbookedValidatorCash = shared.NewAmount(unbooked)
	if len(rows.DispatchBases)+len(rows.RenewalGroups)+len(rows.ImmediatePaid)+len(rows.UnreportedOrders) != 0 || unbooked != 0 {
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
