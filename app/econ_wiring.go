package app

import (
	"context"
	"errors"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"
	govkeeper "github.com/cosmos/cosmos-sdk/x/gov/keeper"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	stakingkeeper "github.com/cosmos/cosmos-sdk/x/staking/keeper"

	custodykeeper "github.com/TrueOpen/node/x/custody/keeper"
	custodytypes "github.com/TrueOpen/node/x/custody/types"
	emissionkeeper "github.com/TrueOpen/node/x/emission/keeper"
	emissiontypes "github.com/TrueOpen/node/x/emission/types"
	hubkeeper "github.com/TrueOpen/node/x/hub/keeper"
	shieldtypes "github.com/TrueOpen/node/x/shield/types"
	stakebookkeeper "github.com/TrueOpen/node/x/stakebook/keeper"
	taskkeeper "github.com/TrueOpen/node/x/task/keeper"
	tasktypes "github.com/TrueOpen/node/x/task/types"
	timelockkeeper "github.com/TrueOpen/node/x/timelock/keeper"
	timelocktypes "github.com/TrueOpen/node/x/timelock/types"
)

// The economic modules reach these keepers through a type assertion or an
// optional input. A changed signature would drop the connection without an
// error, so it must not compile.
var (
	_ emissiontypes.HubPoolKeeper        = hubkeeper.Keeper{}
	_ emissiontypes.SupplyReader         = NativeTokenIssuer{}
	_ emissiontypes.ValidatorStakeKeeper = stakebookkeeper.Keeper{}
	_ emissiontypes.RewardCompounder     = stakebookkeeper.Keeper{}
	_ custodytypes.TimelockKeeper        = timelockkeeper.Keeper{}
	_ custodytypes.BuilderPayeeKeeper    = emissionkeeper.Keeper{}
	_ custodytypes.BootstrapReader       = stakebookkeeper.Keeper{}
)

// wireEconModules connects the economic modules to keepers depinject cannot
// give them, because those keepers depend on the modules themselves.
func (app *App) wireEconModules(stakebookHub StakebookHub) error {
	stakebookHub.connect(app.TaskKeeper)
	app.TaskKeeper.SetEconHooks(app.taskEconHooks())
	if err := app.TaskKeeper.CheckEconHooks(); err != nil {
		return err
	}
	app.HubKeeper.SetEconomicsHooks(app.StakebookKeeper, app.StakebookKeeper, app.EmissionKeeper)
	if err := app.HubKeeper.CheckEconomicsWiring(); err != nil {
		return err
	}
	app.StakebookKeeper.SetVotingReaders(app.CustodyKeeper, openProposals{app.GovKeeper})
	if err := app.StakebookKeeper.CheckVotingWiring(); err != nil {
		return err
	}
	app.StakebookKeeper.SetProposalSource(govProposals{app.GovKeeper})
	if err := app.StakebookKeeper.CheckProposalWiring(); err != nil {
		return err
	}
	app.installStakeTally()
	app.CustodyKeeper.SetPenaltyReviewer(penaltyReviewer{taskkeeper.NewMsgServerImpl(app.TaskKeeper)})
	if err := app.CustodyKeeper.CheckPenaltyWiring(); err != nil {
		return err
	}
	app.TimelockKeeper.SetCancellerCheck(app.checkSeat(
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_CANCEL_TIMELOCKED, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_VETO_EMERGENCY,
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_ACCEPT_CANCELLER,
	))
	app.TimelockKeeper.SetEmergencyDeps(timelockkeeper.EmergencyDeps{
		Upgrades: app.UpgradeKeeper, Seats: emergencySeats{app.CustodyKeeper}, Validators: emergencyValidators{app.StakingKeeper},
	})
	if err := app.TimelockKeeper.CheckWiring(); err != nil {
		return err
	}
	app.StakebookKeeper.SetBootstrapOperatorCheck(app.checkSeat(
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_ALLOCATE_BOOTSTRAP, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_RECALL_BOOTSTRAP,
	))
	if err := app.StakebookKeeper.CheckBootstrapWiring(); err != nil {
		return err
	}
	app.StakebookKeeper.SetOperatorLinks(app.StakingKeeper, app.EmissionKeeper)
	return app.StakebookKeeper.CheckOperatorWiring()
}

// checkSeat returns what keeps a power with several people on a chain with real value,
// also after governance changes who holds it. The holder must be able to take needs.
func (app *App) checkSeat(needs ...custodytypes.CustodyActionKind) func(context.Context, string) error {
	return func(ctx context.Context, address string) error {
		return app.CustodyKeeper.CheckSeat(ctx, address, needs...)
	}
}

// emergencySeats finds the accounts of the lane for emergency upgrades in x/custody.
type emergencySeats struct {
	custody interface {
		SeatAccount(ctx context.Context, address string, needs ...custodytypes.CustodyActionKind) (custodytypes.Custody, error)
	}
}

func (s emergencySeats) EmergencyFoundation(ctx context.Context) (timelocktypes.EmergencySeat, error) {
	seat, err := s.seat(ctx, custodytypes.CustodyAddress(timelocktypes.EmergencyFoundationCustodyID).String(),
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_PROPOSE_EMERGENCY)
	// The rules of x/custody ask for the same today. The lane does not rely on them.
	if err == nil && shieldtypes.RequiresMainnetSafeguards(sdk.UnwrapSDKContext(ctx).ChainID()) &&
		(len(seat.Members) < timelocktypes.EmergencyMinFoundationMembers || seat.Threshold < timelocktypes.EmergencyMinFoundationThreshold) {
		return seat, custodytypes.ErrActionNotAllowed.Wrapf("%d of %d members are too few for an emergency upgrade", seat.Threshold, len(seat.Members))
	}
	return seat, err
}

func (s emergencySeats) EmergencyCanceller(ctx context.Context, address string) (timelocktypes.EmergencySeat, error) {
	return s.seat(ctx, address, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_VETO_EMERGENCY)
}

func (s emergencySeats) seat(ctx context.Context, address string, needs custodytypes.CustodyActionKind) (timelocktypes.EmergencySeat, error) {
	account, err := s.custody.SeatAccount(ctx, address, needs)
	return timelocktypes.EmergencySeat{
		CustodyID: account.Id, Address: account.Address, Members: account.MemberAddresses,
		Threshold: account.Threshold, MemberVersion: account.MemberVersion,
	}, err
}

// emergencyValidators lists the validators of x/staking.
type emergencyValidators struct{ staking *stakingkeeper.Keeper }

// EmergencyValidators returns the bonded validators, and those that are jailed and still
// have a stake. A validator that is out for good has none. The power is the one of the
// last block, which a jailed validator keeps until x/staking ended the block.
func (v emergencyValidators) EmergencyValidators(ctx context.Context) ([]timelocktypes.EmergencyValidator, error) {
	all, err := v.staking.GetAllValidators(ctx)
	if err != nil {
		return nil, err
	}
	var validators []timelocktypes.EmergencyValidator
	for _, validator := range all {
		active := validator.IsBonded() && !validator.IsJailed()
		if !active && (!validator.IsJailed() || !validator.DelegatorShares.IsPositive()) {
			continue
		}
		operator, err := sdk.ValAddressFromBech32(validator.OperatorAddress)
		if err != nil {
			return nil, err
		}
		power, err := v.staking.GetLastValidatorPower(ctx, operator)
		if err != nil {
			return nil, err
		}
		validators = append(validators, timelocktypes.EmergencyValidator{
			Address: sdk.AccAddress(operator).String(), Active: active, Power: uint64(max(power, 0)),
		})
	}
	return validators, nil
}

// penaltyReviewer sends what the members of a custody account decided through the
// messages of x/task, which check that the account is the cheat review authority.
type penaltyReviewer struct{ task tasktypes.MsgServer }

func (r penaltyReviewer) ReviewPenaltiesFor(ctx context.Context, authority string, review custodytypes.CustodyReviewPenalties) error {
	var action tasktypes.PendingCheatResolutionActionV1
	switch review.Decision {
	case custodytypes.CustodyPenaltyDecision_CUSTODY_PENALTY_DECISION_CANCEL:
		action = tasktypes.PendingCheatResolutionActionV1_PENDING_CHEAT_RESOLUTION_ACTION_V1_CANCEL
	case custodytypes.CustodyPenaltyDecision_CUSTODY_PENALTY_DECISION_HOLD:
		action = tasktypes.PendingCheatResolutionActionV1_PENDING_CHEAT_RESOLUTION_ACTION_V1_HOLD
	default:
		return custodytypes.ErrInvalidAction.Wrap(review.Decision.String())
	}
	switch review.PenaltyKind {
	case custodytypes.CustodyPenaltyKind_CUSTODY_PENALTY_KIND_CHEAT_EFFECT:
		_, err := r.task.ResolvePendingCheatEffect(ctx, &tasktypes.MsgResolvePendingCheatEffect{
			Authority: authority, EffectIds: review.PenaltyIds, Action: action, Reason: review.Reason,
		})
		return err
	case custodytypes.CustodyPenaltyKind_CUSTODY_PENALTY_KIND_VERIFIER:
		_, err := r.task.ResolveVerifierPenalty(ctx, &tasktypes.MsgResolveVerifierPenalty{
			Authority: authority, PenaltyIds: review.PenaltyIds, Action: action, Reason: review.Reason,
		})
		return err
	default:
		return custodytypes.ErrInvalidAction.Wrap(review.PenaltyKind.String())
	}
}

// openProposals reads the state of a proposal in x/gov.
type openProposals struct{ gov *govkeeper.Keeper }

// IsProposalOpen is true during the deposit and the voting period, and false
// for a proposal that ended or that x/gov removed.
func (p openProposals) IsProposalOpen(ctx context.Context, proposalID uint64) (bool, error) {
	proposal, err := p.gov.Proposals.Get(ctx, proposalID)
	if errors.Is(err, collections.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return proposal.Status == govv1.StatusDepositPeriod || proposal.Status == govv1.StatusVotingPeriod, nil
}
