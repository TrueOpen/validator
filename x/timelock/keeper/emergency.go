package keeper

import (
	"context"
	"errors"
	"slices"

	"cosmossdk.io/collections"
	upgradetypes "cosmossdk.io/x/upgrade/types"
	sdk "github.com/cosmos/cosmos-sdk/types"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/timelock/types"
)

// The emergency lane replaces the binary without a vote and without the delay of the
// timelock. Three things have to come together: the foundation's custody account
// proposes, more than two thirds of the validators agree, and the canceller does not
// refuse during a wait. It carries the name and the digests of the binaries and nothing
// else: no message, no amount, no parameter.
//
// x/upgrade is not touched before the wait is over. It has one place for a plan and does
// not know who wrote it, so every step here compares the whole plan.

// UpgradePlans is the part of x/upgrade the lane needs.
type UpgradePlans interface {
	GetUpgradePlan(ctx context.Context) (upgradetypes.Plan, error)
	ScheduleUpgrade(ctx context.Context, plan upgradetypes.Plan) error
	ClearUpgradePlan(ctx context.Context) error
	GetDoneHeight(ctx context.Context, name string) (int64, error)
	GetLastCompletedUpgrade(ctx context.Context) (string, int64, error)
	// HasHandler reads this binary, not the chain. Nodes with another binary would
	// answer differently, so only the proposal may ask it.
	HasHandler(name string) bool
}

// EmergencySeats finds the custody accounts of the lane. Each function fails for an
// account that may not take the part.
type EmergencySeats interface {
	EmergencyFoundation(ctx context.Context) (types.EmergencySeat, error)
	EmergencyCanceller(ctx context.Context, address string) (types.EmergencySeat, error)
}

// EmergencyValidators lists the validators that have not left, in any order.
type EmergencyValidators interface {
	EmergencyValidators(ctx context.Context) ([]types.EmergencyValidator, error)
}

// EmergencyDeps is what the lane needs of other modules.
type EmergencyDeps struct {
	Upgrades   UpgradePlans
	Seats      EmergencySeats
	Validators EmergencyValidators
}

// SetEmergencyDeps connects the emergency lane. The application calls it once while it
// is built.
func (k Keeper) SetEmergencyDeps(deps EmergencyDeps) { k.late.emergency = deps }

// lane returns the state of the lane, and false when nothing was ever proposed.
func (k Keeper) lane(ctx context.Context) (types.EmergencyLaneState, bool, error) {
	lane, err := k.Emergency.Get(ctx)
	if errors.Is(err, collections.ErrNotFound) {
		return types.EmergencyLaneState{NextId: 1}, false, nil
	}
	return lane, err == nil, err
}

func (k Keeper) countEmergency(ctx context.Context, upgrade types.EmergencyUpgrade) (types.EmergencyTally, error) {
	validators, err := k.late.emergency.Validators.EmergencyValidators(ctx)
	if err != nil {
		return types.EmergencyTally{}, err
	}
	tally := upgrade.CountEmergency(validators)
	if upgrade.AgreedHeight != 0 {
		seconds, blocks := upgrade.Wait()
		tally.EarliestPlanTime, tally.EarliestPlanHeight = upgrade.AgreedTime+seconds, upgrade.AgreedHeight+blocks
	}
	return tally, nil
}

// upgradePlan returns the plan in force, with an empty name when there is none.
func (k Keeper) upgradePlan(ctx context.Context) (upgradetypes.Plan, error) {
	plan, err := k.late.emergency.Upgrades.GetUpgradePlan(ctx)
	if errors.Is(err, upgradetypes.ErrNoUpgradePlanFound) {
		return upgradetypes.Plan{}, nil
	}
	return plan, err
}

func samePlan(a, b upgradetypes.Plan) bool {
	return a.Name == b.Name && a.Height == b.Height && a.Info == b.Info
}

func clock(ctx context.Context) (now, height uint64, err error) {
	if now, err = blockUnix(ctx); err != nil {
		return 0, 0, err
	}
	height, err = blockHeight(ctx)
	return now, height, err
}

// ProposeEmergencyFor opens an emergency upgrade to the validators in the name of
// foundation. x/custody calls it when enough members of the account agreed; the caller
// must have authenticated the address.
func (k Keeper) ProposeEmergencyFor(ctx context.Context, foundation string, content types.EmergencyUpgradeContentV1) error {
	chainID := sdk.UnwrapSDKContext(ctx).ChainID()
	params, err := k.Params.Get(ctx)
	if err != nil {
		return err
	}
	if !params.EmergencyLaneOpen(chainID) {
		return types.ErrEmergencyClosed
	}
	deps := k.late.emergency
	proposer, err := deps.Seats.EmergencyFoundation(ctx)
	if err != nil {
		return types.ErrEmergencySeat.Wrapf("the foundation: %s", err)
	}
	if foundation != proposer.Address {
		return types.ErrEmergencySeat.Wrapf("%q does not propose", foundation)
	}
	if params.CancellerAddress == "" {
		return types.ErrEmergencySeat.Wrap("there is no canceller who could refuse")
	}
	canceller, err := deps.Seats.EmergencyCanceller(ctx, params.CancellerAddress)
	if err != nil {
		return types.ErrEmergencySeat.Wrapf("the canceller: %s", err)
	}
	if err := content.Validate(); err != nil {
		return types.ErrInvalidEmergency.Wrap(err.Error())
	}
	now, height, err := clock(ctx)
	if err != nil {
		return err
	}
	lane, _, err := k.lane(ctx)
	if err != nil {
		return err
	}
	if lane.Latest.Open() {
		return types.ErrEmergencyBusy.Wrapf("%d is still open", lane.Latest.Id)
	}
	if now < lane.CooldownUntilTime {
		return types.ErrEmergencyBusy.Wrapf("the next one can follow at %d", lane.CooldownUntilTime)
	}
	recent := make([]uint64, 0, types.EmergencyMaxRecentProposals)
	for _, at := range lane.RecentProposalTimes {
		if now < at+types.EmergencyProposalPeriodSeconds {
			recent = append(recent, at)
		}
	}
	if len(recent) >= types.EmergencyMaxRecentProposals {
		return types.ErrEmergencyBusy.Wrapf("%d were proposed since %d", len(recent), recent[0])
	}
	program, err := content.ProgramHash()
	if err != nil {
		return err
	}
	if slices.ContainsFunc(lane.Refusals, func(refusal types.EmergencyRefusalV1) bool { return refusal.ProgramHash == program }) {
		return types.ErrEmergencyRefused
	}
	// x/upgrade stops the chain at the next block when a plan waits for a handler the
	// running binary already has.
	if deps.Upgrades.HasHandler(content.Name) {
		return types.ErrInvalidEmergency.Wrapf("this binary already has the upgrade %q", content.Name)
	}
	if done, err := deps.Upgrades.GetDoneHeight(ctx, content.Name); err != nil {
		return err
	} else if done != 0 {
		return types.ErrInvalidEmergency.Wrapf("the upgrade %q was done at %d", content.Name, done)
	}
	plan, err := k.upgradePlan(ctx)
	if err != nil {
		return err
	}
	if replaced, _ := content.ReplacedPlan(); !samePlan(plan, replaced) {
		return types.ErrInvalidEmergency.Wrapf("replaces_name, replaces_height and replaces_info must name the plan in force, %q at %d", plan.Name, plan.Height)
	}

	upgrade := types.EmergencyUpgrade{
		Id: lane.NextId, Content: content, Status: types.EmergencyStatus_EMERGENCY_STATUS_SIGNING,
		ProposedTime: now, ProposedHeight: height, SameGroup: types.SameGroup(canceller, proposer),
	}
	if upgrade.ContentHash, err = content.Hash(chainID, upgrade.Id); err != nil {
		return err
	}
	validators, err := deps.Validators.EmergencyValidators(ctx)
	if err != nil {
		return err
	}
	upgrade.ValidatorCount = uint32(len(validators))
	for _, validator := range validators {
		if validator.Active {
			upgrade.Signers = append(upgrade.Signers, types.EmergencySignerV1{ValidatorAddress: validator.Address})
		}
	}
	if needed := upgrade.CountEmergency(validators).Needed; uint64(len(upgrade.Signers)) < uint64(needed) {
		return types.ErrInvalidEmergency.Wrapf("%d of %d validators are active and %d have to agree", len(upgrade.Signers), len(validators), needed)
	}
	slices.SortFunc(upgrade.Signers, func(a, b types.EmergencySignerV1) int {
		if a.ValidatorAddress < b.ValidatorAddress {
			return -1
		}
		return 1
	})
	next, overflow := shared.CheckedAddUint64(lane.NextId, 1)
	if overflow {
		return types.ErrInvariantBroken.Wrap("emergency id overflow")
	}
	lane.NextId, lane.Latest, lane.RecentProposalTimes = next, &upgrade, append(recent, now)
	if err := k.Emergency.Set(ctx, lane); err != nil {
		return err
	}
	return emitTypedEvent(ctx, &types.EventEmergencyProposed{
		EmergencyId: upgrade.Id, ContentHash: upgrade.ContentHash, Name: content.Name, SigningEndsTime: now + types.EmergencySigningSeconds,
	})
}

// openEmergency returns the lane when its latest upgrade is id and has one of the
// statuses.
func (k Keeper) openEmergency(ctx context.Context, id uint64, statuses ...types.EmergencyStatus) (types.EmergencyLaneState, error) {
	lane, _, err := k.lane(ctx)
	if err != nil {
		return lane, err
	}
	if lane.Latest == nil || lane.Latest.Id != id {
		return lane, types.ErrEmergencyNotOpen.Wrapf("%d", id)
	}
	if !slices.Contains(statuses, lane.Latest.Status) {
		return lane, types.ErrEmergencyNotOpen.Wrapf("%d is %s", id, lane.Latest.Status)
	}
	return lane, nil
}

// CheckEmergencyOpen fails unless id is the emergency upgrade that is open. x/custody
// asks before its members start to approve.
func (k Keeper) CheckEmergencyOpen(ctx context.Context, id uint64) error {
	_, err := k.openEmergency(ctx, id, types.EmergencyStatus_EMERGENCY_STATUS_SIGNING, types.EmergencyStatus_EMERGENCY_STATUS_PLANNED)
	return err
}

// signEmergency records or takes back the consent of one validator, and reports whether
// that changed anything. The end of the block counts.
func (k Keeper) signEmergency(ctx context.Context, msg *types.MsgSignEmergencyUpgrade) (bool, error) {
	lane, err := k.openEmergency(ctx, msg.EmergencyId, types.EmergencyStatus_EMERGENCY_STATUS_SIGNING)
	if err != nil {
		return false, err
	}
	if msg.ContentHash != lane.Latest.ContentHash {
		return false, types.ErrEmergencyMismatch
	}
	i := slices.IndexFunc(lane.Latest.Signers, func(signer types.EmergencySignerV1) bool { return signer.ValidatorAddress == msg.ValidatorAddress })
	if i < 0 {
		return false, types.ErrEmergencySigner.Wrapf("%q was no active validator when it was proposed", msg.ValidatorAddress)
	}
	signer := &lane.Latest.Signers[i]
	if signer.Signed == !msg.Withdraw {
		return false, nil
	}
	if !msg.Withdraw {
		if signer.TimesSigned >= types.EmergencyMaxTimesSigned {
			return false, types.ErrEmergencySigner.Wrapf("%q agreed %d times already", msg.ValidatorAddress, signer.TimesSigned)
		}
		signer.TimesSigned++
	}
	signer.Signed = !msg.Withdraw
	if err := k.Emergency.Set(ctx, lane); err != nil {
		return false, err
	}
	return true, emitTypedEvent(ctx, &types.EventEmergencySigned{
		EmergencyId: msg.EmergencyId, ValidatorAddress: msg.ValidatorAddress, Withdrawn: msg.Withdraw,
	})
}

// EmergencyDuty reports whether the chain waits for this message, so that it may go
// without a fee, and names it.
func (k Keeper) EmergencyDuty(ctx context.Context, msg *types.MsgSignEmergencyUpgrade) (string, bool) {
	cacheCtx, _ := sdk.UnwrapSDKContext(ctx).CacheContext()
	changed, err := k.signEmergency(cacheCtx, msg)
	return "emergency/" + msg.ValidatorAddress, err == nil && changed
}

// WithdrawEmergencyFor takes the emergency upgrade back in the name of foundation. It
// works until the plan is written, and a corrected one may follow at once. The caller
// must have authenticated the address.
func (k Keeper) WithdrawEmergencyFor(ctx context.Context, foundation string, id uint64, reason string) error {
	proposer, err := k.late.emergency.Seats.EmergencyFoundation(ctx)
	if err != nil {
		return types.ErrEmergencySeat.Wrapf("the foundation: %s", err)
	}
	if foundation != proposer.Address {
		return types.ErrEmergencySeat.Wrapf("%q does not propose", foundation)
	}
	if err := types.ValidateCancelReason(reason); err != nil {
		return types.ErrInvalidReason.Wrap(err.Error())
	}
	lane, err := k.openEmergency(ctx, id, types.EmergencyStatus_EMERGENCY_STATUS_SIGNING)
	if err != nil {
		return err
	}
	return k.finishEmergency(ctx, lane, types.EmergencyStatus_EMERGENCY_STATUS_WITHDRAWN, reason, "", "")
}

// VetoEmergencyFor refuses the emergency upgrade in the name of canceller, which has to
// be the canceller_address in force. It works until the upgrade runs. A plan that was
// written is removed, and the ordinary plan it replaced comes back if there is still
// time to prepare for it. The caller must have authenticated the address.
func (k Keeper) VetoEmergencyFor(ctx context.Context, canceller string, id uint64, reason string) error {
	if _, err := k.checkCanceller(ctx, canceller); err != nil {
		return err
	}
	if err := types.ValidateCancelReason(reason); err != nil {
		return types.ErrInvalidReason.Wrap(err.Error())
	}
	lane, err := k.openEmergency(ctx, id, types.EmergencyStatus_EMERGENCY_STATUS_SIGNING, types.EmergencyStatus_EMERGENCY_STATUS_PLANNED)
	if err != nil {
		return err
	}
	now, height, err := clock(ctx)
	if err != nil {
		return err
	}
	restored, dropped := "", ""
	if lane.Latest.Status == types.EmergencyStatus_EMERGENCY_STATUS_PLANNED {
		plan, err := k.upgradePlan(ctx)
		if err != nil {
			return err
		}
		if !samePlan(plan, lane.Latest.Plan()) {
			return types.ErrEmergencyNotOpen.Wrapf("%d has run, or its plan was changed", id)
		}
		upgrades := k.late.emergency.Upgrades
		if err := upgrades.ClearUpgradePlan(ctx); err != nil {
			return err
		}
		if replaced, ok := lane.Latest.Content.ReplacedPlan(); ok {
			if uint64(replaced.Height) >= height+types.EmergencyPreparationBlocks {
				restored = replaced.Name
				if err := upgrades.ScheduleUpgrade(ctx, replaced); err != nil {
					return err
				}
			} else {
				dropped = replaced.Name
			}
		}
	}
	program, err := lane.Latest.Content.ProgramHash()
	if err != nil {
		return err
	}
	lane.Refusals = append(lane.Refusals, types.EmergencyRefusalV1{EmergencyId: id, ProgramHash: program})
	if extra := len(lane.Refusals) - types.EmergencyMaxRefusals; extra > 0 {
		lane.Refusals = lane.Refusals[extra:]
	}
	lane.CooldownUntilTime = now + types.EmergencyCooldownSeconds
	return k.finishEmergency(ctx, lane, types.EmergencyStatus_EMERGENCY_STATUS_VETOED, reason, restored, dropped)
}

// finishEmergency closes the latest upgrade and stores the lane.
func (k Keeper) finishEmergency(ctx context.Context, lane types.EmergencyLaneState, status types.EmergencyStatus, reason, restored, dropped string) error {
	height, err := blockHeight(ctx)
	if err != nil {
		return err
	}
	lane.Latest.Status, lane.Latest.FinishReason, lane.Latest.FinishedHeight = status, reason, height
	if err := k.Emergency.Set(ctx, lane); err != nil {
		return err
	}
	return emitTypedEvent(ctx, &types.EventEmergencyFinished{
		EmergencyId: lane.Latest.Id, Status: status, Reason: reason, RestoredPlanName: restored, DroppedPlanName: dropped,
	})
}

// advanceEmergency counts who agrees at the end of every block while an emergency
// upgrade is open, runs the wait and writes the plan. It reads the validators as they
// are before x/staking ends its block, so a validator that is jailed in this block
// counts from the next one.
func (k Keeper) advanceEmergency(ctx context.Context) error {
	lane, _, err := k.lane(ctx)
	if err != nil || !lane.Latest.Open() {
		return err
	}
	if lane.Latest.Status == types.EmergencyStatus_EMERGENCY_STATUS_PLANNED {
		return k.reconcileEmergency(ctx)
	}
	upgrade := lane.Latest
	now, height, err := clock(ctx)
	if err != nil {
		return err
	}
	// The binary was built for the chain as it was proposed on. After another upgrade
	// it would bring the old code back.
	obsolete, err := k.emergencyObsolete(ctx, *upgrade)
	if err != nil {
		return err
	}
	if obsolete != "" {
		return k.finishEmergency(ctx, lane, types.EmergencyStatus_EMERGENCY_STATUS_OBSOLETE, obsolete, "", "")
	}
	tally, err := k.countEmergency(ctx, *upgrade)
	if err != nil {
		return err
	}
	canceller, foundation, seated, err := k.emergencySeats(ctx)
	if err != nil {
		return err
	}
	before := *upgrade
	if seated && types.SameGroup(canceller, foundation) {
		upgrade.SameGroup = true // for good, whatever the accounts change later
	}
	switch {
	case !tally.Enough && now >= upgrade.ProposedTime+types.EmergencySigningSeconds:
		lane.CooldownUntilTime = now + types.EmergencyCooldownSeconds
		return k.finishEmergency(ctx, lane, types.EmergencyStatus_EMERGENCY_STATUS_EXPIRED, "too few validators agreed", "", "")
	case !tally.Enough || !seated:
		upgrade.AgreedTime, upgrade.AgreedHeight = 0, 0
		upgrade.CancellerAddress, upgrade.CancellerMemberVersion, upgrade.FoundationMemberVersion = "", 0, 0
		if before.AgreedHeight != 0 {
			if err := emitTypedEvent(ctx, &types.EventEmergencyInterrupted{EmergencyId: upgrade.Id}); err != nil {
				return err
			}
		} else if before.SameGroup == upgrade.SameGroup {
			return nil
		}
		return k.Emergency.Set(ctx, lane)
	case upgrade.AgreedHeight == 0 || upgrade.CancellerAddress != canceller.Address ||
		upgrade.CancellerMemberVersion != canceller.MemberVersion || upgrade.FoundationMemberVersion != foundation.MemberVersion:
		// Whoever can refuse now has the whole wait to do it.
		upgrade.AgreedTime, upgrade.AgreedHeight = now, height
		upgrade.CancellerAddress, upgrade.CancellerMemberVersion, upgrade.FoundationMemberVersion = canceller.Address, canceller.MemberVersion, foundation.MemberVersion
		if err := k.Emergency.Set(ctx, lane); err != nil {
			return err
		}
		seconds, blocks := upgrade.Wait()
		return emitTypedEvent(ctx, &types.EventEmergencyWaiting{
			EmergencyId: upgrade.Id, EarliestPlanTime: now + seconds, EarliestPlanHeight: height + blocks, SameGroup: upgrade.SameGroup,
		})
	}
	seconds, blocks := upgrade.Wait()
	if now < upgrade.AgreedTime+seconds || height < upgrade.AgreedHeight+blocks {
		return nil
	}
	upgrade.Status, upgrade.PlannedHeight = types.EmergencyStatus_EMERGENCY_STATUS_PLANNED, height+types.EmergencyPreparationBlocks
	if err := k.late.emergency.Upgrades.ScheduleUpgrade(ctx, upgrade.Plan()); err != nil {
		return err
	}
	if err := k.Emergency.Set(ctx, lane); err != nil {
		return err
	}
	return emitTypedEvent(ctx, &types.EventEmergencyPlanned{
		EmergencyId: upgrade.Id, PlannedHeight: upgrade.PlannedHeight, ReplacedPlanName: upgrade.Content.ReplacesName,
	})
}

// emergencyObsolete says why the chain is no longer the one the upgrade was proposed
// for, or nothing. It must read the chain only and never the handlers of this binary: a
// node that already runs the new one would answer differently and fork.
func (k Keeper) emergencyObsolete(ctx context.Context, upgrade types.EmergencyUpgrade) (string, error) {
	upgrades := k.late.emergency.Upgrades
	done, err := upgrades.GetDoneHeight(ctx, upgrade.Content.Name)
	if err != nil {
		return "", err
	}
	if done != 0 {
		return "an upgrade of this name was done", nil
	}
	_, last, err := upgrades.GetLastCompletedUpgrade(ctx)
	if err != nil {
		return "", err
	}
	if last > 0 && uint64(last) > upgrade.ProposedHeight {
		return "another upgrade was done since", nil
	}
	plan, err := k.upgradePlan(ctx)
	if err != nil {
		return "", err
	}
	if replaced, _ := upgrade.Content.ReplacedPlan(); !samePlan(plan, replaced) {
		return "the upgrade plan in force is not the one it replaces", nil
	}
	return "", nil
}

// emergencySeats returns the accounts that hold the two seats now, and false when one
// of them is empty or its account may not take the part. No wait runs then.
func (k Keeper) emergencySeats(ctx context.Context) (canceller, foundation types.EmergencySeat, seated bool, err error) {
	params, err := k.Params.Get(ctx)
	if err != nil || params.CancellerAddress == "" {
		return canceller, foundation, false, err
	}
	seats := k.late.emergency.Seats
	if foundation, err = seats.EmergencyFoundation(ctx); err != nil {
		return canceller, foundation, false, nil
	}
	if canceller, err = seats.EmergencyCanceller(ctx, params.CancellerAddress); err != nil {
		return canceller, foundation, false, nil
	}
	return canceller, foundation, true, nil
}

func (k Keeper) emergencyPlanned(ctx context.Context) (bool, error) {
	lane, _, err := k.lane(ctx)
	return lane.Latest != nil && lane.Latest.Status == types.EmergencyStatus_EMERGENCY_STATUS_PLANNED, err
}

// reconcileEmergency closes a planned upgrade that ran, or whose plan something else
// changed: governance can cancel any plan.
func (k Keeper) reconcileEmergency(ctx context.Context) error {
	lane, _, err := k.lane(ctx)
	if err != nil || lane.Latest == nil || lane.Latest.Status != types.EmergencyStatus_EMERGENCY_STATUS_PLANNED {
		return err
	}
	plan, err := k.upgradePlan(ctx)
	if err != nil || samePlan(plan, lane.Latest.Plan()) {
		return err
	}
	done, err := k.late.emergency.Upgrades.GetDoneHeight(ctx, lane.Latest.Content.Name)
	if err != nil {
		return err
	}
	if done > 0 && uint64(done) == lane.Latest.PlannedHeight {
		return k.finishEmergency(ctx, lane, types.EmergencyStatus_EMERGENCY_STATUS_EXECUTED, "the upgrade ran", "", lane.Latest.Content.ReplacesName)
	}
	return k.finishEmergency(ctx, lane, types.EmergencyStatus_EMERGENCY_STATUS_OBSOLETE, "the upgrade plan was changed", "", lane.Latest.Content.ReplacesName)
}
