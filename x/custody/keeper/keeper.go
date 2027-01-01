package keeper

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"cosmossdk.io/collections"
	"cosmossdk.io/core/address"
	"cosmossdk.io/core/store"
	"github.com/cosmos/cosmos-sdk/codec"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/custody/types"
	"github.com/TrueOpen/node/x/shared/modulekit"
	shared "github.com/TrueOpen/node/x/shared/types"
	shieldtypes "github.com/TrueOpen/node/x/shield/types"
)

type (
	// custodyKey is a custody id and a proposal id or a UTC day.
	custodyKey = collections.Pair[uint64, uint64]
	// queueKey is a time in UNIX seconds and a proposal id.
	queueKey = collections.Pair[uint64, uint64]
	// activeKey is a custody id, a proposer and a proposal id.
	activeKey = collections.Triple[uint64, string, uint64]
)

// Dependencies are the other keepers custody calls. Timelock and Issuance may be nil:
// the actions that need them are then refused.
type Dependencies struct {
	Account  types.AccountKeeper
	Bank     types.BankKeeper
	Hub      types.HubKeeper
	Timelock types.TimelockKeeper
	Issuance types.IssuanceKeeper
}

// lateDependencies holds what depinject cannot give, because x/task needs x/bank,
// which needs this module. All copies of the keeper share it.
type lateDependencies struct {
	penalties types.PenaltyReviewer
	workers   types.WorkerReviewer
}

// SetPenaltyReviewer is called once while the app is built.
func (k Keeper) SetPenaltyReviewer(reviewer types.PenaltyReviewer) { k.late.penalties = reviewer }

// SetWorkerReviewer is called once while the app is built.
func (k Keeper) SetWorkerReviewer(reviewer types.WorkerReviewer) { k.late.workers = reviewer }

// CheckReviewWiring fails when the app forgot SetPenaltyReviewer or SetWorkerReviewer.
// Without them no member could stop a wrong penalty or decide about frozen pay.
func (k Keeper) CheckReviewWiring() error {
	if k.late == nil || k.late.penalties == nil {
		return fmt.Errorf("custody: SetPenaltyReviewer was not called")
	}
	if k.late.workers == nil {
		return fmt.Errorf("custody: SetWorkerReviewer was not called")
	}
	return nil
}

// Keeper owns the shared accounts that need several members to agree.
type Keeper struct {
	deps  Dependencies
	late  *lateDependencies
	rules types.Rules

	Schema         collections.Schema
	Custodies      collections.Map[uint64, types.Custody]
	Proposals      collections.Map[uint64, types.CustodyProposal]
	DayUsages      collections.Map[custodyKey, types.CustodyDayUsage]
	Totals         collections.Map[uint64, types.CustodyTotals]
	NextProposalID collections.Item[uint64]

	// Derived from the rows above and rebuilt by InitGenesis.
	CustodyByAddress   collections.Map[[]byte, uint64]
	ProposalsByCustody collections.KeySet[custodyKey]
	ExecutionQueue     collections.KeySet[queueKey]
	ExpiryQueue        collections.KeySet[queueKey]
	ActiveProposals    collections.KeySet[activeKey]

	// LimitsFloor is, per account, the first proposal id after its limits were last
	// tightened. An older open proposal to set the limits is cancelled, see proposal.
	LimitsFloor collections.Map[uint64, uint64]
	// ResumeFloor is, per account, the first proposal id after it last stopped the
	// mints. An older open proposal to resume them is cancelled, see proposal.
	ResumeFloor collections.Map[uint64, uint64]
}

func NewKeeper(storeService store.KVStoreService, cdc codec.Codec, addressCodec address.Codec, deps Dependencies) Keeper {
	sb := collections.NewSchemaBuilder(storeService)
	pairKey := collections.PairKeyCodec(collections.Uint64Key, collections.Uint64Key)
	k := Keeper{
		deps:  deps,
		late:  &lateDependencies{},
		rules: types.PresetRules(),

		Custodies:      collections.NewMap(sb, types.CustodiesPrefix, "custodies", collections.Uint64Key, codec.CollValue[types.Custody](cdc)),
		Proposals:      collections.NewMap(sb, types.ProposalsPrefix, "proposals", collections.Uint64Key, codec.CollValue[types.CustodyProposal](cdc)),
		DayUsages:      collections.NewMap(sb, types.DayUsagesPrefix, "day_usages", pairKey, codec.CollValue[types.CustodyDayUsage](cdc)),
		Totals:         collections.NewMap(sb, types.TotalsPrefix, "totals", collections.Uint64Key, codec.CollValue[types.CustodyTotals](cdc)),
		NextProposalID: collections.NewItem(sb, types.NextProposalIDKey, "next_proposal_id", collections.Uint64Value),

		CustodyByAddress:   collections.NewMap(sb, types.CustodyByAddressPrefix, "custody_by_address", collections.BytesKey, collections.Uint64Value),
		ProposalsByCustody: collections.NewKeySet(sb, types.ProposalsByCustodyPrefix, "proposals_by_custody", pairKey),
		ExecutionQueue:     collections.NewKeySet(sb, types.ExecutionQueuePrefix, "execution_queue", pairKey),
		ExpiryQueue:        collections.NewKeySet(sb, types.ExpiryQueuePrefix, "expiry_queue", pairKey),
		ActiveProposals: collections.NewKeySet(sb, types.ActiveProposalsPrefix, "active_proposals",
			collections.TripleKeyCodec(collections.Uint64Key, shared.AddressStringKeyCodec{AddressCodec: addressCodec}, collections.Uint64Key)),
		LimitsFloor: collections.NewMap(sb, types.LimitsFloorPrefix, "limits_floor", collections.Uint64Key, collections.Uint64Value),
		ResumeFloor: collections.NewMap(sb, types.ResumeFloorPrefix, "resume_floor", collections.Uint64Key, collections.Uint64Value),
	}
	schema, err := sb.Build()
	if err != nil {
		panic(err)
	}
	k.Schema = schema
	return k
}

// denom is what the accounts hold and pay: the business denom of the chain.
func (k Keeper) denom(ctx context.Context) string {
	return k.deps.Hub.GetHubParams(sdk.UnwrapSDKContext(ctx)).BusinessDenom
}

func (k Keeper) InitGenesis(ctx context.Context, gs types.GenesisState) error {
	if err := gs.Validate(); err != nil {
		return err
	}
	if err := modulekit.ImportRows(ctx, "custodies", k.Custodies, gs.Custodies,
		func(v types.Custody) uint64 { return v.Id }); err != nil {
		return err
	}
	chainID := sdk.UnwrapSDKContext(ctx).ChainID()
	for _, custody := range gs.Custodies {
		if err := k.rules.ValidateThreshold(chainID, len(custody.MemberAddresses), custody.Threshold); err != nil {
			return fmt.Errorf("custody %d: %w", custody.Id, err)
		}
		if err := k.CustodyByAddress.Set(ctx, types.CustodyAddress(custody.Id), custody.Id); err != nil {
			return err
		}
	}
	if err := modulekit.ImportRows(ctx, "proposals", k.Proposals, gs.Proposals,
		func(v types.CustodyProposal) uint64 { return v.Id }); err != nil {
		return err
	}
	for i, proposal := range gs.Proposals {
		if err := k.indexProposal(ctx, proposal); err != nil {
			return fmt.Errorf("proposals[%d]: %w", i, err)
		}
	}
	if err := modulekit.ImportRows(ctx, "day_usages", k.DayUsages, gs.DayUsages,
		func(v types.CustodyDayUsage) custodyKey { return collections.Join(v.CustodyId, v.Day) }); err != nil {
		return err
	}
	if err := modulekit.ImportRows(ctx, "totals", k.Totals, gs.Totals,
		func(v types.CustodyTotals) uint64 { return v.CustodyId }); err != nil {
		return err
	}
	return k.NextProposalID.Set(ctx, gs.NextProposalId)
}

func (k Keeper) ExportGenesis(ctx context.Context) (*types.GenesisState, error) {
	gs := &types.GenesisState{}
	var err error
	if gs.Custodies, err = modulekit.ExportRows(ctx, "custodies", k.Custodies); err != nil {
		return nil, err
	}
	if gs.Proposals, err = modulekit.ExportRows(ctx, "proposals", k.Proposals); err != nil {
		return nil, err
	}
	for i, p := range gs.Proposals {
		if p, err = k.superseded(ctx, p); err != nil {
			return nil, err
		}
		if p.Status != gs.Proposals[i].Status {
			p.FinishedHeight = uint64(sdk.UnwrapSDKContext(ctx).BlockHeight())
			gs.Proposals[i] = p
		}
	}
	if gs.DayUsages, err = modulekit.ExportRows(ctx, "day_usages", k.DayUsages); err != nil {
		return nil, err
	}
	if gs.Totals, err = modulekit.ExportRows(ctx, "totals", k.Totals); err != nil {
		return nil, err
	}
	if gs.NextProposalId, err = k.NextProposalID.Get(ctx); err != nil {
		return nil, err
	}
	return gs, nil
}

// IsCustodyAccount reports whether addr is the address of a custody account.
func (k Keeper) IsCustodyAccount(ctx context.Context, addr sdk.AccAddress) (bool, error) {
	if len(addr) == 0 {
		return false, nil
	}
	return k.CustodyByAddress.Has(ctx, addr)
}

// IsCustodySigner reports whether address is a current member or the hot operator of
// a custody account. Accounts come only from genesis, so there are few.
func (k Keeper) IsCustodySigner(ctx context.Context, address string) (bool, error) {
	found := false
	err := k.Custodies.Walk(ctx, nil, func(_ uint64, custody types.Custody) (bool, error) {
		found = address != "" && (custody.Limits.HotOperatorAddress == address || slices.Contains(custody.MemberAddresses, address))
		return found, nil
	})
	return found, err
}

// openAccounts gives each new signer an account in x/auth. Without one its first
// transaction is refused, and it may have no tokens that would open one.
func (k Keeper) openAccounts(ctx context.Context, addresses ...string) error {
	for _, value := range addresses {
		if value == "" {
			continue
		}
		address, err := types.ParseAddress("address", value)
		if err != nil {
			return err
		}
		if !k.deps.Account.HasAccount(ctx, address) {
			k.deps.Account.SetAccount(ctx, k.deps.Account.NewAccountWithAddress(ctx, address))
		}
	}
	return nil
}

// CheckSeat refuses address for a power that a chain with real value must not leave
// to one key. There it has to be a custody account with enough members and a high
// enough threshold that may take the actions in needs. Other chains take any address.
func (k Keeper) CheckSeat(ctx context.Context, address string, needs ...types.CustodyActionKind) error {
	if !shieldtypes.RequiresMainnetSafeguards(sdk.UnwrapSDKContext(ctx).ChainID()) {
		return nil
	}
	_, err := k.SeatAccount(ctx, address, needs...)
	return err
}

// SeatAccount returns the custody account at address if it may take the actions in
// needs and has the members and the threshold this chain asks for.
func (k Keeper) SeatAccount(ctx context.Context, address string, needs ...types.CustodyActionKind) (types.Custody, error) {
	var none types.Custody
	holder, err := types.ParseAddress("address", address)
	if err != nil {
		return none, types.ErrNotFound.Wrapf("%q is not a custody account", address)
	}
	id, err := k.CustodyByAddress.Get(ctx, holder)
	if errors.Is(err, collections.ErrNotFound) {
		return none, types.ErrNotFound.Wrapf("%q is not a custody account", address)
	}
	if err != nil {
		return none, err
	}
	account, err := k.custody(ctx, id)
	if err != nil {
		return none, err
	}
	if err := k.rules.ValidateThreshold(sdk.UnwrapSDKContext(ctx).ChainID(), len(account.MemberAddresses), account.Threshold); err != nil {
		return none, fmt.Errorf("custody %d: %w", id, err)
	}
	for _, action := range needs {
		if !slices.Contains(account.AllowedActions, action) {
			return none, types.ErrActionNotAllowed.Wrapf("custody %d may not %s", id, action)
		}
	}
	return account, nil
}

func (k Keeper) custody(ctx context.Context, id uint64) (types.Custody, error) {
	custody, err := k.Custodies.Get(ctx, id)
	if errors.Is(err, collections.ErrNotFound) {
		return custody, types.ErrNotFound.Wrapf("custody %d", id)
	}
	return custody, err
}

// proposal returns a proposal with the status it has now. That is CANCELLED, with a
// finished_height of zero, for one that a tightening of the limits or a new stop of the
// mints closed and whose row was not rewritten yet.
func (k Keeper) proposal(ctx context.Context, id uint64) (types.CustodyProposal, error) {
	proposal, err := k.Proposals.Get(ctx, id)
	if errors.Is(err, collections.ErrNotFound) {
		return proposal, types.ErrNotFound.Wrapf("proposal %d", id)
	}
	if err != nil {
		return proposal, err
	}
	return k.superseded(ctx, proposal)
}

// superseded cancels p if it would set the limits and the account tightened them
// after it was written, or if it would resume the mints and they were stopped again
// since. Both are urgent and have to fit into the gas of one transaction whatever
// else is open, so they write only LimitsFloor or ResumeFloor.
func (k Keeper) superseded(ctx context.Context, p types.CustodyProposal) (types.CustodyProposal, error) {
	if !p.Active() {
		return p, nil
	}
	var floors collections.Map[uint64, uint64]
	switch p.Kind {
	case types.CustodyActionKind_CUSTODY_ACTION_KIND_SET_LIMITS:
		floors = k.LimitsFloor
	case types.CustodyActionKind_CUSTODY_ACTION_KIND_RESUME_ISSUANCE:
		floors = k.ResumeFloor
	default:
		return p, nil
	}
	floor, err := floors.Get(ctx, p.CustodyId)
	if errors.Is(err, collections.ErrNotFound) {
		return p, nil
	}
	if err == nil && p.Id < floor {
		p.Status = types.CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_CANCELLED
	}
	return p, err
}

// closeSuperseded writes what superseded found into the state.
func (k Keeper) closeSuperseded(ctx context.Context, p types.CustodyProposal) error {
	reason := "the limits were tightened"
	if p.Kind == types.CustodyActionKind_CUSTODY_ACTION_KIND_RESUME_ISSUANCE {
		reason = "the mints were stopped again"
	}
	return k.closeProposal(ctx, p, p.Status, reason)
}

// indexProposal writes every index row of a stored proposal.
func (k Keeper) indexProposal(ctx context.Context, p types.CustodyProposal) error {
	if err := k.ProposalsByCustody.Set(ctx, collections.Join(p.CustodyId, p.Id)); err != nil {
		return err
	}
	if !p.Active() {
		return nil
	}
	if err := k.ActiveProposals.Set(ctx, collections.Join3(p.CustodyId, p.ProposerAddress, p.Id)); err != nil {
		return err
	}
	if err := k.ExpiryQueue.Set(ctx, collections.Join(p.ExpiresTime, p.Id)); err != nil {
		return err
	}
	if p.Status == types.CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_WAITING {
		return k.ExecutionQueue.Set(ctx, collections.Join(p.ExecutableTime, p.Id))
	}
	return nil
}

// closeProposal stores the final status and takes the proposal out of the
// queues. ProposalsByCustody keeps it for the queries.
func (k Keeper) closeProposal(ctx context.Context, p types.CustodyProposal, status types.CustodyProposalStatus, reason string) error {
	if err := k.ActiveProposals.Remove(ctx, collections.Join3(p.CustodyId, p.ProposerAddress, p.Id)); err != nil {
		return err
	}
	if err := k.ExpiryQueue.Remove(ctx, collections.Join(p.ExpiresTime, p.Id)); err != nil {
		return err
	}
	if err := k.ExecutionQueue.Remove(ctx, collections.Join(p.ExecutableTime, p.Id)); err != nil {
		return err
	}
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	p.Status = status
	p.FinishedHeight = uint64(sdkCtx.BlockHeight())
	if status == types.CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_FAILED {
		p.FailureReason = reason
	}
	if err := k.Proposals.Set(ctx, p.Id, p); err != nil {
		return err
	}
	if status == types.CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_EXECUTED {
		return nil // execute reports it
	}
	return sdkCtx.EventManager().EmitTypedEvent(&types.EventCustodyProposalClosed{
		CustodyId: p.CustodyId, ProposalId: p.Id, Status: status, Reason: reason,
	})
}

// unixTime is the block time in UNIX seconds.
func unixTime(ctx context.Context) (uint64, error) {
	seconds := sdk.UnwrapSDKContext(ctx).BlockTime().Unix()
	if seconds < 0 {
		return 0, types.ErrInvalidBlockTime
	}
	return uint64(seconds), nil
}
