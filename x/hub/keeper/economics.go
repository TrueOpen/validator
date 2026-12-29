package keeper

import (
	"context"
	"fmt"

	"cosmossdk.io/collections"
	storetypes "cosmossdk.io/store/types"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// This file holds what the economic model (Hub parameter schema version 4) adds
// to every service bond read: the bootstrap funds behind a node. With no
// bootstrap keeper, or below schema version 4, each helper returns the real
// amount alone, so every result is the one it was before.

// economicsHooks is shared by every value copy derived from one Keeper: the
// modules it points at are built after Hub.
type economicsHooks struct {
	bootstrap  types.BootstrapFunds
	bonds      types.ServiceBondObserver
	genesisDay types.GenesisDayReader
}

// SetEconomicsHooks is called once while the app is built. A chain without bootstrap
// funds and voting power by stake leaves bootstrap and bonds nil.
func (k Keeper) SetEconomicsHooks(bootstrap types.BootstrapFunds, bonds types.ServiceBondObserver, genesisDay types.GenesisDayReader) {
	k.economics.bootstrap, k.economics.bonds, k.economics.genesisDay = bootstrap, bonds, genesisDay
}

// CheckEconomicsWiring fails when the app left out SetEconomicsHooks. Without the day
// the spend years are counted from, every payment of the treasury would fail.
func (k Keeper) CheckEconomicsWiring() error {
	if k.economics.genesisDay == nil {
		return fmt.Errorf("hub: SetEconomicsHooks was not called with the genesis day")
	}
	return nil
}

// economicsHubParams returns the parameters, false below schema version 4. There
// the read costs no gas: gas_used is part of the block results every validator
// signs, and it stays what it was before this check existed.
func (k Keeper) economicsHubParams(ctx context.Context) (types.HubParamsV2, bool, error) {
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	meter := storetypes.NewInfiniteGasMeter()
	params, err := k.Params.Get(sdk.WrapSDKContext(sdkCtx.WithGasMeter(meter)))
	if err != nil || !params.EconomicsEnabled() {
		return types.HubParamsV2{}, false, err
	}
	sdkCtx.GasMeter().ConsumeGas(meter.GasConsumed(), "hub economics parameters")
	return params, true, nil
}

// economicsParams returns the economics group, false below schema version 4.
func (k Keeper) economicsParams(ctx context.Context) (types.EconomicsParamsV1, bool, error) {
	params, enabled, err := k.economicsHubParams(ctx)
	if err != nil || !enabled {
		return types.EconomicsParamsV1{}, false, err
	}
	return *params.Economics, true, nil
}

func (k Keeper) requireEconomics(ctx context.Context) (types.EconomicsParamsV1, error) {
	economics, enabled, err := k.economicsParams(ctx)
	if err != nil {
		return types.EconomicsParamsV1{}, err
	}
	if !enabled {
		return types.EconomicsParamsV1{}, errNeedsHubSchemaV4
	}
	return economics, nil
}

// blockSeconds is the block time in UNIX seconds, zero before the epoch.
func blockSeconds(ctx context.Context) uint64 {
	return uint64(max(sdk.UnwrapSDKContext(ctx).BlockTime().Unix(), 0))
}

func (k Keeper) readBootstrap(ctx context.Context, operator string, usable bool) (uint64, error) {
	if k.economics.bootstrap == nil {
		return 0, nil
	}
	if _, enabled, err := k.economicsParams(ctx); err != nil || !enabled {
		return 0, err
	}
	raw, _, err := k.requireCanonicalAddress("operator_address", operator)
	if err != nil {
		return 0, err
	}
	if usable {
		return k.economics.bootstrap.UsableBootstrapOf(ctx, raw, types.BootstrapRoleGPU)
	}
	return k.economics.bootstrap.BootstrapOf(ctx, raw, types.BootstrapRoleGPU)
}

// bootstrapBehind is the bootstrap amount a slash can reach.
func (k Keeper) bootstrapBehind(ctx context.Context, operator string) (uint64, error) {
	return k.readBootstrap(ctx, operator, false)
}

// waivedBond is what the chain credits every node with (no_bond.waived_bond). It admits
// a node like a bond, but nobody owns it: it is no part of what a slash can reach nor
// of what backs a Verifier. Without it the read costs no gas, as before it existed.
func (k Keeper) waivedBond(ctx context.Context) (uint64, error) {
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	meter := storetypes.NewInfiniteGasMeter()
	params, err := k.Params.Get(sdk.WrapSDKContext(sdkCtx.WithGasMeter(meter)))
	if err != nil {
		return 0, err
	}
	waived := params.WaivedBondUnits()
	if waived != 0 {
		sdkCtx.GasMeter().ConsumeGas(meter.GasConsumed(), "hub waived bond")
	}
	return waived, nil
}

// bondCredit is what counts like a bond of the node where a bond admits it: the
// bootstrap funds, usable ones only or all, and the waived bond.
func (k Keeper) bondCredit(ctx context.Context, operator string, usable bool) (uint64, error) {
	bootstrap, err := k.readBootstrap(ctx, operator, usable)
	if err != nil {
		return 0, err
	}
	waived, err := k.waivedBond(ctx)
	if err != nil {
		return 0, err
	}
	return checkedAdd(bootstrap, waived)
}

// usableBootstrap is the bootstrap amount that may back new work. A slot that
// waits to be taken back is not in it, so its node runs out of open orders.
func (k Keeper) usableBootstrap(ctx context.Context, operator string) (uint64, error) {
	return k.readBootstrap(ctx, operator, true)
}

// usableBootstrapEnd is the UNIX second from which usableBootstrap no longer
// counts, 0 without any.
func (k Keeper) usableBootstrapEnd(ctx context.Context, operator string) (uint64, error) {
	if k.economics.bootstrap == nil {
		return 0, nil
	}
	if _, enabled, err := k.economicsParams(ctx); err != nil || !enabled {
		return 0, err
	}
	raw, _, err := k.requireCanonicalAddress("operator_address", operator)
	if err != nil {
		return 0, err
	}
	return k.economics.bootstrap.UsableBootstrapEnd(ctx, raw, types.BootstrapRoleGPU)
}

// replaceBootstrapByDeposit gives back bootstrap funds for amount of the operator's
// own coins, one for one, before the deposit is booked. inForce is the part of the
// deposit that is in force at once, because it stands in for bootstrap funds that
// were. credit is what is left of them to back new work, and the waived bond.
func (k Keeper) replaceBootstrapByDeposit(ctx context.Context, operator string, amount uint64) (inForce, credit uint64, err error) {
	if credit, err = k.bondCredit(ctx, operator, true); err != nil || amount == 0 || k.economics.bootstrap == nil {
		return 0, credit, err
	}
	if _, enabled, err := k.economicsParams(ctx); err != nil || !enabled {
		return 0, credit, err
	}
	before, err := k.usableBootstrap(ctx, operator)
	if err != nil {
		return 0, 0, err
	}
	raw, _, err := k.requireCanonicalAddress("operator_address", operator)
	if err != nil {
		return 0, 0, err
	}
	replaced, err := k.economics.bootstrap.ReplaceBootstrapByDeposit(ctx, raw, types.BootstrapRoleGPU, amount)
	if err != nil {
		return 0, 0, err
	}
	// An expired slot backs nothing, so what replaces it waits like any deposit.
	inForce = min(replaced, before)
	return inForce, credit - inForce, nil
}

// CommittedServiceBond is the bond an operator has at stake: its own, what it is
// unbonding, and its usable bootstrap funds. A slash reaches the unbonding part, too.
// What has matured is left out: the operator can withdraw it at any time.
func (k Keeper) CommittedServiceBond(ctx context.Context, operatorAddress string) (uint64, error) {
	bond, err := k.GetServiceBondState(ctx, operatorAddress)
	if err != nil {
		return 0, err
	}
	total, err := k.usableBootstrap(ctx, bond.OperatorAddress)
	if err != nil {
		return 0, err
	}
	total = saturatingAdd(total, bond.ActiveBond)
	if bond.PendingUnbondingTotal == 0 {
		return total, nil
	}
	rows, err := k.serviceUnbondingsForOperator(ctx, bond.OperatorAddress)
	if err != nil {
		return 0, err
	}
	height := uint64(max(sdk.UnwrapSDKContext(ctx).BlockHeight(), 0))
	for _, row := range rows {
		if row.Matured(height, blockSeconds(ctx)) {
			continue
		}
		remaining, err := unwithdrawnServiceUnbondingAmount(row)
		if err != nil {
			return 0, err
		}
		total = saturatingAdd(total, remaining)
	}
	return total, nil
}

// effectiveServiceBond is the bond admission and dispatch count: the real bond
// in force in the epoch plus the usable bootstrap funds and the waived bond, and what
// is left of the sum after open reservations.
func (k Keeper) effectiveServiceBond(ctx context.Context, bond types.ServiceBondState, epoch uint64) (effective, available uint64, err error) {
	credit, err := k.bondCredit(ctx, bond.OperatorAddress, true)
	if err != nil {
		return 0, 0, err
	}
	return backedServiceBond(bond, epoch, credit)
}

// backedServiceBond is the single source of what candidate eligibility, unstake
// gating and reservations have left. Reserved liability may exceed the effective
// bond right after a slash; the rest is then zero and no reservation is released.
func backedServiceBond(bond types.ServiceBondState, epoch, credit uint64) (effective, available uint64, err error) {
	effective, err = checkedAdd(types.EffectiveActiveBond(bond, epoch), credit)
	if err != nil {
		return 0, 0, fmt.Errorf("effective service bond: %w", err)
	}
	if effective > bond.ReservedLiability {
		available = effective - bond.ReservedLiability
	}
	return effective, available, nil
}

// unstakeAllowance is how much real bond may start unbonding: the part of the
// effective real bond that bootstrap funds and the rest do not need for open
// reservations.
func (k Keeper) unstakeAllowance(ctx context.Context, bond types.ServiceBondState, epoch uint64) (uint64, error) {
	_, available, err := k.effectiveServiceBond(ctx, bond, epoch)
	if err != nil {
		return 0, err
	}
	return min(available, types.EffectiveActiveBond(bond, epoch)), nil
}

// zeroBondAllowed reports whether the operator may hold a zero real bond: under
// stakeless admission, or while bootstrap funds or the waived bond stand behind it.
func (k Keeper) zeroBondAllowed(ctx context.Context, operator string) (bool, error) {
	stakeless, err := k.stakelessAdmission(ctx)
	if err != nil || stakeless {
		return stakeless, err
	}
	credit, err := k.bondCredit(ctx, operator, false)
	return credit > 0, err
}

// zeroBondMayLive reports whether this bond keeps its status at a zero amount.
// A jailed node keeps it only on bootstrap funds or the waived bond.
func (k Keeper) zeroBondMayLive(ctx context.Context, bond types.ServiceBondState) (bool, error) {
	stakeless, err := k.stakelessAdmission(ctx)
	if err != nil {
		return false, err
	}
	live := types.IsLiveServiceBondStatus(bond.Status)
	if live && stakeless {
		return true, nil
	}
	if !live && bond.Status != types.ServiceBondStatusJailed {
		return false, nil
	}
	credit, err := k.bondCredit(ctx, bond.OperatorAddress, false)
	return credit > 0, err
}

// recordBondFloors writes the bond floor of each tier the operator meets for the
// first time. A later raise of the floor then does not take work away from it.
// The floors and the bond funders end when the operator has left.
func (k Keeper) recordBondFloors(ctx context.Context, bond *types.ServiceBondState) error {
	params, enabled, err := k.economicsHubParams(ctx)
	if err != nil || !enabled {
		return err
	}
	if bond.Status == types.ServiceBondStatusExited {
		bond.BondFloorSnapshots, bond.BondFunderAddresses = nil, nil
		return nil
	}
	if !types.IsCandidateEligibleBondStatus(bond.Status) {
		return nil
	}
	credit, err := k.bondCredit(ctx, bond.OperatorAddress, true)
	if err != nil {
		return err
	}
	// The amount staked counts, not the part already in force: a floor raised in
	// the epoch a new bond waits out must not catch it.
	held, err := checkedAdd(bond.ActiveBond, credit)
	if err != nil {
		return err
	}
	bond.BondFloorSnapshots, err = types.AddBondFloorSnapshots(
		bond.BondFloorSnapshots, params.Service.WorkerBondFloorByTier, held, candidatePoolContextHeight(ctx),
	)
	return err
}

// leaveBondFloors checks a withdrawal of a part of the real bond against the raised
// floors. A Worker that serves a tier under the lower floor it joined under can add to
// its bond or take out all of it, but not a part, until it meets the floor in force.
// One that goes below a floor in force gives up the lower floor of that tier.
func (k Keeper) leaveBondFloors(ctx context.Context, params types.HubParamsV2, bond *types.ServiceBondState, amount uint64) error {
	if !params.EconomicsEnabled() || amount >= bond.ActiveBond || len(bond.BondFloorSnapshots) == 0 {
		return nil
	}
	credit, err := k.bondCredit(ctx, bond.OperatorAddress, true)
	if err != nil {
		return err
	}
	held, err := checkedAdd(bond.ActiveBond, credit)
	if err != nil {
		return err
	}
	served, err := k.servedTiers(ctx, *bond)
	if err != nil {
		return err
	}
	terms := types.WorkerQuotaTerms{BondFloorByTier: params.Service.WorkerBondFloorByTier}
	joined := types.ServiceBondSnapshot{BondFloorSnapshots: bond.BondFloorSnapshots}
	var kept []types.BondFloorSnapshotV1
	for _, row := range bond.BondFloorSnapshots {
		floor, earlier := terms.BondFloor(row.ResourceTier), joined.BondFloorFor(terms, row.ResourceTier)
		if earlier < floor && held-amount < floor {
			if served[row.ResourceTier] && held >= earlier && held < floor {
				return types.ErrBelowRaisedBondFloor.Wrapf("tier %d now needs %d uto1, the node holds %d", row.ResourceTier, floor, held)
			}
			continue
		}
		kept = append(kept, row)
	}
	bond.BondFloorSnapshots = kept
	return nil
}

// servedTiers are the resource tiers of the models a Worker declares. The floors do
// not apply to a Verifier.
func (k Keeper) servedTiers(ctx context.Context, bond types.ServiceBondState) (map[uint32]bool, error) {
	served := map[uint32]bool{}
	if bond.RoleLock == types.ServiceRoleLockV1_SERVICE_ROLE_LOCK_V1_VERIFIER {
		return served, nil
	}
	supports, err := k.collectDeclaredSupports(ctx, bond.OperatorAddress)
	if err != nil {
		return nil, err
	}
	for _, support := range supports {
		if err := k.Profile.Walk(ctx, collections.NewPrefixedPairRange[shared.Hash32Key, uint32](support.ModelId),
			func(_ collections.Pair[shared.Hash32Key, uint32], profile types.ProfileState) (bool, error) {
				if profile.Status != types.ModelStatusDelisted {
					served[profile.ResourceTier] = true
				}
				return false, nil
			}); err != nil {
			return nil, err
		}
	}
	return served, nil
}

// notifyServiceBondChanged passes a changed active real bond on to voting power,
// from schema version 4 on. MigrateHubEconomics reports the bonds of before.
func (k Keeper) notifyServiceBondChanged(ctx context.Context, operator string, before, after uint64) error {
	if before == after || k.economics.bonds == nil {
		return nil
	}
	if _, enabled, err := k.economicsParams(ctx); err != nil || !enabled {
		return err
	}
	raw, _, err := k.requireCanonicalAddress("operator_address", operator)
	if err != nil {
		return err
	}
	return k.economics.bonds.OnServiceBondChanged(ctx, raw, after)
}

// barFromBootstrap ends the operator's bootstrap funds for good, at a permanent
// exit from the network.
func (k Keeper) barFromBootstrap(ctx context.Context, operator string) error {
	if k.economics.bootstrap == nil {
		return nil
	}
	if _, enabled, err := k.economicsParams(ctx); err != nil || !enabled {
		return err
	}
	raw, _, err := k.requireCanonicalAddress("operator_address", operator)
	if err != nil {
		return err
	}
	_, err = k.economics.bootstrap.SlashBootstrap(ctx, raw, types.BootstrapRoleGPU, 0, true)
	return err
}

// OnBootstrapChanged brings what Hub derives from an operator's bond in line
// after its bootstrap funds changed: support weight, candidate slot, dispatch
// weight and bond floors. The stakebook calls it after a grant and after a
// recall. It must not call it from SlashBootstrap or around CreditServiceBond:
// Hub is then in the middle of its own bond update and does this itself.
func (k Keeper) OnBootstrapChanged(ctx context.Context, operator sdk.AccAddress) error {
	address, err := k.addressCodec.BytesToString(operator)
	if err != nil {
		return err
	}
	bond, exists, err := k.loadServiceBond(ctx, address)
	if err != nil || !exists {
		return err
	}
	if _, live, err := k.loadCortexNode(ctx, address); err != nil || !live {
		return err
	}
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	cacheCtx, write := sdkCtx.CacheContext()
	cache := sdk.WrapSDKContext(cacheCtx)
	// A node whose bootstrap funds were all it had leaves with them, as one whose
	// bond was slashed away does.
	mayLive, err := k.zeroBondMayLive(cache, bond)
	if err != nil {
		return err
	}
	applyPostSlashBondStatus(&bond, mayLive)
	if err := k.afterBondBackingChange(cache, bond, sdkContextHeight(cacheCtx)); err != nil {
		return err
	}
	if bond.Status == types.ServiceBondStatusExited {
		if err := k.removeCortexIdentityOnTerminalBond(cache, address); err != nil {
			return err
		}
	}
	write()
	return nil
}

func (k Keeper) afterBondBackingChange(ctx context.Context, bond types.ServiceBondState, height uint64) error {
	if err := k.WriteServiceBondValue(ctx, types.NewServiceBondKey(bond.OperatorAddress), bond); err != nil {
		return err
	}
	if err := k.reconcileSupportsAfterBondChange(ctx, bond.OperatorAddress, bond.ActiveBond, height, types.ModelSupportDeactivateBondBelowMin); err != nil {
		return err
	}
	return k.syncCandidateSlotMembership(ctx, bond.OperatorAddress, height)
}

// CreditServiceBond moves amount from the sourceModule account into the
// holder's active bond. The stakebook uses it to turn matured rewards into the
// holder's own stake in place of the same amount of bootstrap funds, so the
// credit is in force at once: the total behind the holder does not grow. It
// fails, changing nothing, for a node that has left or is leaving.
func (k Keeper) CreditServiceBond(ctx context.Context, holder sdk.AccAddress, amount uint64, sourceModule string) error {
	if _, err := k.requireEconomics(ctx); err != nil {
		return err
	}
	if amount == 0 || sourceModule == "" || sourceModule == types.ServiceBondModuleName {
		return types.ErrInvalidServiceBond.Wrap("a positive amount and another module account are required")
	}
	operator, err := k.addressCodec.BytesToString(holder)
	if err != nil {
		return err
	}
	bond, exists, err := k.loadServiceBond(ctx, operator)
	if err != nil {
		return err
	}
	if !exists {
		return types.ErrServiceBondNotFound.Wrap(operator)
	}
	if !types.IsCandidateEligibleBondStatus(bond.Status) {
		return types.ErrInvalidServiceBond.Wrapf("a bond in status %s takes no credit", bond.Status)
	}
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	cacheCtx, write := sdkCtx.CacheContext()
	cache := sdk.WrapSDKContext(cacheCtx)
	height := sdkContextHeight(cacheCtx)
	epochLength, err := k.epochLengthBlocks(cache)
	if err != nil {
		return err
	}
	types.NormalizeEffectiveActiveBond(&bond, epochForHeight(height, epochLength))
	if bond.ActiveBond, err = checkedAdd(bond.ActiveBond, amount); err != nil {
		return fmt.Errorf("service bond amount: %w", err)
	}
	if bond.EffectiveActiveBond, err = checkedAdd(bond.EffectiveActiveBond, amount); err != nil {
		return fmt.Errorf("effective service bond amount: %w", err)
	}
	// bond_version stays: an order frozen on the bond before this credit pinned
	// the total behind the holder, which is the same after it.
	if err := bond.Validate(); err != nil {
		return err
	}
	if err := k.sendModuleToModule(cache, sourceModule, types.ServiceBondModuleName, amount); err != nil {
		return err
	}
	if err := k.afterBondBackingChange(cache, bond, height); err != nil {
		return err
	}
	emitServiceStakeChangedEventWithAmount(cache, bond, amount)
	write()
	return nil
}

// RealBondCoversDuties reports whether the holder can go on without its
// bootstrap funds: the real bond in force is at least the lowest bond on which it
// can still be given work, and at least its reserved liability. The stakebook
// then takes an expired slot back at once, however much work is open.
func (k Keeper) RealBondCoversDuties(ctx context.Context, holder sdk.AccAddress) (bool, error) {
	operator, err := k.addressCodec.BytesToString(holder)
	if err != nil {
		return false, err
	}
	bond, exists, err := k.loadServiceBond(ctx, operator)
	if err != nil || !exists || !types.IsCandidateEligibleBondStatus(bond.Status) {
		return false, err
	}
	params, err := k.Params.Get(ctx)
	if err != nil {
		return false, err
	}
	lowest, err := lowestWorkingBond(params, bond)
	if err != nil {
		return false, err
	}
	epoch := epochForHeight(sdkContextHeight(sdk.UnwrapSDKContext(ctx)), normalizedEpochLengthBlocks(params))
	inForce := types.EffectiveActiveBond(bond, epoch)
	return inForce >= lowest && inForce >= bond.ReservedLiability, nil
}

// lowestWorkingBond is the lowest bond on which the node can still be given work:
// the lowest tier floor for a Worker, service_bond_min_initial for a Verifier and
// where no tier has a floor. Stakeless admission excludes bootstrap funds.
func lowestWorkingBond(params types.HubParamsV2, bond types.ServiceBondState) (uint64, error) {
	lowest := uint64(0)
	if bond.RoleLock != types.ServiceRoleLockV1_SERVICE_ROLE_LOCK_V1_VERIFIER {
		terms := types.WorkerQuotaTerms{BondFloorByTier: params.Service.WorkerBondFloorByTier}
		joined := types.ServiceBondSnapshot{BondFloorSnapshots: bond.BondFloorSnapshots}
		for _, tier := range params.Service.WorkerBondFloorByTier {
			if floor := joined.BondFloorFor(terms, tier.ResourceTier); floor != 0 && (lowest == 0 || floor < lowest) {
				lowest = floor
			}
		}
	}
	if lowest != 0 {
		return lowest, nil
	}
	return types.AmountToUint64(params.Service.ServiceBondMinInitial, false)
}

// HasOpenServiceDuties reports whether an order, check, batch, audit or penalty
// that is not final still counts on the holder's bond. It fails when it cannot
// see the task module.
func (k Keeper) HasOpenServiceDuties(ctx context.Context, holder sdk.AccAddress) (bool, error) {
	operator, err := k.addressCodec.BytesToString(holder)
	if err != nil {
		return false, err
	}
	bond, exists, err := k.loadServiceBond(ctx, operator)
	if err != nil || !exists {
		return false, err
	}
	if bond.ReservedLiability != 0 {
		return true, nil
	}
	node, live, err := k.loadCortexNode(ctx, operator)
	if err != nil {
		return false, err
	}
	if live && (node.ActiveTaskLiabilityCount != 0 || node.PendingStageDutyCount != 0) {
		return true, nil
	}
	pending, err := k.hasPendingServiceKeyResponsibility(ctx, shared.ParticipantType_PARTICIPANT_TYPE_CORTEX, operator)
	if err != nil || pending {
		return pending, err
	}
	if k.workerSettlement == nil {
		return false, fmt.Errorf("the task module is not wired to this hub keeper")
	}
	return k.workerSettlement.WorkerHasOpenObligations(ctx, operator)
}
