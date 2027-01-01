package app

import (
	"fmt"
	"math"
	"slices"
	"time"

	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"

	custodytypes "github.com/TrueOpen/node/x/custody/types"
	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	tasktypes "github.com/TrueOpen/node/x/task/types"
	timelocktypes "github.com/TrueOpen/node/x/timelock/types"
)

// The functions below write what CheckMainnetGenesis asks for, so that a test chain can
// start with the same values.

// proposedWorkerBonds is what a GPU node has to hold for a model of resource tier 1 to
// 5, in uusdc. The amounts are proposals. A mainnet genesis may have others.
var proposedWorkerBonds = [mainnetWorkerTiers]uint64{114_285_715, 171_428_572, 238_095_239, 285_714_286, 285_714_286}

// proposedBacklogPauseFloor is the number of tasks waiting for free seats at which a
// (model, environment class) stops taking orders, while the slots of its Verifiers are
// fewer. A task waits at most verification.reference_window_blocks for its seats. The
// floor goes with that window: the floor times the blocks one order of the slowest model
// takes is within it, so the last task of a full queue has its turn in time. It is one
// number for every model.
//
// proposedSlowestBlocksPerOrder is that time for video, the slowest model. It is an
// estimate from the measured time of one check, with one check at a time on a card; no
// load test has measured it. With other numbers of Verifiers or slots it has to be worked
// out again. The amounts are proposals. A mainnet genesis may have others.
const (
	proposedBacklogPauseFloor     = uint32(500)
	proposedSlowestBlocksPerOrder = uint64(77)
)

// proposedEconomics are the values an upgrade puts in force. The amounts, in uusdc, are
// proposals and still need a decision.
func proposedEconomics() hubtypes.EconomicsParamsV1 {
	const day = uint64(24 * 60 * 60)
	return hubtypes.EconomicsParamsV1{
		ServiceUnbondingSeconds:   14 * day,
		ModelRegistrationDeposit:  shared.NewAmount(0),
		TreasuryAnnualSpendCap:    shared.NewAmount(200_000_000_000),
		TreasuryLargeSpendAmount:  shared.NewAmount(0),
		RoleFaultRetentionSeconds: 30 * day,
	}
}

// MainnetHubParams returns params with the values of a mainnet.
func MainnetHubParams(params hubtypes.HubParamsV2) hubtypes.HubParamsV2 {
	params = params.WithV1C3Recommended().WithCustodyFeeBypass()
	params.Beacon.VrfRequiredFromHeight = 1 // the V1 protocol draws from it
	economics := proposedEconomics()
	params.SchemaVersion, params.Economics = hubtypes.HubParamsSchemaVersionV4, &economics
	params.MaxEndBlockStepFailureSeconds = hubtypes.RecommendedMaxEndBlockStepFailureSeconds
	service := &params.Service
	service.WorkerQuotaPeriodValueBpsOfBond = 0
	service.ServiceUnbondingPeriodBlocks = mainnetServiceUnbondingBlocks
	service.RecordRetentionBlocks = max(service.RecordRetentionBlocks, mainnetServiceUnbondingBlocks)
	service.StopDispatchOnUnbondRequest, service.UnbondRequiresNoOpenTasks, service.MinValidatorSeparation = true, true, true
	service.WorkerBondFloorByTier = nil
	for i, bond := range proposedWorkerBonds {
		service.WorkerBondFloorByTier = append(service.WorkerBondFloorByTier, hubtypes.WorkerBondFloorV1{ResourceTier: uint32(i + 1), MinBond: shared.NewAmount(bond)})
	}
	params.Builder.BuilderFaultRetentionBlocks = mainnetFaultRetentionBlocks
	return params
}

// MainnetTaskParams returns params with the V1 protocol on. The rule for locked material
// stays as it is in params.
func MainnetTaskParams(params tasktypes.TaskParamsV1) tasktypes.TaskParamsV1 {
	params = params.WithV1Recommended(mainnetVrfProposers)
	verification := &params.Verification
	verification.AnchorAuditMode = tasktypes.AnchorAuditModePanel
	verification.AnchorPanelSize, verification.AnchorPanelThreshold = 3, 2
	verification.AnchorPanelVoteWindowBlocks, verification.AnchorPublicationWindowBlocks = 1_200, 1_200
	verification.AnchorListWindowBlocks, verification.AnchorPositionBeaconBlocks = 1_800, 8
	verification.BatchSettlementPeriodBlocks = mainnetMinSettlementBlocks
	params.Evidence.MaxEvidenceRetentionBlocks = mainnetDayBlocks
	verification.BatchPublicationWindowBlocks, verification.ProbeRefusalWindowBlocks = mainnetDayBlocks, mainnetDayBlocks
	verification.CheatRollingWindowBlocks, verification.GrayWatchBlocks, verification.VerifierMissWindowBlocks = mainnetMonthBlocks, mainnetMonthBlocks, mainnetMonthBlocks
	verification.VerifierWrongVoteWindowBlocks = mainnetWrongVoteWindowBlocks
	verification.ReferenceWindowBlocks, verification.MinRefBacklogPauseFloor = mainnetReferenceWindowBlocks, proposedBacklogPauseFloor
	verification.MaxAuditLifecycleBlocks = mainnetAuditLifecycleBlocks
	params.Cleanup.TaskTerminalSummaryRetentionBlocks = max(params.Cleanup.TaskTerminalSummaryRetentionBlocks, mainnetSummaryRetentionBlocks)
	if verification.RecheckOn() {
		// An order can be rechecked as long as its batch may be unpaid.
		verification.RecheckMaxOrderAgeBlocks = mainnetMinSettlementBlocks + mainnetDayBlocks + mainnetAuditLifecycleBlocks
		verification.RecheckHoldMaxBlocks = mainnetAuditLifecycleBlocks
	}
	dispatch := &params.Dispatch
	dispatch.DispatchChallengeWindowBlocks = tasktypes.RecommendedDispatchChallengeWindowBlocks
	dispatch.DispatchChallengeResponseBlocks = tasktypes.RecommendedDispatchChallengeResponseBlocks
	dispatch.DispatchCompensationClaimWindowBlocks = mainnetCompensationClaimBlocks
	dispatch.DispatchCompensationRebuttalBlocks = mainnetCompensationRebuttalBlocks
	params.Verification.TransitionCheatSlashTier1Bps = mainnetCheatSlashBps[0]
	params.Verification.TransitionCheatSlashTier2Bps = mainnetCheatSlashBps[1]
	params.Verification.TransitionCheatSlashTier3Bps = mainnetCheatSlashBps[2]
	verification.TransitionCheatJailTier1Blocks, verification.TransitionCheatJailTier2Blocks = 216_000, 1_512_000
	params.Verification.CheatReviewAuthority = custodytypes.CustodyAddress(custodytypes.FoundationCustodyID).String()
	return params
}

// MainnetFreezeParams turns on the rule that freezes, reviews and forfeits the unpaid orders
// of a Worker, and changes nothing else. params need the rules that it requires, which
// WithTimeoutFaultsRecorded sets. Those who review the penalties of a Worker decide its
// orders as well. MainnetTaskParams leaves the rule off.
func MainnetFreezeParams(params tasktypes.TaskParamsV1) tasktypes.TaskParamsV1 {
	v := &params.Verification
	*v = v.WithFreezeOf(params.WithRecommendedFreeze(v.CheatReviewAuthority).Verification)
	v.WithdrawHoldMaxBlocks = max(v.WithdrawHoldMaxBlocks, mainnetWithdrawHoldBlocks)
	// The rule needs twice the hold.
	v.PenaltyLockMaxBlocks = max(v.PenaltyLockMaxBlocks, mainnetPenaltyLockBlocks, 2*v.WithdrawHoldMaxBlocks)
	return params
}

// MainnetGovParams changes what the SDK defaults have different.
func MainnetGovParams(params *govv1.Params, votingPeriod time.Duration, minDeposit uint64) {
	expedited := votingPeriod / 2
	params.VotingPeriod, params.ExpeditedVotingPeriod = &votingPeriod, &expedited
	params.MinDeposit = sdk.NewCoins(sdk.NewCoin(hubtypes.DefaultBusinessDenom, sdkmath.NewIntFromUint64(minDeposit)))
	// More than anyone can hold, which turns expedited proposals off.
	params.ExpeditedMinDeposit = sdk.NewCoins(sdk.NewCoin(hubtypes.DefaultBusinessDenom, sdkmath.NewIntFromUint64(math.MaxUint64).AddRaw(1)))
}

// CustodyMembers are the signers of one custody account.
type CustodyMembers struct {
	Members   []string
	Threshold uint32
}

// mainnetCustodyActions is what each custody account may do. It is fixed at genesis. A
// second account can take over the seat of the canceller and those of the reviews.
var mainnetCustodyActions = map[uint64][]custodytypes.CustodyActionKind{
	custodytypes.IssuerCustodyID: {
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_TRANSFER,
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_CANCEL_TIMELOCKED,
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_REVIEW_PENALTIES,
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_ACCEPT_CANCELLER,
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_VETO_EMERGENCY,
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_MINT,
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_REMINT,
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_RESUME_ISSUANCE,
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_SET_ISSUANCE_PARAMS,
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_RESOLVE_SETTLEMENT_REVIEW,
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_RESOLVE_CONVICTION_REVIEW,
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_DISMISS_FREEZE_CAUSE,
	},
	custodytypes.OperationsCustodyID: {
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_TRANSFER,
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_CANCEL_TIMELOCKED,
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_ACCEPT_CANCELLER,
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_VETO_EMERGENCY,
	},
	custodytypes.FoundationCustodyID: {
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_TRANSFER,
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_REVIEW_PENALTIES,
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_PROPOSE_EMERGENCY,
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_WITHDRAW_EMERGENCY,
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_RESOLVE_SETTLEMENT_REVIEW,
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_RESOLVE_CONVICTION_REVIEW,
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_DISMISS_FREEZE_CAUSE,
	},
}

// NewCustodyGenesis builds the custody accounts, which hold nothing yet, and gives them
// their seats.
func NewCustodyGenesis(signers map[uint64]CustodyMembers) (*custodytypes.GenesisState, *timelocktypes.GenesisState, error) {
	if len(signers) != len(mainnetCustodyActions) {
		return nil, nil, fmt.Errorf("the custody accounts 1 to %d need members, got %d accounts", len(mainnetCustodyActions), len(signers))
	}
	custody, timelock, none := custodytypes.DefaultGenesis(), timelocktypes.DefaultGenesis(), shared.NewAmount(0)
	for id := uint64(1); id <= uint64(len(mainnetCustodyActions)); id++ {
		account, ok := signers[id]
		if !ok {
			return nil, nil, fmt.Errorf("custody %d has no members", id)
		}
		custody.Custodies = append(custody.Custodies, custodytypes.Custody{
			Id: id, Address: custodytypes.CustodyAddress(id).String(), MemberAddresses: slices.Sorted(slices.Values(account.Members)), Threshold: account.Threshold,
			MemberVersion: 1, AllowedActions: mainnetCustodyActions[id],
			Limits: custodytypes.CustodyLimits{
				DailyLimit: none, HotDailyLimit: none, UnlimitedDaily: true,
				DelaySeconds: custodytypes.MinDelaySeconds, ProposalLifetimeSeconds: 7 * 24 * 60 * 60,
			},
		})
	}
	timelock.Params.CancellerAddress = custodytypes.CustodyAddress(custodytypes.IssuerCustodyID).String()
	return custody, timelock, nil
}
