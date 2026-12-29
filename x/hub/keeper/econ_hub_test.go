package keeper_test

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"time"

	"cosmossdk.io/collections"
	storetypes "cosmossdk.io/store/types"
	codectestutil "github.com/cosmos/cosmos-sdk/codec/testutil"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/gogoproto/jsonpb"
	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/hub/keeper"
	"github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

const (
	econGenesisDay = uint64(20_000)
	econUnbonding  = uint64(14 * 86_400)
	econRetention  = uint64(21 * 86_400)
	econStart      = econGenesisDay*86_400 + 3_600
	// econBootstrapEnd is when the bootstrap funds of econHooks run out.
	econBootstrapEnd = (econGenesisDay + 90) * 86_400
)

// econHooks stands in for the stakebook and the emission module.
type econHooks struct {
	funds, usable map[string]uint64
	barred        map[string]bool
	bonds         map[string]uint64
	slashErr      error
	endErr        error
}

func newEconHooks() *econHooks {
	return &econHooks{funds: map[string]uint64{}, usable: map[string]uint64{}, barred: map[string]bool{}, bonds: map[string]uint64{}}
}

func (h *econHooks) set(operator string, amount uint64) {
	h.funds[operator], h.usable[operator] = amount, amount
}

func (h *econHooks) BootstrapOf(_ context.Context, holder sdk.AccAddress, role uint32) (uint64, error) {
	if role != types.BootstrapRoleGPU {
		return 0, fmt.Errorf("role %d", role)
	}
	return h.funds[holder.String()], nil
}

func (h *econHooks) UsableBootstrapOf(_ context.Context, holder sdk.AccAddress, _ uint32) (uint64, error) {
	return h.usable[holder.String()], nil
}

func (h *econHooks) UsableBootstrapEnd(_ context.Context, holder sdk.AccAddress, _ uint32) (uint64, error) {
	if h.endErr != nil || h.usable[holder.String()] == 0 {
		return 0, h.endErr
	}
	return econBootstrapEnd, nil
}

func (h *econHooks) SlashBootstrap(_ context.Context, holder sdk.AccAddress, _ uint32, amount uint64, blacklist bool) (uint64, error) {
	if h.slashErr != nil {
		return 0, h.slashErr
	}
	operator := holder.String()
	applied := min(amount, h.funds[operator])
	h.set(operator, h.funds[operator]-applied)
	if blacklist {
		h.barred[operator] = true
		h.set(operator, 0)
	}
	return applied, nil
}

func (h *econHooks) ReplaceBootstrapByDeposit(_ context.Context, holder sdk.AccAddress, role uint32, deposited uint64) (uint64, error) {
	if role != types.BootstrapRoleGPU {
		return 0, fmt.Errorf("role %d", role)
	}
	operator := holder.String()
	replaced := min(deposited, h.funds[operator])
	h.funds[operator] -= replaced
	h.usable[operator] = min(h.usable[operator], h.funds[operator])
	return replaced, nil
}

func (h *econHooks) OnServiceBondChanged(_ context.Context, operator sdk.AccAddress, activeBond uint64) error {
	h.bonds[operator.String()] = activeBond
	return nil
}

func (h *econHooks) GenesisDay(context.Context) (uint64, error) { return econGenesisDay, nil }

func econTestParams() types.HubParamsV2 {
	params := types.DefaultHubParams().WithV1C3Recommended()
	params.SchemaVersion = types.HubParamsSchemaVersionV4
	params.Economics = &types.EconomicsParamsV1{
		ServiceUnbondingSeconds: econUnbonding, ModelRegistrationDeposit: shared.NewAmount(0),
		TreasuryAnnualSpendCap: shared.NewAmount(1_000), TreasuryLargeSpendAmount: shared.NewAmount(100),
		RoleFaultRetentionSeconds: econRetention,
	}
	return params
}

func (f *fixture) at(height int64, seconds uint64) {
	f.ctx = sdk.WrapSDKContext(sdk.UnwrapSDKContext(f.ctx).WithBlockHeight(height).WithBlockTime(time.Unix(int64(seconds), 0)))
}

func econFixture(t *testing.T) (*fixture, *econHooks) {
	t.Helper()
	f := initFixture(t)
	f.at(1, econStart)
	hooks := newEconHooks()
	f.keeper.SetEconomicsHooks(hooks, hooks, hooks)
	require.NoError(t, f.keeper.CheckEconomicsWiring())
	genesis := types.DefaultGenesis()
	genesis.Params = econTestParams()
	require.NoError(t, f.keeper.InitGenesis(f.ctx, *genesis))
	return f, hooks
}

func withdrawAll(operator string) *types.MsgWithdrawServiceUnbonded {
	return &types.MsgWithdrawServiceUnbonded{
		OperatorAddress: operator,
		Locator:         types.UnbondingLocatorV1{Locator: &types.UnbondingLocatorV1_Batch{Batch: &shared.BatchV1{MaxItems: 10}}},
	}
}

func authorityOf(f *fixture) string { return sdk.AccAddress(f.keeper.GetAuthority()).String() }

// requireGenesisRoundTrip exports, imports into an empty chain and exports again.
func requireGenesisRoundTrip(t *testing.T, f *fixture) {
	t.Helper()
	exported, err := f.keeper.ExportGenesis(f.ctx)
	require.NoError(t, err)
	require.NoError(t, exported.Validate())
	// The balances come along: the bank exports its own state.
	fresh := initFixture(t)
	fresh.ctx = sdk.WrapSDKContext(sdk.UnwrapSDKContext(fresh.ctx).
		WithChainID(sdk.UnwrapSDKContext(f.ctx).ChainID()).
		WithBlockHeight(sdk.UnwrapSDKContext(f.ctx).BlockHeight()).WithBlockTime(sdk.UnwrapSDKContext(f.ctx).BlockTime()))
	fresh.bank.balances = f.bank.balances
	require.NoError(t, fresh.keeper.InitGenesis(fresh.ctx, *exported))
	again, err := fresh.keeper.ExportGenesis(fresh.ctx)
	require.NoError(t, err)
	marshaler := jsonpb.Marshaler{EmitDefaults: true}
	first, err := marshaler.MarshalToString(exported)
	require.NoError(t, err)
	second, err := marshaler.MarshalToString(again)
	require.NoError(t, err)
	require.Equal(t, first, second)
}

// slashForFault slashes for a stored role fault, as the fault path does, so the
// slash summary invariant can find its source.
func slashForFault(t *testing.T, f *fixture, operator, marker string, amount, height uint64) (keeper.ApplyServiceSlashRequest, keeper.ApplyServiceSlashResult) {
	t.Helper()
	request := serviceSlashRequestForTest(operator, shared.DutyWorker, marker, amount, height)
	fault := seedRoleFaultForTest(t, f, operator, shared.DutyWorker, request.TaskID, hubHashBytes("e"+marker), height, marker)
	request.SummaryID, request.SourceID = fault.FaultId, fault.FaultId
	result, err := f.keeper.ApplyServiceSlash(f.ctx, request)
	require.NoError(t, err)
	fault.XSlashSummaryId = &types.RoleFaultState_SlashSummaryId{SlashSummaryId: fault.FaultId}
	require.NoError(t, f.keeper.WriteRoleFaultValue(f.ctx, fault.FaultId, fault))
	return request, result
}

func econNode(t *testing.T, f *fixture, fill byte, bond uint64) string {
	t.Helper()
	identity := hubIdentity(t, fill)
	registerCortexNodeIdentityForTest(t, f, identity.Address, identity, bond, 1, 0)
	if bond > 0 {
		activateServiceBondForTest(t, f, identity.Address, 0)
	}
	return identity.Address
}

func TestEconParamsHashFramesTheGroupOnlyFromSchemaV4(t *testing.T) {
	three := types.DefaultHubParams().WithV1C3Recommended()
	require.NoError(t, three.Validate())
	four := econTestParams()
	require.NoError(t, four.Validate())
	before, err := types.HubParamsHash("c", 1, four)
	require.NoError(t, err)
	four.Economics.RoleFaultRetentionSeconds++
	after, err := types.HubParamsHash("c", 1, four)
	require.NoError(t, err)
	require.NotEqual(t, before, after)

	missing := econTestParams()
	missing.Economics = nil
	require.ErrorContains(t, missing.Validate(), "requires economics")
	stakeless := econTestParams()
	require.False(t, stakeless.DispatchWeight.StakelessAdmission, "off unless somebody chooses it")
	stakeless.DispatchWeight.WeightRuleVersion, stakeless.DispatchWeight.StakelessAdmission = types.WeightRuleVersionV2, true
	require.NoError(t, stakeless.Validate(), "a chain without the native token may choose it")
	native := stakeless
	native.Phase0.BusinessDenom, native.Phase0.NativeTokenEnabled = shared.NativeDenom, true
	const refused = "a chain with the native token must not have it"
	require.ErrorContains(t, native.Validate(), refused)
	native.SchemaVersion, native.Economics = types.HubParamsSchemaVersionV3, nil
	require.ErrorContains(t, native.Validate(), refused, "a native token chain is refused before schema v4 too")
	stakeless = native
	stakeless.DispatchWeight.StakelessAdmission = false
	require.NoError(t, stakeless.Validate())
	short := econTestParams()
	short.Economics.RoleFaultRetentionSeconds = econUnbonding - 1
	require.ErrorContains(t, short.Validate(), "role_fault_retention_seconds")
	for _, seconds := range []uint64{0, 14*86_400 - 1} {
		quick := econTestParams()
		quick.Economics.ServiceUnbondingSeconds = seconds
		require.ErrorContains(t, quick.Validate(), "service_unbonding_seconds must be at least 1209600")
	}
	for _, change := range []func(*types.EconomicsParamsV1){
		func(e *types.EconomicsParamsV1) { e.ModelRegistrationDeposit = shared.NewAmount(1) },
		func(e *types.EconomicsParamsV1) { e.ModelDepositHoldSeconds = 1 },
	} {
		deposit := econTestParams()
		change(deposit.Economics)
		require.ErrorContains(t, deposit.Validate(), "must be zero")
	}
}

// The upgrade refuses a native token chain that admits nodes without a bond, by
// name and before it writes anything. The genesis of such a chain is refused too.
// A chain without the native token upgrades either way.
func TestEconomicsRefuseStakelessAdmission(t *testing.T) {
	f := initFixture(t)
	f.at(1, econStart)
	require.NoError(t, f.keeper.InitGenesis(f.ctx, *types.DefaultGenesis()))
	params, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	params.DispatchWeight.WeightRuleVersion, params.DispatchWeight.StakelessAdmission = types.WeightRuleVersionV2, true
	withoutNative := params
	params.Phase0.BusinessDenom, params.Phase0.NativeTokenEnabled = shared.NativeDenom, true
	require.NoError(t, f.keeper.Params.Set(f.ctx, params))
	err = f.keeper.MigrateHubEconomics(f.ctx, *econTestParams().Economics, shared.NewAmount(7))
	require.ErrorContains(t, err, "economics upgrade refused: dispatch_weight.stakeless_admission is true")
	after, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	require.Equal(t, params, after)
	require.NoError(t, f.keeper.Params.Set(f.ctx, withoutNative))
	require.NoError(t, f.keeper.MigrateHubEconomics(f.ctx, *econTestParams().Economics, shared.NewAmount(7)))

	genesis := types.DefaultGenesis()
	genesis.Params.DispatchWeight = params.DispatchWeight
	require.NoError(t, genesis.Validate())
	genesis.Params.Phase0.BusinessDenom, genesis.Params.Phase0.NativeTokenEnabled = shared.NativeDenom, true
	require.ErrorContains(t, genesis.Validate(), "dispatch_weight.stakeless_admission is true")
	fresh := initFixture(t)
	require.ErrorContains(t, fresh.keeper.InitGenesis(fresh.ctx, *genesis), "dispatch_weight.stakeless_admission is true")
}

// Without bootstrap funds a slash ends exactly as it does below schema v4.
func TestSlashWithoutBootstrapIsUnchangedBySchemaV4(t *testing.T) {
	run := func(four bool) (keeper.ApplyServiceSlashResult, types.SlashSummaryState, types.ServiceBondState) {
		var f *fixture
		if four {
			f, _ = econFixture(t)
		} else {
			f = initFixture(t)
			f.at(1, econStart)
			require.NoError(t, f.keeper.InitGenesis(f.ctx, *types.DefaultGenesis()))
		}
		operator := econNode(t, f, 0x31, 1_000_000)
		_, _, err := f.keeper.BeginServiceUnstake(f.ctx, operator, 300_000, 2)
		require.NoError(t, err)
		request := serviceSlashRequestForTest(operator, shared.DutyWorker, "same", 900_000, 3)
		result, err := f.keeper.ApplyServiceSlash(f.ctx, request)
		require.NoError(t, err)
		summary, err := f.keeper.ReadSlashSummaryValue(f.ctx, types.NewSlashSummaryKey(request.SourceKind, request.SourceID, 0))
		require.NoError(t, err)
		bond, err := f.keeper.GetServiceBondState(f.ctx, operator)
		require.NoError(t, err)
		bond.BondFloorSnapshots = nil // only recorded from v4 on
		return result, summary, bond
	}
	oldResult, oldSummary, oldBond := run(false)
	newResult, newSummary, newBond := run(true)
	require.Equal(t, oldResult, newResult)
	require.Equal(t, oldSummary, newSummary)
	require.Equal(t, oldBond, newBond)
}

func TestSlashReachesBootstrapFundsLast(t *testing.T) {
	f, hooks := econFixture(t)
	operator := econNode(t, f, 0x32, 1_000_000)
	hooks.set(operator, 500_000)
	facts := f.keeper.GetServiceBondFacts(sdk.UnwrapSDKContext(f.ctx), operator)
	require.Equal(t, uint64(1_500_000), facts.ActiveBond)
	base, err := f.keeper.V1BondSlashBase(f.ctx, operator)
	require.NoError(t, err)
	require.Equal(t, uint64(1_500_000), base)

	_, result := slashForFault(t, f, operator, "small", 400_000, 3)
	require.Zero(t, result.BootstrapApplied, "the node's own bond pays first")
	require.Equal(t, uint64(500_000), hooks.funds[operator])

	treasury := f.bank.moduleBalance(types.TreasuryModuleName)
	large, result := slashForFault(t, f, operator, "large", 1_200_000, 4)
	require.Equal(t, uint64(600_000), result.ActiveBondApplied)
	require.Equal(t, uint64(500_000), result.BootstrapApplied)
	require.Equal(t, uint64(1_100_000), result.Applied)
	require.Equal(t, uint64(100_000), result.Unfilled)
	require.Equal(t, uint64(600_000), result.Transferred())
	require.Equal(t, treasury+600_000, f.bank.moduleBalance(types.TreasuryModuleName), "bootstrap funds stay in their own pool")
	require.NoError(t, f.keeper.EnsureSlashSummaryInvariant(f.ctx))
	require.NoError(t, f.keeper.EnsureServiceBondInvariant(f.ctx))
	require.NoError(t, f.keeper.EnsureTreasuryCustodyInvariant(f.ctx))
	require.Zero(t, hooks.bonds[operator])

	replay, err := f.keeper.ApplyServiceSlash(f.ctx, large)
	require.NoError(t, err)
	require.Equal(t, result, replay)
	for _, check := range f.keeper.InvariantChecks() {
		require.NoError(t, check.Check(f.ctx), check.Name)
	}
	requireGenesisRoundTrip(t, f)
}

func (f *fixture) committedBond(t *testing.T, operator string) uint64 {
	t.Helper()
	bond, err := f.keeper.CommittedServiceBond(f.ctx, operator)
	require.NoError(t, err)
	return bond
}

func TestCommittedBondOfANodeWithBootstrapFundsOnly(t *testing.T) {
	f, hooks := econFixture(t)
	funded := econNode(t, f, 0x36, 1_000_000)
	_, _, err := f.keeper.BeginServiceUnstake(f.ctx, funded, 1_000_000, 2)
	require.NoError(t, err)
	f.at(2, econStart+econUnbonding)
	hooks.set(funded, 400_000)
	require.Equal(t, uint64(400_000), f.committedBond(t, funded), "bootstrap funds alone")
	hooks.usable[funded] = 0
	require.Zero(t, f.committedBond(t, funded), "a slot that is taken back")

	_, err = f.keeper.CommittedServiceBond(f.ctx, hubIdentity(t, 0x38).Address)
	require.Error(t, err)
}

// What an operator is unbonding stays at stake until it can be withdrawn.
func TestCommittedBondWhileUnbonding(t *testing.T) {
	f, hooks := econFixture(t)
	operator := econNode(t, f, 0x37, 1_000_000)
	hooks.set(operator, 50_000)
	f.at(2, econStart+10)
	_, _, err := f.keeper.BeginServiceUnstake(f.ctx, operator, 300_000, 2)
	require.NoError(t, err)
	f.at(3, econStart+20)
	_, _, err = f.keeper.BeginServiceUnstake(f.ctx, operator, 700_000, 3)
	require.NoError(t, err)
	bond, err := f.keeper.GetServiceBondState(f.ctx, operator)
	require.NoError(t, err)
	require.Zero(t, bond.ActiveBond)
	require.Equal(t, uint64(1_050_000), f.committedBond(t, operator))

	_, result := slashForFault(t, f, operator, "unbonding", 100_000, 3)
	require.Equal(t, uint64(100_000), result.Applied)
	require.Equal(t, uint64(950_000), f.committedBond(t, operator), "a slash reaches what is unbonding")

	f.at(4, econStart+10+econUnbonding-1)
	require.Equal(t, uint64(950_000), f.committedBond(t, operator))
	f.at(5, econStart+10+econUnbonding)
	require.Equal(t, uint64(750_000), f.committedBond(t, operator), "the first part can be withdrawn")
	f.at(6, econStart+20+econUnbonding)
	require.Equal(t, uint64(50_000), f.committedBond(t, operator))
}

func TestFailedBootstrapSlashChangesNothing(t *testing.T) {
	f, hooks := econFixture(t)
	operator := econNode(t, f, 0x33, 1_000_000)
	hooks.set(operator, 10)
	hooks.slashErr = fmt.Errorf("pool closed")
	_, err := f.keeper.ApplyServiceSlash(f.ctx, serviceSlashRequestForTest(operator, shared.DutyWorker, "fail", 1_000_005, 3))
	require.ErrorContains(t, err, "pool closed")
	bond, err := f.keeper.GetServiceBondState(f.ctx, operator)
	require.NoError(t, err)
	require.Equal(t, uint64(1_000_000), bond.ActiveBond)
}

// Random slashes, unstakes and credits: no coin appears or disappears, and
// voting power follows the real bond alone.
func TestBondMoneyIsConserved(t *testing.T) {
	for seed := int64(1); seed <= 20; seed++ {
		rng := rand.New(rand.NewSource(seed))
		f, hooks := econFixture(t)
		operator := econNode(t, f, 0x34, 5_000_000)
		hooks.set(operator, 1_000_000)
		f.bank.seedModule("mint", 1_000_000)
		supply := f.bank.GetSupply(f.ctx, types.DefaultBusinessDenom)
		for step := int64(2); step < 40; step++ {
			f.at(step, econStart+uint64(step)*86_400)
			amount := uint64(rng.Intn(400_000) + 1)
			switch rng.Intn(4) {
			case 0:
				before := hooks.funds[operator]
				result, err := f.keeper.ApplyServiceSlash(f.ctx, serviceSlashRequestForTest(operator, shared.DutyWorker, fmt.Sprintf("r%d", step), amount, uint64(step)))
				if err == nil {
					require.Equal(t, amount, result.Applied+result.Unfilled)
					require.Equal(t, before-hooks.funds[operator], result.BootstrapApplied)
				}
			case 1:
				_, _, _ = f.keeper.BeginServiceUnstake(f.ctx, operator, amount, uint64(step))
			case 2:
				if use := min(amount, hooks.funds[operator]); use > 0 {
					if f.keeper.CreditServiceBond(f.ctx, sdk.MustAccAddressFromBech32(operator), use, "mint") == nil {
						hooks.set(operator, hooks.funds[operator]-use)
					}
				}
			case 3:
				_, _ = keeper.NewMsgServerImpl(f.keeper).WithdrawServiceUnbonded(f.ctx, withdrawAll(operator))
			}
			require.True(t, supply.Equal(f.bank.GetSupply(f.ctx, types.DefaultBusinessDenom)))
			require.NoError(t, f.keeper.EnsureServiceBondInvariant(f.ctx))
			require.NoError(t, f.keeper.EnsureTreasuryCustodyInvariant(f.ctx))
			bond, err := f.keeper.GetServiceBondState(f.ctx, operator)
			require.NoError(t, err)
			require.Equal(t, bond.ActiveBond, hooks.bonds[operator])
		}
	}
}

func TestBootstrapBacksWorkAndCreditKeepsTheTotal(t *testing.T) {
	f, hooks := econFixture(t)
	operator := econNode(t, f, 0x35, 1_000_000)
	account := sdk.MustAccAddressFromBech32(operator)
	hooks.set(operator, 400_000)
	view := func() types.ServiceBondSnapshot {
		snapshot, ok := f.keeper.GetServiceBond(sdk.UnwrapSDKContext(f.ctx), account, 1, false)
		require.True(t, ok)
		return snapshot
	}
	before := view()
	require.Equal(t, uint64(1_400_000), before.EffectiveActiveBond)

	f.bank.seedModule("pool", 150_000)
	hooks.set(operator, 250_000)
	require.NoError(t, f.keeper.CreditServiceBond(f.ctx, account, 150_000, "pool"))
	after := view()
	// These are what an accepted order froze, so it stays valid.
	require.Equal(t, before.EffectiveActiveBond, after.EffectiveActiveBond)
	require.Equal(t, before.AvailableBond, after.AvailableBond)
	require.Equal(t, before.BondVersion, after.BondVersion)
	require.Equal(t, before.ActiveBond+150_000, after.ActiveBond)
	require.Equal(t, uint64(1_150_000), hooks.bonds[operator])
	require.Error(t, f.keeper.CreditServiceBond(f.ctx, account, 0, "pool"))
	require.Error(t, f.keeper.CreditServiceBond(f.ctx, account, 1, "pool"), "the source holds nothing more")
	require.Error(t, f.keeper.CreditServiceBond(f.ctx, sdk.MustAccAddressFromBech32(hubAddress(t, 9)), 1, "pool"))

	// The holder cannot take bootstrap funds out through an unstake.
	_, _, err := f.keeper.BeginServiceUnstake(f.ctx, operator, 1_150_001, 2)
	require.ErrorIs(t, err, types.ErrInsufficientServiceBond)
}

// A deposit of the node's own coins returns bootstrap funds one for one. What stands
// in for them is in force at once, the rest from the next epoch on as before.
func TestDepositReplacesBootstrapFunds(t *testing.T) {
	f, hooks := econFixture(t)
	operator := econNode(t, f, 0x38, 1_000_000)
	account := sdk.MustAccAddressFromBech32(operator)
	hooks.set(operator, 400_000)
	server := keeper.NewMsgServerImpl(f.keeper)
	f.bank.seedAccount(operator, 1_000_000)
	epochLength := econTestParams().Epoch.EpochLengthBlocks
	view := func(epoch uint64) types.ServiceBondSnapshot {
		snapshot, ok := f.keeper.GetServiceBond(sdk.UnwrapSDKContext(f.ctx).WithBlockHeight(int64(epoch*epochLength+1)), account, 1, false)
		require.True(t, ok)
		return snapshot
	}
	deposit := func(amount uint64) {
		_, err := server.StakeService(f.ctx, &types.MsgStakeService{OperatorAddress: operator, Action: topUpServiceAction(amount)})
		require.NoError(t, err)
	}
	now, later := uint64(0), uint64(5)
	require.Equal(t, uint64(1_400_000), view(now).EffectiveActiveBond)
	for _, step := range []struct{ amount, funds, now, later, active uint64 }{
		{150_000, 250_000, 1_400_000, 1_400_000, 1_150_000},
		{300_000, 0, 1_400_000, 1_450_000, 1_450_000},
		{10_000, 0, 1_400_000, 1_460_000, 1_460_000},
	} {
		deposit(step.amount)
		require.Equal(t, step.funds, hooks.funds[operator])
		require.Equal(t, step.now, view(now).EffectiveActiveBond)
		require.Equal(t, step.later, view(later).EffectiveActiveBond)
		require.Equal(t, step.active, hooks.bonds[operator])
	}

	// Expired funds back nothing, so what replaces them is not in force at once.
	hooks.funds[operator] = 100_000
	deposit(60_000)
	require.Equal(t, uint64(40_000), hooks.funds[operator])
	require.Equal(t, uint64(1_400_000), view(now).EffectiveActiveBond)
	require.Equal(t, uint64(1_520_000), view(later).EffectiveActiveBond)
}

// The lowest first bond is met by what stands behind the node after the exchange:
// the same amount does not count as a deposit and as bootstrap funds.
func TestBootstrapFundsAreNotCountedBesideTheDepositThatReplacesThem(t *testing.T) {
	least := testServiceBondMinInitial
	for _, tc := range []struct {
		funds, amount uint64
		ok            bool
	}{{least, 0, true}, {least, 1, true}, {least / 2, least / 2, false}, {least / 2, least - 1, false}, {least / 2, least, true}} {
		f, hooks := econFixture(t)
		identity := hubIdentity(t, 0x39)
		hooks.set(identity.Address, tc.funds)
		f.bank.seedAccount(identity.Address, tc.amount)
		proof := serviceRegistrationProofBytes(
			fixtureRegistrationChainID, shared.ParticipantType_PARTICIPANT_TYPE_CORTEX, identity.Address, identity.PubKey,
		)
		_, err := keeper.NewMsgServerImpl(f.keeper).StakeService(
			sdk.WrapSDKContext(sdk.UnwrapSDKContext(f.ctx).WithChainID(fixtureRegistrationChainID)),
			&types.MsgStakeService{OperatorAddress: identity.Address, Action: registerServiceAction(identity.PubKey, hubSign(t, identity, proof), tc.amount)},
		)
		require.Equal(t, tc.ok, err == nil, "%d with %d lent: %v", tc.amount, tc.funds, err)
		if tc.ok {
			require.Equal(t, tc.funds-min(tc.funds, tc.amount), hooks.funds[identity.Address])
			stored, err := f.keeper.GetServiceBondState(f.ctx, identity.Address)
			require.NoError(t, err)
			require.Equal(t, min(tc.funds, tc.amount), stored.EffectiveActiveBond, "what stood in for the funds is in force at once")
		}
	}
}

func TestNodeOnBootstrapFundsAloneLeavesWithThem(t *testing.T) {
	f, hooks := econFixture(t)
	identity := hubIdentity(t, 0x36)
	hooks.set(identity.Address, 2*testServiceBondMinInitial)
	operator := econNode(t, f, 0x36, 0)
	bond, err := f.keeper.GetServiceBondState(f.ctx, operator)
	require.NoError(t, err)
	require.Zero(t, bond.ActiveBond)
	require.True(t, types.IsLiveServiceBondStatus(bond.Status))
	requireGenesisRoundTrip(t, f)

	hooks.set(operator, 0)
	require.NoError(t, f.keeper.OnBootstrapChanged(f.ctx, sdk.MustAccAddressFromBech32(operator)))
	bond, err = f.keeper.GetServiceBondState(f.ctx, operator)
	require.NoError(t, err)
	require.Equal(t, types.ServiceBondStatusExited, bond.Status)
}

func TestTombstoneEndsBootstrapFunds(t *testing.T) {
	f, hooks := econFixture(t)
	operator := econNode(t, f, 0x37, 1_000_000)
	hooks.set(operator, 7)
	require.NoError(t, f.keeper.SetTombstone(f.ctx, operator, 3, "test"))
	require.True(t, hooks.barred[operator])
}

func TestBondFloorIsTheOneTheNodeJoinedUnder(t *testing.T) {
	f, _ := econFixture(t)
	setFloor := func(amount uint64) {
		params, err := f.keeper.Params.Get(f.ctx)
		require.NoError(t, err)
		params.Service.WorkerBondFloorByTier = []types.WorkerBondFloorV1{{ResourceTier: 1, MinBond: shared.NewAmount(amount)}}
		require.NoError(t, f.keeper.Params.Set(f.ctx, params))
	}
	floorOf := func(operator string) uint64 {
		snapshot, ok := f.keeper.GetServiceBond(sdk.UnwrapSDKContext(f.ctx), sdk.MustAccAddressFromBech32(operator), 1, false)
		require.True(t, ok)
		params, err := f.keeper.Params.Get(f.ctx)
		require.NoError(t, err)
		return snapshot.BondFloorFor(types.WorkerQuotaTerms{BondFloorByTier: params.Service.WorkerBondFloorByTier}, 1)
	}
	setFloor(1_000_000)
	old := econNode(t, f, 0x38, 1_000_000)
	setFloor(3_000_000)
	newcomer := econNode(t, f, 0x39, 1_000_000)
	require.Equal(t, uint64(1_000_000), floorOf(old))
	require.Equal(t, uint64(3_000_000), floorOf(newcomer))
	setFloor(500_000)
	require.Equal(t, uint64(500_000), floorOf(old), "a lower floor helps everyone")
	requireGenesisRoundTrip(t, f)

	// Leaving gives the snapshot up.
	bond, err := f.keeper.GetServiceBondState(f.ctx, old)
	require.NoError(t, err)
	bond.Status, bond.ActiveBond, bond.EffectiveActiveBond = types.ServiceBondStatusExited, 0, 0
	require.NoError(t, f.keeper.WriteServiceBondValue(f.ctx, old, bond))
	bond, err = f.keeper.GetServiceBondState(f.ctx, old)
	require.NoError(t, err)
	require.Empty(t, bond.BondFloorSnapshots)
}

// A Worker below a raised floor of a tier it serves takes out all of its bond or none.
func TestNoPartialUnbondBelowARaisedFloor(t *testing.T) {
	f, hooks := econFixture(t)
	setFloor := func(amount uint64) {
		params, err := f.keeper.Params.Get(f.ctx)
		require.NoError(t, err)
		params.Service.WorkerBondFloorByTier = []types.WorkerBondFloorV1{{ResourceTier: servedTier(t, f), MinBond: shared.NewAmount(amount)}}
		require.NoError(t, f.keeper.Params.Set(f.ctx, params))
	}
	operator := econNode(t, f, 0x3b, 3_000_000)
	declareTaskLiabilitySupportForTest(t, f, operator, "WORKER", "floor-model", 1, testServiceBondMinInitial, 5)
	idle := econNode(t, f, 0x3c, 3_000_000)
	setFloor(2_000_000)
	for _, node := range []string{operator, idle} {
		bond, err := f.keeper.GetServiceBondState(f.ctx, node)
		require.NoError(t, err)
		require.NoError(t, f.keeper.WriteServiceBondValue(f.ctx, node, bond), "writes the floor it meets")
	}
	// Each case starts from the same state.
	unstake := func(node string, amount uint64, change func(*types.ServiceBondState)) (types.ServiceBondState, error) {
		cacheCtx, _ := sdk.UnwrapSDKContext(f.ctx).CacheContext()
		if change != nil {
			bond, err := f.keeper.GetServiceBondState(cacheCtx, node)
			require.NoError(t, err)
			change(&bond)
			require.NoError(t, f.keeper.WriteServiceBondValue(cacheCtx, node, bond))
		}
		bond, _, err := f.keeper.BeginServiceUnstake(cacheCtx, node, amount, 5)
		return bond, err
	}
	bond, err := unstake(operator, 1_000_000, nil)
	require.NoError(t, err)
	require.Len(t, bond.BondFloorSnapshots, 1, "the floor was not raised")

	setFloor(4_000_000)
	_, err = unstake(operator, 1, nil)
	require.ErrorIs(t, err, types.ErrBelowRaisedBondFloor)
	_, err = unstake(operator, 3_000_000, nil)
	require.NoError(t, err, "all of it")
	bond, err = unstake(idle, 1, nil)
	require.NoError(t, err, "it does not serve the tier")
	require.Empty(t, bond.BondFloorSnapshots)
	_, err = unstake(operator, 1, func(b *types.ServiceBondState) {
		b.RoleLock = types.ServiceRoleLockV1_SERVICE_ROLE_LOCK_V1_VERIFIER
	})
	require.NoError(t, err, "a Verifier has no tier floor")
	_, err = unstake(operator, 500_000, func(b *types.ServiceBondState) { b.ActiveBond, b.EffectiveActiveBond = 1_500_000, 1_500_000 })
	require.NoError(t, err, "below the earlier floor there is nothing to keep")

	// Bootstrap funds count towards the floor in force.
	hooks.set(operator, 2_000_000)
	bond, err = unstake(operator, 1_000_000, nil)
	require.NoError(t, err)
	require.Len(t, bond.BondFloorSnapshots, 1)
	bond, err = unstake(operator, 1_000_001, nil)
	require.NoError(t, err)
	require.Empty(t, bond.BondFloorSnapshots, "going below the floor in force gives up the earlier one")
}

func servedTier(t *testing.T, f *fixture) uint32 {
	t.Helper()
	modelID := testModelID(sdk.UnwrapSDKContext(f.ctx).ChainID(), hubAddress(t, 250), "floor-model")
	profile, err := f.keeper.GetProfile(f.ctx, modelID, 1)
	require.NoError(t, err)
	return profile.ResourceTier
}

func TestUnbondingMaturesByTime(t *testing.T) {
	f, _ := econFixture(t)
	operator := econNode(t, f, 0x3a, 2_000_000)
	server := keeper.NewMsgServerImpl(f.keeper)
	f.at(5, econStart)
	response, err := server.BeginServiceUnstake(f.ctx, &types.MsgBeginServiceUnstake{OperatorAddress: operator, Amount: shared.NewAmount(300_000)})
	require.NoError(t, err)
	require.Zero(t, response.MatureHeight)
	require.Equal(t, econStart+econUnbonding, response.MatureTime)
	requireGenesisRoundTrip(t, f)

	withdraw := withdrawAll(operator)
	f.at(100_000_000, econStart+econUnbonding-1)
	_, _ = server.WithdrawServiceUnbonded(f.ctx, withdraw)
	require.Zero(t, f.bank.accountBalance(operator), "however many blocks passed")

	f.at(100_000_001, econStart+econUnbonding)
	visited, err := f.keeper.ProcessUnbondingMaturityTimes(f.ctx, econStart+econUnbonding, 10)
	require.NoError(t, err)
	require.Equal(t, uint64(1), visited)
	row, err := f.keeper.ReadUnbondingValue(f.ctx, types.NewUnbondingKey(operator, response.UnbondingId))
	require.NoError(t, err)
	require.Equal(t, types.UnbondingStatusMature, row.Status)
	requireGenesisRoundTrip(t, f)
	_, err = server.WithdrawServiceUnbonded(f.ctx, withdraw)
	require.NoError(t, err)
	require.Equal(t, uint64(300_000), f.bank.accountBalance(operator))
}

func TestRoleFaultOutlivesTheUnbondingTime(t *testing.T) {
	f, _ := econFixture(t)
	operator := econNode(t, f, 0x3b, 1_000_000)
	fault := seedRoleFaultForTest(t, f, operator, shared.DutyWorker, hubHashBytes("t"), hubHashBytes("e"), 2, "timed")
	fault.RecordedTime = econStart
	require.NoError(t, f.keeper.WriteRoleFaultValue(f.ctx, fault.FaultId, fault))
	params, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	due := 2 + params.Service.RecordRetentionBlocks
	f.at(int64(due), econStart+econRetention-10)
	_, err = f.keeper.ProcessRoleFaultPrunes(f.ctx, due, 10)
	require.NoError(t, err)
	_, err = f.keeper.ReadRoleFaultValue(f.ctx, fault.FaultId)
	require.NoError(t, err, "kept until its time is over too")
	has, err := f.keeper.RoleFaultPruneIndex.Has(f.ctx, types.NewRoleFaultPruneKey(due+10, fault.FaultId))
	require.NoError(t, err)
	require.True(t, has)
}

func econModel(t *testing.T, f *fixture, label string) (types.MsgServer, hubTestIdentity, *types.MsgRegisterModelProfile, *types.MsgRegisterModelProfileResponse) {
	t.Helper()
	registrant := hubIdentity(t, 170)
	registerHubTestAccount(t, f, registrant)
	f.bank.seedAccount(registrant.Address, 100_000_000)
	server := keeper.NewMsgServerImpl(f.keeper, types.MsgServerDependencies{TaskSafetyWindowProvider: staticTaskSafetyWindows{}})
	profile := testModelProfileProjection(sdk.UnwrapSDKContext(f.ctx).ChainID(), registrant.Address, label, 1, testServiceBondMinInitial)
	request := signedModelProfileRequest(t, f, registrant, profile)
	response, err := server.RegisterModelProfile(f.ctx, request)
	require.NoError(t, err)
	return server, registrant, request, response
}

// A registration costs the governed fee once. It goes to the treasury, whatever
// happens to the model, and nothing of it comes back.
func TestModelRegistrationFeeStaysInTheTreasury(t *testing.T) {
	f, _ := econFixture(t)
	params, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	fee, err := shared.ParseAmount(params.Treasury.ModelProfileRegistrationFee)
	require.NoError(t, err)
	require.NotZero(t, fee)
	server, registrant, request, response := econModel(t, f, "fee")
	require.Equal(t, shared.NewAmount(fee), response.RegistrationFeePaid)
	require.Empty(t, response.RegistrationDepositPaid.AtomicUnits)
	require.Equal(t, 100_000_000-fee, f.bank.accountBalance(registrant.Address))
	replay, err := server.RegisterModelProfile(f.ctx, request)
	require.NoError(t, err)
	require.True(t, replay.IdempotentReplay)

	_, err = server.DelistModel(f.ctx, &types.MsgDelistModel{ProposerAddress: registrant.Address, ModelId: request.Profile.ModelId})
	require.NoError(t, err)
	f.at(9, econStart+400*86_400)
	_, err = server.RefundModelRegistrationDeposit(f.ctx, &types.MsgRefundModelRegistrationDeposit{ProposerAddress: registrant.Address, ModelId: request.Profile.ModelId})
	require.ErrorIs(t, err, types.ErrModelDepositNotRefundable)
	require.Equal(t, fee, f.bank.moduleBalance(types.TreasuryModuleName))
	require.Equal(t, 100_000_000-fee, f.bank.accountBalance(registrant.Address))
	requireGenesisRoundTrip(t, f)

	exported, err := f.keeper.ExportGenesis(f.ctx)
	require.NoError(t, err)
	exported.Models[0].RegistrationDeposit = shared.NewAmount(1)
	require.ErrorContains(t, exported.Validate(), "no registration deposit")
}

func TestDelistModelRules(t *testing.T) {
	f, _ := econFixture(t)
	server, registrant, request, _ := econModel(t, f, "delist")
	delist := &types.MsgDelistModel{ProposerAddress: registrant.Address, ModelId: request.Profile.ModelId}
	_, err := server.DelistModel(f.ctx, &types.MsgDelistModel{ProposerAddress: hubAddress(t, 8), ModelId: delist.ModelId})
	require.ErrorIs(t, err, types.ErrInvalidSigner)
	_, err = server.DelistModel(f.ctx, &types.MsgDelistModel{ProposerAddress: registrant.Address, ModelId: hubHashBytes("none")})
	require.ErrorIs(t, err, types.ErrModelNotFound)
	require.NoError(t, f.keeper.PutModelStatusForTest(f.ctx, delist.ModelId, types.ModelStatusActive, types.ModelStatusSourceAutoSupport))
	_, err = server.DelistModel(f.ctx, delist)
	require.ErrorIs(t, err, types.ErrModelNotDelistable, "a model in service cannot be pulled by its proposer")
	require.NoError(t, f.keeper.PutModelStatusForTest(f.ctx, delist.ModelId, types.ModelStatusRegistered, types.ModelStatusSourceAutoSupport))

	f.at(9, econStart+100)
	response, err := server.DelistModel(f.ctx, delist)
	require.NoError(t, err)
	require.Zero(t, response.DepositRefundableTime)
	require.Equal(t, types.ModelStatusDelisted, f.keeper.GetModelStatus(sdk.UnwrapSDKContext(f.ctx), delist.ModelId))
	require.Len(t, hubEventsOfType(t, sdk.UnwrapSDKContext(f.ctx), &types.EventModelStateChanged{}), 1)
	_, err = server.DelistModel(f.ctx, delist)
	require.ErrorIs(t, err, types.ErrModelNotDelistable)
	requireGenesisRoundTrip(t, f)
}

// An order accepted before the delisting is still checked; support goes only
// after it is final. known covers an order whose Worker reserved under v4, the
// other case one accepted before the upgrade.
func TestDelistingLeavesAcceptedOrdersAlone(t *testing.T) {
	for _, known := range []bool{true, false} {
		t.Run(fmt.Sprintf("known=%v", known), func(t *testing.T) {
			f, identity, request := seedJailAdmissionLiabilityFixture(t, 11)
			hooks := newEconHooks()
			f.keeper.SetEconomicsHooks(hooks, hooks, hooks)
			f.at(2, econStart)
			params, err := f.keeper.Params.Get(f.ctx)
			require.NoError(t, err)
			params.SchemaVersion = types.HubParamsSchemaVersionV3
			require.NoError(t, f.keeper.Params.Set(f.ctx, params))
			require.NoError(t, f.keeper.MigrateHubEconomics(f.ctx, *econTestParams().Economics, shared.NewAmount(7)))
			good, err := f.keeper.Model.Get(f.ctx, request.ModelID)
			require.NoError(t, err)
			require.Equal(t, uint64(econStart), good.StatusSinceTime)
			migrated, err := f.keeper.Params.Get(f.ctx)
			require.NoError(t, err)
			require.Equal(t, shared.NewAmount(7), migrated.Treasury.ModelProfileRegistrationFee)
			unattributed, err := f.keeper.EconUnattributedOrder.Has(f.ctx, request.TaskID)
			require.NoError(t, err)
			require.True(t, unattributed)
			bond, err := f.keeper.GetServiceBondState(f.ctx, identity.Address)
			require.NoError(t, err)
			require.Equal(t, bond.ActiveBond, hooks.bonds[identity.Address], "the upgrade reports every bond")

			taskID := request.TaskID
			if known {
				_, err = f.keeper.ReleaseCandidatePoolTaskRef(f.ctx, taskID, request.CandidatePoolSnapshotID, 2)
				require.NoError(t, err)
				_, err = f.keeper.AcquireCandidatePoolTaskRef(f.ctx, taskID, request.CandidatePoolSnapshotID, 2)
				require.NoError(t, err)
				worker := request
				worker.Duty = shared.DutyWorker
				snapshot, ok := f.keeper.GetServiceBond(sdk.UnwrapSDKContext(f.ctx), sdk.MustAccAddressFromBech32(identity.Address), 1, false)
				require.True(t, ok)
				worker.BondVersionSnapshot, worker.AvailableBondSnapshot = snapshot.BondVersion, snapshot.AvailableBond
				_, err = f.keeper.ReserveTaskLiabilityFromFrozenFact(f.ctx, worker)
				require.NoError(t, err)
			}
			sdkCtx := sdk.UnwrapSDKContext(f.ctx)
			model, err := f.keeper.GetModel(f.ctx, request.ModelID)
			require.NoError(t, err)
			_, err = keeper.NewMsgServerImpl(f.keeper).DelistModel(f.ctx, &types.MsgDelistModel{ProposerAddress: model.ProposerAddress, ModelId: request.ModelID})
			require.NoError(t, err)
			require.Equal(t, types.ModelStatusDelisted, f.keeper.GetModelStatus(sdkCtx, request.ModelID))
			require.Equal(t, types.ModelStatusRegistered, f.keeper.GetModelStatusForTask(sdkCtx, taskID, request.ModelID))
			require.Equal(t, types.ModelStatusDelisted, f.keeper.GetModelStatusForTask(sdkCtx, hubHashBytes("new order"), request.ModelID))

			if !known {
				_, err = f.keeper.ReserveTaskLiabilityFromFrozenFact(f.ctx, request)
				require.NoError(t, err, "the check of an accepted order still finds its node")
			}
			fresh := request
			fresh.TaskID, fresh.Duty = hubHashBytes("new order"), shared.DutyWorker
			_, err = f.keeper.AcquireCandidatePoolTaskRef(f.ctx, fresh.TaskID, request.CandidatePoolSnapshotID, 2)
			require.NoError(t, err)
			_, err = f.keeper.ReserveTaskLiabilityFromFrozenFact(f.ctx, fresh)
			require.ErrorContains(t, err, "not accepting task liability", "a new order is refused")
			_, err = f.keeper.ReleaseCandidatePoolTaskRef(f.ctx, fresh.TaskID, request.CandidatePoolSnapshotID, 2)
			require.NoError(t, err)

			support := func() types.ModelSupportState {
				state, err := f.keeper.GetModelSupportState(f.ctx, identity.Address, request.ModelID)
				require.NoError(t, err)
				return state
			}
			sweep := func() {
				_, err := f.keeper.ProcessDelistedModels(f.ctx, 10)
				require.NoError(t, err)
				_, _, err = f.keeper.ProcessModelSupportDeactivations(f.ctx, 3, 100, 1<<20)
				require.NoError(t, err)
			}
			sweep()
			require.True(t, support().DeclaredSupport, "kept for the open order")
			require.NoError(t, f.keeper.ReleaseTaskLiabilities(f.ctx, "s", hex.EncodeToString(taskID), 3))
			_, err = f.keeper.ReleaseCandidatePoolTaskRef(f.ctx, taskID, request.CandidatePoolSnapshotID, 3)
			require.NoError(t, err)
			sweep()
			require.False(t, support().DeclaredSupport)
			waiting, err := f.keeper.EconDelistedModel.Has(f.ctx, request.ModelID)
			require.NoError(t, err)
			require.False(t, waiting)
			empty, err := f.keeper.EconModelOpenOrders.Has(f.ctx, request.ModelID)
			require.NoError(t, err)
			require.False(t, empty)
		})
	}
}

func econSpend(f *fixture, t *testing.T, amount uint64) *types.MsgTreasurySpend {
	return &types.MsgTreasurySpend{
		Authority: authorityOf(f), RecipientAddress: hubAddress(t, 211), Amount: shared.NewAmount(amount),
		PurposeCode: types.TreasuryPurposeCode_TREASURY_PURPOSE_CODE_INFRASTRUCTURE, Memo: "hosting",
	}
}

func TestTreasurySpendYearCap(t *testing.T) {
	f, _ := econFixture(t)
	seedTreasury(t, f, 5_000, 1)
	server := keeper.NewMsgServerImpl(f.keeper)
	yearStart := func(year uint64) uint64 { return (econGenesisDay + 365*year) * 86_400 }

	f.at(10, yearStart(1)-1)
	response, err := server.TreasurySpend(f.ctx, econSpend(f, t, 600))
	require.NoError(t, err)
	require.Equal(t, uint64(1), response.SpendSequence)
	require.Equal(t, shared.NewAmount(4_400), response.TreasuryBalance)
	_, err = server.TreasurySpend(f.ctx, econSpend(f, t, 401))
	require.ErrorIs(t, err, types.ErrTreasurySpendLimit)
	require.Equal(t, uint64(600), f.bank.accountBalance(hubAddress(t, 211)), "a refused payment moves nothing")
	response, err = server.TreasurySpend(f.ctx, econSpend(f, t, 400))
	require.NoError(t, err)
	require.Equal(t, shared.NewAmount(1_000), response.SpentInYear)
	requireGenesisRoundTrip(t, f)

	// One second later a new spend year begins at zero.
	f.at(11, yearStart(1))
	query, err := keeper.NewQueryServerImpl(f.keeper).Treasury(f.ctx, &types.QueryTreasuryRequest{})
	require.NoError(t, err)
	require.Equal(t, uint64(1), query.SpendYear.SpendYear)
	require.Equal(t, shared.NewAmount(0), query.SpendYear.SpentAmount)
	require.Equal(t, shared.NewAmount(1_000), *query.AnnualSpendCap)
	response, err = server.TreasurySpend(f.ctx, econSpend(f, t, 1_000))
	require.NoError(t, err)
	require.Equal(t, uint64(3), response.SpendSequence)
	require.Equal(t, shared.NewAmount(1_000), response.SpentInYear)
	_, err = server.TreasurySpend(f.ctx, econSpend(f, t, 1))
	require.ErrorIs(t, err, types.ErrTreasurySpendLimit)
	requireGenesisRoundTrip(t, f)

	exported, err := f.keeper.ExportGenesis(f.ctx)
	require.NoError(t, err)
	require.Len(t, exported.TreasurySpendRecords, 3)
	exported.TreasurySpendYear.SpentAmount = shared.NewAmount(1)
	require.ErrorContains(t, exported.Validate(), "does not match the records")
}

func TestTreasurySpendRefusals(t *testing.T) {
	f, _ := econFixture(t)
	seedTreasury(t, f, 5_000, 1)
	server := keeper.NewMsgServerImpl(f.keeper)
	for name, change := range map[string]func(*types.MsgTreasurySpend){
		"signer":    func(m *types.MsgTreasurySpend) { m.Authority = hubAddress(t, 1) },
		"zero":      func(m *types.MsgTreasurySpend) { m.Amount = shared.NewAmount(0) },
		"purpose":   func(m *types.MsgTreasurySpend) { m.PurposeCode = 0 },
		"no memo":   func(m *types.MsgTreasurySpend) { m.Memo = "" },
		"long memo": func(m *types.MsgTreasurySpend) { m.Memo = strings.Repeat("a", 257) },
		"bad memo":  func(m *types.MsgTreasurySpend) { m.Memo = "\xff" },
		"recipient": func(m *types.MsgTreasurySpend) { m.RecipientAddress = "x" },
	} {
		request := econSpend(f, t, 10)
		change(request)
		_, err := server.TreasurySpend(f.ctx, request)
		require.Error(t, err, name)
	}
	params, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	set := func(proposal, epoch, recipient uint64) {
		params.Treasury.TreasurySpendLimitPerProposal = shared.NewAmount(proposal)
		params.Treasury.TreasurySpendLimitPerEpoch = shared.NewAmount(epoch)
		params.Treasury.TreasurySpendLimitPerRecipient = shared.NewAmount(recipient)
		require.NoError(t, f.keeper.Params.Set(f.ctx, params))
	}
	set(50, 100, 80)
	_, err = server.TreasurySpend(f.ctx, econSpend(f, t, 51))
	require.ErrorContains(t, err, "proposal")
	_, err = server.TreasurySpend(f.ctx, econSpend(f, t, 50))
	require.NoError(t, err)
	_, err = server.TreasurySpend(f.ctx, econSpend(f, t, 31))
	require.ErrorContains(t, err, "recipient")
	other := econSpend(f, t, 50)
	other.RecipientAddress = hubAddress(t, 212)
	_, err = server.TreasurySpend(f.ctx, other)
	require.NoError(t, err)
	other.RecipientAddress, other.Amount = hubAddress(t, 213), shared.NewAmount(1)
	_, err = server.TreasurySpend(f.ctx, other)
	require.ErrorContains(t, err, "epoch")
	set(5_000, 5_000, 5_000)
	_, err = server.TreasurySpend(f.ctx, econSpend(f, t, 4_901))
	require.Error(t, err)
	require.Equal(t, uint64(4_900), f.bank.moduleBalance(types.TreasuryModuleName))
}

func TestTypedGovernanceContentsAreClosedAtSchemaV4(t *testing.T) {
	f, _ := econFixture(t)
	f.at(10, econStart)
	seedTreasury(t, f, 100, 1)
	action := treasurySpendAction(t, 41, 2, 40)
	_, err := f.keeper.ExecuteTreasurySpendV1(f.ctx, acceptedTreasuryContext(f, 41, 2), action)
	require.ErrorContains(t, err, "MsgTreasurySpend")

	set := newBuilderSetReplacementFixture(t)
	require.NoError(t, set.keeper.Params.Set(set.ctx, econTestParams()))
	_, err = set.keeper.ExecuteReplaceBuilderSetV1(set.ctx, set.accepted(7), set.action(t, 7))
	require.ErrorContains(t, err, "MsgReplaceBuilderSet")
}

func TestReplaceBuilderSetMessage(t *testing.T) {
	f := newBuilderSetReplacementFixture(t)
	server := keeper.NewMsgServerImpl(f.keeper)
	lead := f.leadFor - builderSetTestAcceptedAt
	request := func() *types.MsgReplaceBuilderSet {
		return &types.MsgReplaceBuilderSet{
			Authority: authorityOf(f.fixture), ExpectedCurrentVersion: 1, ExpectedCurrentSetHash: f.currentSetHash(t),
			NextBuilderSetId: builderSetTestNextID, Members: f.members[1:], EffectiveDelayBlocks: lead,
		}
	}
	_, err := server.ReplaceBuilderSet(f.ctx, request())
	require.ErrorContains(t, err, "schema version 4")
	require.NoError(t, f.keeper.Params.Set(f.ctx, econTestParams()))
	for name, change := range map[string]func(*types.MsgReplaceBuilderSet){
		"signer":     func(m *types.MsgReplaceBuilderSet) { m.Authority = hubAddress(t, 1) },
		"version":    func(m *types.MsgReplaceBuilderSet) { m.ExpectedCurrentVersion = 2 },
		"hash":       func(m *types.MsgReplaceBuilderSet) { m.ExpectedCurrentSetHash = bytes.Repeat([]byte{1}, 32) },
		"short hash": func(m *types.MsgReplaceBuilderSet) { m.ExpectedCurrentSetHash = nil },
		"no id":      func(m *types.MsgReplaceBuilderSet) { m.NextBuilderSetId = "" },
		"lead":       func(m *types.MsgReplaceBuilderSet) { m.EffectiveDelayBlocks = lead - 1 },
		"overflow":   func(m *types.MsgReplaceBuilderSet) { m.EffectiveDelayBlocks = ^uint64(0) },
		"order":      func(m *types.MsgReplaceBuilderSet) { m.Members = []string{f.members[2], f.members[1]} },
		"unchanged":  func(m *types.MsgReplaceBuilderSet) { m.Members = f.members[:3] },
	} {
		bad := request()
		change(bad)
		_, err := server.ReplaceBuilderSet(f.ctx, bad)
		require.Error(t, err, name)
	}
	response, err := server.ReplaceBuilderSet(f.ctx, request())
	require.NoError(t, err)
	require.Equal(t, uint64(2), response.NextBuilderSetVersion)
	require.Equal(t, f.leadFor, response.EffectiveHeight)
	_, err = server.ReplaceBuilderSet(f.ctx, request())
	require.ErrorContains(t, err, "already pending", "even with the same content")
	requireGenesisRoundTrip(t, f.fixture)

	due := f.atHeight(f.leadFor)
	require.NoError(t, due.keeper.BeginBlocker(due.ctx))
	current, err := due.keeper.CurrentBuilderSet.Get(due.ctx)
	require.NoError(t, err)
	require.Equal(t, uint64(2), current.BuilderSetVersion)
	next, err := due.keeper.GetBuilderSet(due.ctx, 2)
	require.NoError(t, err)
	require.Nil(t, next.XSourceProposalId)
	exported, err := due.keeper.ExportGenesis(due.ctx)
	require.NoError(t, err)
	for _, admission := range exported.BuilderAdmissions {
		require.Nil(t, admission.XSourceProposalId)
	}
	requireGenesisRoundTrip(t, due.fixture)
}

// Below schema version 4 the new messages are refused and no new table is
// written, whatever else runs.
func TestNothingChangesBelowSchemaV4(t *testing.T) {
	f, _, request := seedJailAdmissionLiabilityFixture(t, 12)
	hooks := newEconHooks()
	f.keeper.SetEconomicsHooks(hooks, hooks, hooks)
	hooks.set(request.OperatorAddress, 1_000_000)
	_, err := f.keeper.ReserveTaskLiabilityFromFrozenFact(f.ctx, request)
	require.NoError(t, err)
	_, _, err = f.keeper.BeginServiceUnstake(f.ctx, request.OperatorAddress, 1, 2)
	require.NoError(t, err)
	slashForFault(t, f, request.OperatorAddress, "low", 1<<40, 3)
	require.Equal(t, uint64(1_000_000), hooks.funds[request.OperatorAddress], "bootstrap funds do not exist yet")
	require.Empty(t, hooks.bonds, "voting power hears of no bond yet")
	require.NoError(t, f.keeper.ReleaseTaskLiabilities(f.ctx, "s", hex.EncodeToString(request.TaskID), 3))
	_, err = f.keeper.ReleaseCandidatePoolTaskRef(f.ctx, request.TaskID, request.CandidatePoolSnapshotID, 3)
	require.NoError(t, err)
	require.NoError(t, f.keeper.EndBlocker(f.ctx))

	server := keeper.NewMsgServerImpl(f.keeper)
	_, err = server.TreasurySpend(f.ctx, econSpend(f, t, 1))
	require.ErrorContains(t, err, "schema version 4")
	_, err = server.DelistModel(f.ctx, &types.MsgDelistModel{ProposerAddress: hubAddress(t, 250), ModelId: request.ModelID})
	require.ErrorContains(t, err, "schema version 4")
	_, err = server.RefundModelRegistrationDeposit(f.ctx, &types.MsgRefundModelRegistrationDeposit{ProposerAddress: hubAddress(t, 250), ModelId: request.ModelID})
	require.ErrorContains(t, err, "schema version 4")

	exported, err := f.keeper.ExportGenesis(f.ctx)
	require.NoError(t, err)
	require.NoError(t, exported.Validate(), "which refuses every field of schema version 4")
	for name, empty := range map[string]func() (bool, error){
		"maturity":     func() (bool, error) { return tableEmpty(f, f.keeper.EconUnbondingMaturityTime.Iterate) },
		"unattributed": func() (bool, error) { return tableEmpty(f, f.keeper.EconUnattributedOrder.Iterate) },
		"delisted":     func() (bool, error) { return tableEmpty(f, f.keeper.EconDelistedModel.Iterate) },
		"accepted":     func() (bool, error) { return tableEmpty(f, f.keeper.EconAcceptedOrderModel.Iterate) },
		"open":         func() (bool, error) { return tableEmpty(f, f.keeper.EconModelOpenOrders.Iterate) },
		"records":      func() (bool, error) { return tableEmpty(f, f.keeper.EconTreasurySpendRecord.Iterate) },
	} {
		ok, err := empty()
		require.NoError(t, err)
		require.True(t, ok, name)
	}
}

func tableEmpty[K any, I interface {
	Valid() bool
	Close() error
}](f *fixture, iterate func(context.Context, collections.Ranger[K]) (I, error)) (bool, error) {
	iter, err := iterate(f.ctx, nil)
	if err != nil {
		return false, err
	}
	return !iter.Valid(), iter.Close()
}

func TestBondFunders(t *testing.T) {
	f, _ := econFixture(t)
	operator := econNode(t, f, 0x3c, 1_000_000)
	register := func(on *fixture, operator, funder string) (*types.MsgRegisterBondFunderResponse, int, error) {
		ctx := sdk.UnwrapSDKContext(on.ctx).WithEventManager(sdk.NewEventManager())
		response, err := keeper.NewMsgServerImpl(on.keeper).RegisterBondFunder(ctx, &types.MsgRegisterBondFunder{OperatorAddress: operator, FunderAddress: funder})
		return response, len(ctx.EventManager().Events()), err
	}
	for _, pair := range [][2]string{{operator, operator}, {operator, "x"}, {"x", operator}, {hubAddress(t, 1), hubAddress(t, 2)}} {
		_, events, err := register(f, pair[0], pair[1])
		require.Error(t, err)
		require.Zero(t, events)
	}
	var last *types.MsgRegisterBondFunderResponse
	for fill := byte(9); fill > 5; fill-- {
		response, events, err := register(f, operator, hubAddress(t, fill))
		require.NoError(t, err)
		require.Equal(t, 1, events)
		require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, response.Status)
		require.Contains(t, response.BondFunderAddresses, hubAddress(t, fill))
		last = response
	}
	again, events, err := register(f, operator, hubAddress(t, 9))
	require.NoError(t, err)
	require.Zero(t, events)
	require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_NOOP, again.Status)
	require.Equal(t, last.BondFunderAddresses, again.BondFunderAddresses)
	_, _, err = register(f, operator, hubAddress(t, 5))
	require.ErrorIs(t, err, types.ErrLimitExceeded)
	bond, err := f.keeper.GetServiceBondState(f.ctx, operator)
	require.NoError(t, err)
	require.Equal(t, last.BondFunderAddresses, bond.BondFunderAddresses)
	require.Len(t, bond.BondFunderAddresses, 4)
	require.IsIncreasing(t, bond.BondFunderAddresses)
	requireGenesisRoundTrip(t, f)

	below := initFixture(t)
	require.NoError(t, below.keeper.InitGenesis(below.ctx, *types.DefaultGenesis()))
	_, _, err = register(below, operator, hubAddress(t, 9))
	require.ErrorContains(t, err, "schema version 4")
}

// One signature alone would let a stranger tie honest nodes into one entity.
func TestBondFunderMessageNeedsBothSignatures(t *testing.T) {
	cdc := codectestutil.CodecOptions{AccAddressPrefix: sdk.GetConfig().GetBech32AccountAddrPrefix()}.NewCodec()
	operator, funder := hubAddress(t, 21), hubAddress(t, 22)
	signers, _, err := cdc.GetMsgV1Signers(&types.MsgRegisterBondFunder{OperatorAddress: operator, FunderAddress: funder})
	require.NoError(t, err)
	require.Equal(t, [][]byte{sdk.MustAccAddressFromBech32(operator), sdk.MustAccAddressFromBech32(funder)}, signers)
}

func TestVerifierViewCountsBootstrapFunds(t *testing.T) {
	f, hooks := econFixture(t)
	operator := econNode(t, f, 0x3d, 1_000_000)
	hooks.set(operator, 400_000)
	view, exists, err := f.keeper.V1VerifierBond(f.ctx, operator)
	require.NoError(t, err)
	require.True(t, exists)
	require.Equal(t, uint64(1_400_000), view.EffectiveActiveBond)
	require.Equal(t, uint64(1_000_000), view.ActiveBond, "a reference Verifier needs a real bond")
	stored, err := f.keeper.GetServiceBondState(f.ctx, operator)
	require.NoError(t, err)
	require.Equal(t, uint64(1_000_000), stored.EffectiveActiveBond)
}

// The pool snapshot is what the subsidy and dispatch rules read.
func TestCandidatePoolSnapshotCountsBootstrapFunds(t *testing.T) {
	f := initCandidatePoolFixture(t)
	f.at(1, econStart)
	hooks := newEconHooks()
	f.keeper.SetEconomicsHooks(hooks, hooks, hooks)
	genesis := types.DefaultGenesis()
	genesis.Params = econTestParams()
	genesis.Params.CandidatePool.CandidateSlotHardCapacity = 8
	genesis.Params.CandidatePool.CandidateBitmapSegmentBytes = 1
	genesis.Params.CandidatePool.MaxCandidatePoolBuildMembersPerBlock = 8
	require.NoError(t, f.keeper.InitGenesis(f.ctx, *genesis))
	operator := econNode(t, f, 0x3e, 2*testServiceBondMinInitial)
	hooks.set(operator, 300_000)
	require.NoError(t, f.keeper.OnBootstrapChanged(f.ctx, sdk.MustAccAddressFromBech32(operator)))
	_, err := f.keeper.ProcessDirtyCandidatePools(f.ctx, 1, 8)
	require.NoError(t, err)
	reverse, err := f.keeper.ReadOperatorCandidateSlot(f.ctx, operator)
	require.NoError(t, err)
	member, err := f.keeper.ReadCandidatePoolMember(f.ctx, types.NewCandidatePoolMemberKey(0, reverse.Slot))
	require.NoError(t, err)
	require.Equal(t, shared.NewAmount(2*testServiceBondMinInitial+300_000), member.WeightInputs.ActiveBond)
}

// A node on bootstrap funds alone sends its protocol messages free of charge,
// but its service address does not speak for a reference Verifier.
func TestBootstrapOnlyNodeIsFeeExemptButNoReference(t *testing.T) {
	f, hooks := econFixture(t)
	identity := hubIdentity(t, 0x3f)
	hooks.set(identity.Address, 2*testServiceBondMinInitial)
	econNode(t, f, 0x3f, 0)
	node, err := f.keeper.GetCurrentServiceKey(f.ctx, shared.ParticipantTypeCortexNode, identity.Address)
	require.NoError(t, err)
	_, _, ok := f.keeper.ResolveActiveCortexServiceOperator(f.ctx, node.ServiceAddress)
	require.False(t, ok)
	_, ok = f.keeper.V1FeeExemptCortexRole(f.ctx, node.ServiceAddress)
	require.True(t, ok)
	view, exists, err := f.keeper.V1VerifierBond(f.ctx, identity.Address)
	require.NoError(t, err)
	require.True(t, exists)
	require.Zero(t, view.ActiveBond)
	require.Equal(t, 2*testServiceBondMinInitial, view.EffectiveActiveBond)
	hooks.set(identity.Address, 0)
	_, ok = f.keeper.V1FeeExemptCortexRole(f.ctx, node.ServiceAddress)
	require.False(t, ok)
}

func TestRealBondCoversDuties(t *testing.T) {
	f, hooks := econFixture(t)
	params, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	params.Service.WorkerBondFloorByTier = []types.WorkerBondFloorV1{
		{ResourceTier: 1, MinBond: shared.NewAmount(2_000_000)}, {ResourceTier: 2, MinBond: shared.NewAmount(5_000_000)},
	}
	require.NoError(t, f.keeper.Params.Set(f.ctx, params))
	operator := econNode(t, f, 0x40, 2_000_000)
	covers := func(change func(*types.ServiceBondState)) bool {
		cacheCtx, _ := sdk.UnwrapSDKContext(f.ctx).CacheContext()
		bond, err := f.keeper.GetServiceBondState(cacheCtx, operator)
		require.NoError(t, err)
		change(&bond)
		require.NoError(t, f.keeper.WriteServiceBondValue(cacheCtx, operator, bond))
		covered, err := f.keeper.RealBondCoversDuties(cacheCtx, sdk.MustAccAddressFromBech32(operator))
		require.NoError(t, err)
		return covered
	}
	amount := func(value uint64) func(*types.ServiceBondState) {
		return func(b *types.ServiceBondState) { b.ActiveBond, b.EffectiveActiveBond = value, value }
	}
	require.True(t, covers(amount(2_000_000)), "the lowest tier is enough")
	hooks.set(operator, 9_000_000)
	require.False(t, covers(amount(1_999_999)), "bootstrap funds do not count")
	require.True(t, covers(func(b *types.ServiceBondState) { b.ReservedLiability = 2_000_000 }))
	require.False(t, covers(func(b *types.ServiceBondState) { b.ReservedLiability = 2_000_001 }))
	require.False(t, covers(func(b *types.ServiceBondState) {
		b.EffectiveActiveBond, b.EffectiveBondEpoch = 1_000_000, 99
	}), "a bond not yet in force does not count")
	verifier := func(value uint64) func(*types.ServiceBondState) {
		return func(b *types.ServiceBondState) {
			amount(value)(b)
			b.RoleLock = types.ServiceRoleLockV1_SERVICE_ROLE_LOCK_V1_VERIFIER
		}
	}
	require.True(t, covers(verifier(testServiceBondMinInitial)))
	require.False(t, covers(verifier(testServiceBondMinInitial-1)))
	covered, err := f.keeper.RealBondCoversDuties(f.ctx, sdk.MustAccAddressFromBech32(hubAddress(t, 1)))
	require.NoError(t, err)
	require.False(t, covered, "no bond at all")
}

// A queue entry without its row must not hold up the ones behind it.
func TestBadUnbondingQueueEntryIsSkipped(t *testing.T) {
	f, _ := econFixture(t)
	operator := econNode(t, f, 0x41, 2_000_000)
	_, row, err := f.keeper.BeginServiceUnstake(f.ctx, operator, 300_000, 5)
	require.NoError(t, err)
	bad := collections.Join3(row.MatureTime-1, operator, shared.Hash32Key(hubHashBytes("no row")))
	require.NoError(t, f.keeper.EconUnbondingMaturityTime.Set(f.ctx, bad))
	visited, err := f.keeper.ProcessUnbondingMaturityTimes(f.ctx, row.MatureTime, 10)
	require.NoError(t, err)
	require.Equal(t, uint64(2), visited)
	row, err = f.keeper.ReadUnbondingValue(f.ctx, types.NewUnbondingKey(operator, row.UnbondingId))
	require.NoError(t, err)
	require.Equal(t, types.UnbondingStatusMature, row.Status)
	left, err := tableEmpty(f, f.keeper.EconUnbondingMaturityTime.Iterate)
	require.NoError(t, err)
	require.True(t, left)
}

// gas_used is part of the block results, so below schema version 4 the new
// checks must cost nothing and the registration response must keep its bytes.
func TestNoGasAndNoNewResponseFieldBelowSchemaV4(t *testing.T) {
	f, _ := econFixture(t)
	gas := func() uint64 {
		meter := storetypes.NewInfiniteGasMeter()
		on, err := f.keeper.EconomicsOnForTest(sdk.UnwrapSDKContext(f.ctx).WithGasMeter(meter))
		require.NoError(t, err)
		require.Equal(t, on, meter.GasConsumed() != 0)
		return meter.GasConsumed()
	}
	require.NotZero(t, gas())
	params, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	params.SchemaVersion, params.Economics = types.HubParamsSchemaVersionV3, nil
	require.NoError(t, f.keeper.Params.Set(f.ctx, params))
	require.Zero(t, gas())
	server, _, request, response := econModel(t, f, "old")
	require.Empty(t, response.RegistrationDepositPaid.AtomicUnits)
	replay, err := server.RegisterModelProfile(f.ctx, request)
	require.NoError(t, err)
	require.True(t, replay.IdempotentReplay)
	require.Empty(t, replay.RegistrationDepositPaid.AtomicUnits)
}

// Models that wait for their orders hold up no other, however small the limit.
func TestWaitingDelistedModelsHoldUpNoOther(t *testing.T) {
	f, _ := econFixture(t)
	ids := make([]shared.Hash32Key, 5)
	for i := range ids {
		ids[i] = bytes.Repeat([]byte{byte(i + 1)}, shared.Hash32KeySize)
		require.NoError(t, f.keeper.EconDelistedModel.Set(f.ctx, ids[i]))
	}
	waiting := func() (left []int) {
		for i := range ids {
			has, err := f.keeper.EconDelistedModel.Has(f.ctx, ids[i])
			require.NoError(t, err)
			if has {
				left = append(left, i)
			}
		}
		return left
	}
	run := func(blocks int, limit uint64) {
		for range blocks {
			visited, err := f.keeper.ProcessDelistedModels(f.ctx, limit)
			require.NoError(t, err)
			require.LessOrEqual(t, visited, limit)
		}
	}
	for _, i := range []int{0, 1, 3} {
		require.NoError(t, f.keeper.EconModelOpenOrders.Set(f.ctx, ids[i], 1))
	}
	run(3, 2)
	require.Equal(t, []int{0, 1, 3}, waiting())
	// The orders of one in front end while the others still wait.
	require.NoError(t, f.keeper.EconModelOpenOrders.Remove(f.ctx, ids[1]))
	run(3, 1)
	require.Equal(t, []int{0, 3}, waiting())
	require.NoError(t, f.keeper.EconModelOpenOrders.Clear(f.ctx, nil))
	run(1, 10)
	require.Empty(t, waiting())
	run(1, 10)
	has, err := f.keeper.EconDelistedModelCursor.Has(f.ctx)
	require.NoError(t, err)
	require.False(t, has)
}
