package app

import (
	"context"

	sdk "github.com/cosmos/cosmos-sdk/types"
	stakingkeeper "github.com/cosmos/cosmos-sdk/x/staking/keeper"

	custodytypes "github.com/TrueOpen/node/x/custody/types"
	shieldtypes "github.com/TrueOpen/node/x/shield/types"
	taskkeeper "github.com/TrueOpen/node/x/task/keeper"
	tasktypes "github.com/TrueOpen/node/x/task/types"
	timelockkeeper "github.com/TrueOpen/node/x/timelock/keeper"
	timelocktypes "github.com/TrueOpen/node/x/timelock/types"
)

// x/custody asks for this keeper by an interface. A changed signature must not compile.
var _ custodytypes.TimelockKeeper = timelockkeeper.Keeper{}

// treasuryYearsFrom counts the spend years of the treasury from 2026-01-01, in days
// since 1970. A spend year has 365 days, so it follows the calendar for a long time.
type treasuryYearsFrom struct{}

const treasuryFirstDay = uint64(20_454)

func (treasuryYearsFrom) GenesisDay(context.Context) (uint64, error) { return treasuryFirstDay, nil }

// wireEconModules connects keepers depinject cannot give each other, because they
// depend on one another.
func (app *App) wireEconModules() error {
	app.TaskKeeper.SetEconHooks(taskkeeper.EconHooks{
		Review: reviewAuthority{app.CustodyKeeper}, KeepsV1On: shieldtypes.RequiresMainnetSafeguards,
	})
	if err := app.TaskKeeper.CheckGovernanceHooks(); err != nil {
		return err
	}
	app.HubKeeper.SetEconomicsHooks(nil, nil, treasuryYearsFrom{})
	if err := app.HubKeeper.CheckEconomicsWiring(); err != nil {
		return err
	}
	app.installMajorityTally()
	taskMsgs := taskkeeper.NewMsgServerImpl(app.TaskKeeper)
	app.CustodyKeeper.SetPenaltyReviewer(penaltyReviewer{taskMsgs})
	app.CustodyKeeper.SetWorkerReviewer(workerReviewer{msgs: taskMsgs, task: app.TaskKeeper, hub: app.HubKeeper})
	if err := app.CustodyKeeper.CheckReviewWiring(); err != nil {
		return err
	}
	app.TimelockKeeper.SetCancellerCheck(app.checkSeat(
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_CANCEL_TIMELOCKED, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_VETO_EMERGENCY,
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_ACCEPT_CANCELLER,
	))
	app.TimelockKeeper.SetEmergencyDeps(timelockkeeper.EmergencyDeps{
		Upgrades: app.UpgradeKeeper, Seats: emergencySeats{app.CustodyKeeper}, Validators: emergencyValidators{app.StakingKeeper},
	})
	return app.TimelockKeeper.CheckWiring()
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
