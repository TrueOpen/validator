package app

import (
	"fmt"
	"slices"
	"time"

	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"

	custodytypes "github.com/TrueOpen/node/x/custody/types"
	emissiontypes "github.com/TrueOpen/node/x/emission/types"
	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	stakebooktypes "github.com/TrueOpen/node/x/stakebook/types"
	tasktypes "github.com/TrueOpen/node/x/task/types"
	timelocktypes "github.com/TrueOpen/node/x/timelock/types"
)

// A chain with the native token gets its economic model from its genesis file: the
// switch and the first amounts cannot be set later. The functions below write what
// CheckMainnetGenesis asks for, so that a test chain can start with the same values.

// nativePerDollar is how many whole tokens stand for one US dollar in the amounts that
// were set in uusdc. Both denoms have six decimals.
const nativePerDollar = 1_050

// inNative returns an amount that was set in uusdc in uto1.
func inNative(amounts ...*shared.Amount) error {
	for _, amount := range amounts {
		units, err := shared.ParseAmount(*amount)
		if err != nil {
			return err
		}
		units, overflow := shared.CheckedMulUint64(units, nativePerDollar)
		if overflow {
			return fmt.Errorf("%s is too much to be priced in %s", amount.AtomicUnits, shared.NativeDenom)
		}
		*amount = shared.NewAmount(units)
	}
	return nil
}

// NativeHubParams returns params with the native token and the economic model on. The
// amounts of params must be in uusdc, as the defaults are. Those of the bridge stay: a
// chain with the native token has none.
func NativeHubParams(params hubtypes.HubParamsV2) (hubtypes.HubParamsV2, error) {
	params = params.WithV1C3Recommended().WithCustodyFeeBypass()
	params.Beacon.VrfRequiredFromHeight = 1 // the V1 protocol draws from it
	params.Phase0.BusinessDenom, params.Phase0.NativeTokenEnabled = shared.NativeDenom, true
	economics := proposedEconomics()
	params.SchemaVersion, params.Economics = hubtypes.HubParamsSchemaVersionV4, &economics
	params.Treasury.ModelProfileRegistrationFee = shared.NewAmount(modelRegistrationFee)
	service := &params.Service
	service.WorkerQuotaPeriodValueBpsOfBond = 0
	service.ServiceUnbondingPeriodBlocks = mainnetServiceUnbondingBlocks
	service.RecordRetentionBlocks = max(service.RecordRetentionBlocks, mainnetServiceUnbondingBlocks)
	service.StopDispatchOnUnbondRequest, service.UnbondRequiresNoOpenTasks, service.MinValidatorSeparation = true, true, true
	service.WorkerBondFloorByTier = nil
	for i, bond := range mainnetWorkerBonds {
		service.WorkerBondFloorByTier = append(service.WorkerBondFloorByTier, hubtypes.WorkerBondFloorV1{ResourceTier: uint32(i + 1), MinBond: shared.NewAmount(bond)})
	}
	params.DispatchWeight.StakelessAdmission = false
	params.Builder.BuilderFaultRetentionBlocks = mainnetFaultRetentionBlocks
	params.Reward.OrderValueBucketBoundaries = slices.Clone(params.Reward.OrderValueBucketBoundaries)
	amounts := []*shared.Amount{
		&params.Reward.P30BootstrapOrderValueFloor, &params.Reward.MinClaimAmount,
		&service.ServiceBondMinInitial, &service.MinTaskLiability, &params.Treasury.ProfileVersionUpdateFee,
		&params.Treasury.TreasurySpendLimitPerProposal, &params.Treasury.TreasurySpendLimitPerEpoch, &params.Treasury.TreasurySpendLimitPerRecipient,
	}
	for i := range params.Reward.OrderValueBucketBoundaries {
		amounts = append(amounts, &params.Reward.OrderValueBucketBoundaries[i])
	}
	err := inNative(amounts...)
	return params, err
}

// NativeTaskParams returns params with the V1 protocol and fee rule 5 on. The rule for
// locked material stays as it is in params, whose amounts must be in uusdc.
func NativeTaskParams(params tasktypes.TaskParamsV1) (tasktypes.TaskParamsV1, error) {
	params = params.WithV1Recommended(1)
	params.Evidence.MaxEvidenceRetentionBlocks = mainnetEvidenceRetentionBlocks
	params.Verification.BatchSettlementPeriodBlocks = mainnetMinSettlementBlocks
	dispatch := &params.Dispatch
	dispatch.DispatchChallengeWindowBlocks = tasktypes.RecommendedDispatchChallengeWindowBlocks
	dispatch.DispatchChallengeResponseBlocks = tasktypes.RecommendedDispatchChallengeResponseBlocks
	dispatch.DispatchCompensationClaimWindowBlocks = mainnetCompensationClaimBlocks
	dispatch.DispatchCompensationRebuttalBlocks = mainnetCompensationRebuttalBlocks
	params.Verification.CheatRollingWindowBlocks = mainnetCheatWindowBlocks
	params.Verification.TransitionCheatSlashTier1Bps = mainnetCheatSlashBps[0]
	params.Verification.TransitionCheatSlashTier2Bps = mainnetCheatSlashBps[1]
	params.Verification.TransitionCheatSlashTier3Bps = mainnetCheatSlashBps[2]
	params.Verification.CheatReviewAuthority = custodytypes.CustodyAddress(custodytypes.FoundationCustodyID).String()
	amounts := []*shared.Amount{
		&params.Session.SessionMinPrefund, &params.Challenge.ChallengeOpenBond, &dispatch.BuilderCompensationAccountMinBalance,
		params.Verification.DefaultFloorTierAmount, params.Verification.AuditPoolTargetReserve,
		params.Verification.AuditPoolAutoTopupMaxPerBlock, params.Verification.AuditPoolTreasuryMinReserve,
	}
	compensation, penalties := dispatch.PrefillCompensationByModelTier, dispatch.DispatchFaultPenaltyByKind
	dispatch.PrefillCompensationByModelTier, dispatch.DispatchFaultPenaltyByKind = nil, nil
	for _, entry := range compensation {
		entry := *entry
		dispatch.PrefillCompensationByModelTier = append(dispatch.PrefillCompensationByModelTier, &entry)
		amounts = append(amounts, &entry.Amount)
	}
	for _, entry := range penalties {
		entry := *entry
		dispatch.DispatchFaultPenaltyByKind = append(dispatch.DispatchFaultPenaltyByKind, &entry)
		amounts = append(amounts, &entry.Amount)
	}
	// What fee rule 5 adds is in uto1 already.
	err := inNative(amounts...)
	return params.WithFeeRuleV5(), err
}

// NativeGovParams changes what the SDK defaults have different.
func NativeGovParams(params *govv1.Params, votingPeriod time.Duration, minDeposit uint64) {
	expedited := votingPeriod / 2
	params.VotingPeriod, params.ExpeditedVotingPeriod = &votingPeriod, &expedited
	params.Quorum = "0.15"
	params.MinDeposit = sdk.NewCoins(sdk.NewCoin(shared.NativeDenom, sdkmath.NewIntFromUint64(minDeposit)))
	// More than all coins there can be, which turns expedited proposals off.
	params.ExpeditedMinDeposit = sdk.NewCoins(sdk.NewCoin(shared.NativeDenom, sdkmath.NewIntFromUint64(emissiontypes.MaxSupply+1)))
}

// NativeCustodyMembers are the signers of one custody account.
type NativeCustodyMembers struct {
	Members   []string
	Threshold uint32
}

// NativeAllocation says what the genesis file decides about the coins it issues. The
// amounts are in uto1.
type NativeAllocation struct {
	Custodies map[uint64]NativeCustodyMembers
	// Liquidity, Exchange and BootstrapPool come out of the foundation's part. Its own
	// account gets what is left of it.
	Liquidity, Exchange, BootstrapPool uint64
	// Others is what other accounts hold already. It comes out of the same part.
	Others uint64
	// MaxOrderAmount is the most of one order that can earn emission.
	MaxOrderAmount uint64
	Start          time.Time
}

// NativeGenesis are the sections of the economic modules, and the coins of the accounts
// they keep.
type NativeGenesis struct {
	Emission  *emissiontypes.GenesisState
	Stakebook *stakebooktypes.GenesisState
	Custody   *custodytypes.GenesisState
	Timelock  *timelocktypes.GenesisState
	// ModuleCoins goes by the name of the module account, CustodyCoins by the id.
	ModuleCoins  map[string]uint64
	CustodyCoins map[uint64]uint64
}

// nativeCustodyActions is what each custody account may do. It is fixed at genesis. The
// first and the third account can take over each other's seats.
var nativeCustodyActions = map[uint64][]custodytypes.CustodyActionKind{
	liquidityCustodyID: {
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_TRANSFER,
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_ALLOCATE_BOOTSTRAP,
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_RECALL_BOOTSTRAP,
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_CANCEL_TIMELOCKED,
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_REVIEW_PENALTIES,
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_ACCEPT_CANCELLER,
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_VETO_EMERGENCY,
	},
	exchangeCustodyID: {
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_TRANSFER,
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_CANCEL_TIMELOCKED,
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_ACCEPT_CANCELLER,
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_VETO_EMERGENCY,
	},
	custodytypes.FoundationCustodyID: {
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_TRANSFER,
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_ALLOCATE_BOOTSTRAP,
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_RECALL_BOOTSTRAP,
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_BUILDER_PAYEE,
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_REVIEW_PENALTIES,
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_PROPOSE_EMERGENCY,
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_WITHDRAW_EMERGENCY,
	},
	custodytypes.InvestorCustodyID: {
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_TRANSFER,
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_CLAIM_VESTED,
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_BENEFICIARY,
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_BUILDER_PAYEE,
	},
	custodytypes.TeamCustodyID: {
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_TRANSFER,
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_CLAIM_VESTED,
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_BENEFICIARY,
		custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_BUILDER_PAYEE,
	},
}

// NewNativeGenesis builds the sections. The supply is what the mint ledger says once the
// coins it returns are added to those of the other accounts.
func NewNativeGenesis(allocation NativeAllocation) (NativeGenesis, error) {
	fail := func(format string, args ...any) (NativeGenesis, error) {
		return NativeGenesis{}, fmt.Errorf(format, args...)
	}
	none := shared.NewAmount(0)
	if allocation.Start.Unix() < 86_400 {
		return fail("the genesis time is missing")
	}
	spent, overflow := shared.CheckedSumUint64(allocation.Liquidity, allocation.Exchange, allocation.BootstrapPool, allocation.Others)
	if overflow || spent > mainnetGenesisFoundation {
		return fail("the liquidity, the exchange, the bootstrap pool and the other accounts hold more than the foundation's part of %d%s", uint64(mainnetGenesisFoundation), shared.NativeDenom)
	}
	out := NativeGenesis{
		Emission: emissiontypes.DefaultGenesis(), Stakebook: stakebooktypes.DefaultGenesis(),
		Custody: custodytypes.DefaultGenesis(), Timelock: timelocktypes.DefaultGenesis(),
		ModuleCoins: map[string]uint64{
			emissiontypes.VestingModuleName:        mainnetGenesisTeam + mainnetGenesisInvestors,
			stakebooktypes.BootstrapPoolModuleName: allocation.BootstrapPool,
		},
		CustodyCoins: map[uint64]uint64{
			liquidityCustodyID: allocation.Liquidity, exchangeCustodyID: allocation.Exchange,
			custodytypes.FoundationCustodyID: mainnetGenesisFoundation - spent,
		},
	}
	foundation := custodytypes.CustodyAddress(custodytypes.FoundationCustodyID).String()
	team, investors := custodytypes.CustodyAddress(custodytypes.TeamCustodyID).String(), custodytypes.CustodyAddress(custodytypes.InvestorCustodyID).String()

	if len(allocation.Custodies) != len(nativeCustodyActions) {
		return fail("the custody accounts 1 to %d need members, got %d accounts", len(nativeCustodyActions), len(allocation.Custodies))
	}
	for id := uint64(1); id <= uint64(len(nativeCustodyActions)); id++ {
		signers, ok := allocation.Custodies[id]
		if !ok {
			return fail("custody %d has no members", id)
		}
		out.Custody.Custodies = append(out.Custody.Custodies, custodytypes.Custody{
			Id: id, Address: custodytypes.CustodyAddress(id).String(), MemberAddresses: slices.Sorted(slices.Values(signers.Members)), Threshold: signers.Threshold,
			MemberVersion: 1, AllowedActions: nativeCustodyActions[id],
			Limits: custodytypes.CustodyLimits{
				DailyLimit: none, HotDailyLimit: none, UnlimitedDaily: true,
				DelaySeconds: custodytypes.MinDelaySeconds, ProposalLifetimeSeconds: 7 * 24 * 60 * 60,
			},
		})
		if held := out.CustodyCoins[id]; held != 0 {
			out.Custody.Totals = append(out.Custody.Totals, custodytypes.CustodyTotals{CustodyId: id, Received: shared.NewAmount(held), Paid: none})
		}
	}

	start := uint64(allocation.Start.Unix())
	emission := out.Emission
	emission.MintLedger.GenesisMinted = shared.NewAmount(mainnetGenesisMint)
	emission.Bucket = emissiontypes.BucketState{
		Water: none, SupplySideStandard: shared.NewAmount(mainnetFirstSupplyStandard), BuilderSideStandard: shared.NewAmount(mainnetFirstBuilderStandard),
		ValidatorFloor: shared.NewAmount(mainnetFirstValidatorFloor), GenesisDay: start / 86_400, Day: start/86_400 - 1,
	}
	emission.Params.OperatorDailyRewardBpsOfBond = emissiontypes.RecommendedOperatorDailyRewardBpsOfBond
	emission.Params.OverflowAnnualSpendCap = shared.NewAmount(mainnetVaultAnnualCap)
	emission.Params.MaxOrderAmount = shared.NewAmount(allocation.MaxOrderAmount)
	for i, grant := range []struct {
		category emissiontypes.VestingCategory
		payee    string
	}{{emissiontypes.VestingCategory_VESTING_CATEGORY_TEAM, team}, {emissiontypes.VestingCategory_VESTING_CATEGORY_INVESTOR, investors}} {
		terms := mainnetVestingTerms[grant.category]
		emission.VestingGrants = append(emission.VestingGrants, emissiontypes.VestingGrant{
			Id: uint64(i + 1), Category: grant.category, BeneficiaryAddress: grant.payee, StartTime: start,
			Total: shared.NewAmount(terms.total), Released: none, CliffMonths: terms.cliff, LinearMonths: terms.linear,
		})
	}
	emission.BuilderPayees = []emissiontypes.BuilderPayee{
		{Category: emissiontypes.BuilderCategory_BUILDER_CATEGORY_TEAM, PayeeAddress: team},
		{Category: emissiontypes.BuilderCategory_BUILDER_CATEGORY_INVESTOR, PayeeAddress: investors},
		{Category: emissiontypes.BuilderCategory_BUILDER_CATEGORY_FOUNDATION, PayeeAddress: foundation},
	}

	stakebook := out.Stakebook
	stakebook.Params.ValidatorVotesNeedMajority = true
	stakebook.Params.BootstrapOperatorAddress = foundation
	for i, limit := range stakebook.Params.BootstrapRoleCaps {
		stakebook.Params.BootstrapRoleCaps[i].PerAddressCap = shared.NewAmount(mainnetBootstrapPerAddress[limit.Role])
		if limit.Role == stakebooktypes.StakeRole_STAKE_ROLE_GPU {
			stakebook.Params.BootstrapRoleCaps[i].PerClusterCap = shared.NewAmount(mainnetBootstrapPerCluster)
		}
	}
	stakebook.BootstrapPool.Available = shared.NewAmount(allocation.BootstrapPool)
	out.Timelock.Params.CancellerAddress = custodytypes.CustodyAddress(liquidityCustodyID).String()
	return out, nil
}
