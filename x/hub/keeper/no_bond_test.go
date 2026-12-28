package keeper_test

import (
	"bytes"
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/hub/keeper"
	"github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

var testWaivedBond = 10 * testServiceBondMinInitial

func waivedParams() types.HubParamsV2 {
	params := econTestParams()
	params.NoBond = &types.NoBondParamsV1{WaivedBond: shared.NewAmount(testWaivedBond)}
	return params
}

func waivedFixture(t *testing.T) *fixture {
	t.Helper()
	return waivedFixtureWith(t, func(*types.HubParamsV2) {})
}

func waivedFixtureWith(t *testing.T, change func(*types.HubParamsV2)) *fixture {
	t.Helper()
	f := initFixture(t)
	f.at(1, econStart)
	hooks := newEconHooks()
	f.keeper.SetEconomicsHooks(hooks, hooks, hooks)
	genesis := types.DefaultGenesis()
	genesis.Params = waivedParams()
	change(&genesis.Params)
	require.NoError(t, f.keeper.InitGenesis(f.ctx, *genesis))
	return f
}

func TestNodeRegistersWithoutABond(t *testing.T) {
	f := waivedFixture(t)
	operator := econNode(t, f, 0x50, 0)
	ctx := sdk.UnwrapSDKContext(f.ctx)
	bond, found := f.keeper.GetServiceBond(ctx, sdk.MustAccAddressFromBech32(operator), 1, false)
	require.True(t, found)
	require.True(t, types.IsLiveServiceBondStatus(bond.Status))
	require.Zero(t, bond.ActiveBond)
	require.Equal(t, testWaivedBond, bond.EffectiveActiveBond)
	require.Equal(t, testWaivedBond, bond.AvailableBond)
	node, err := f.keeper.GetCurrentServiceKey(f.ctx, shared.ParticipantTypeCortexNode, operator)
	require.NoError(t, err)
	_, exempt := f.keeper.V1FeeExemptCortexRole(f.ctx, node.ServiceAddress)
	require.True(t, exempt, "its protocol messages are free like those of any node in service")
	requireGenesisRoundTrip(t, f)

	strict, _ := econFixture(t)
	identity := hubIdentity(t, 0x50)
	_, err = keeper.NewMsgServerImpl(strict.keeper).StakeService(strict.ctx, &types.MsgStakeService{
		OperatorAddress: identity.Address, Action: registerServiceAction(identity.PubKey, nil, 0),
	})
	require.ErrorContains(t, err, "positive amount")
}

// The waived bond is nobody's money: nothing that is taken, voted or judged with counts it.
func TestWaivedBondIsNoStake(t *testing.T) {
	f := waivedFixture(t)
	for fill, own := range map[byte]uint64{0x51: 0, 0x52: 2 * testServiceBondMinInitial} {
		operator := econNode(t, f, fill, own)
		base, err := f.keeper.V1BondSlashBase(f.ctx, operator)
		require.NoError(t, err)
		require.Equal(t, own, base)
		facts := f.keeper.GetServiceBondFacts(sdk.UnwrapSDKContext(f.ctx), operator)
		require.Equal(t, own, facts.EffectiveBond)
		require.Equal(t, own, facts.ActiveBond)
		require.Equal(t, own, f.committedBond(t, operator))
		view, exists, err := f.keeper.V1VerifierBond(f.ctx, operator)
		require.NoError(t, err)
		require.True(t, exists)
		require.Equal(t, own, view.EffectiveActiveBond)
		covered, err := f.keeper.RealBondCoversDuties(f.ctx, sdk.MustAccAddressFromBech32(operator))
		require.NoError(t, err)
		require.Equal(t, own > 0, covered)
	}
}

// Both nodes stand above every threshold on the waived bond, so the weight inputs
// differ by the bond itself only and the capped stake score is the same.
func TestPoolCountsTheWaivedBond(t *testing.T) {
	f := initCandidatePoolFixture(t)
	f.at(1, econStart)
	hooks := newEconHooks()
	f.keeper.SetEconomicsHooks(hooks, hooks, hooks)
	genesis := types.DefaultGenesis()
	genesis.Params = waivedParams()
	genesis.Params.CandidatePool.CandidateSlotHardCapacity = 8
	genesis.Params.CandidatePool.CandidateBitmapSegmentBytes = 1
	genesis.Params.CandidatePool.MaxCandidatePoolBuildMembersPerBlock = 8
	require.NoError(t, f.keeper.InitGenesis(f.ctx, *genesis))
	operators := map[string]uint64{econNode(t, f, 0x53, 0): 0, econNode(t, f, 0x54, 2*testServiceBondMinInitial): 2 * testServiceBondMinInitial}
	registerTestModelProfile(t, f, "waived", 1, testServiceBondMinInitial, 1)
	modelID := testModelID(sdk.UnwrapSDKContext(f.ctx).ChainID(), hubAddress(t, 250), "waived")
	for operator := range operators {
		_, err := f.keeper.DeclareModelSupport(f.ctx, operator, modelID, true, true, false, 1)
		require.NoError(t, err)
	}
	_, err := f.keeper.ProcessDirtyCandidatePools(f.ctx, 1, 8)
	require.NoError(t, err)
	f.at(2, econStart+1)
	_, err = f.keeper.ProcessCandidatePoolExpiries(f.ctx, 2, 1)
	require.NoError(t, err)
	current, err := f.keeper.CurrentCandidatePool.Get(f.ctx)
	require.NoError(t, err)
	pool, err := f.keeper.CandidatePoolSnapshot.Get(f.ctx, current.SnapshotId)
	require.NoError(t, err)
	weights := map[uint64]uint32{}
	for operator, own := range operators {
		reverse, err := f.keeper.ReadOperatorCandidateSlot(f.ctx, operator)
		require.NoError(t, err)
		member, err := f.keeper.ReadCandidatePoolMember(f.ctx, types.NewCandidatePoolMemberKey(0, reverse.Slot))
		require.NoError(t, err)
		require.Equal(t, shared.NewAmount(own+testWaivedBond), member.WeightInputs.ActiveBond)
		require.Len(t, member.WeightInputs.Profiles, 1)
		weights[own], err = types.FrozenWorkerCandidateWeight(pool, member.WeightInputs, member.WeightInputs.Profiles[0])
		require.NoError(t, err)
	}
	require.NotZero(t, weights[0])
	require.Equal(t, weights[2*testServiceBondMinInitial], weights[0])
}

func TestNodeWithoutABondLeaves(t *testing.T) {
	f := waivedFixture(t)
	params, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	params.Service.UnbondRequiresNoOpenTasks = true
	require.NoError(t, f.keeper.Params.Set(f.ctx, params))
	operator := econNode(t, f, 0x55, 0)
	registerTestModelProfile(t, f, "left", 1, testServiceBondMinInitial, 1)
	modelID := testModelID(sdk.UnwrapSDKContext(f.ctx).ChainID(), hubAddress(t, 250), "left")
	_, err = f.keeper.DeclareModelSupport(f.ctx, operator, modelID, true, true, false, 1)
	require.NoError(t, err)
	leave := func(open bool) error {
		view := f.keeper.WithWorkerSettlementView(settlementViewStub{periodBlocks: 100, open: map[string]bool{operator: open}})
		_, err := keeper.NewMsgServerImpl(view).BeginServiceUnstake(f.ctx, &types.MsgBeginServiceUnstake{OperatorAddress: operator, Amount: shared.NewAmount(0)})
		return err
	}
	require.ErrorIs(t, leave(true), types.ErrPendingResponsibility)
	bond, err := f.keeper.GetServiceBondState(f.ctx, operator)
	require.NoError(t, err)
	require.True(t, types.IsLiveServiceBondStatus(bond.Status))
	require.NoError(t, leave(false))
	bond, err = f.keeper.GetServiceBondState(f.ctx, operator)
	require.NoError(t, err)
	require.Equal(t, types.ServiceBondStatusExited, bond.Status)
	support, err := f.keeper.GetModelSupportState(f.ctx, operator, modelID)
	require.NoError(t, err)
	require.False(t, support.DeclaredSupport || support.SupportActive)
	requireGenesisRoundTrip(t, f)
}

// Taking out the whole bond is leaving, here as elsewhere. The node may come back
// without one.
func TestNodeThatTookOutItsBondComesBackWithoutOne(t *testing.T) {
	f := waivedFixture(t)
	operator := econNode(t, f, 0x56, 2*testServiceBondMinInitial)
	_, _, err := f.keeper.BeginServiceUnstake(f.ctx, operator, 2*testServiceBondMinInitial, 2)
	require.NoError(t, err)
	f.at(2, econStart+econUnbonding)
	_, err = keeper.NewMsgServerImpl(f.keeper).WithdrawServiceUnbonded(f.ctx, withdrawAll(operator))
	require.NoError(t, err)
	bond, err := f.keeper.GetServiceBondState(f.ctx, operator)
	require.NoError(t, err)
	require.Equal(t, types.ServiceBondStatusExited, bond.Status)
	require.Equal(t, operator, econNode(t, f, 0x56, 0))
	view, found := f.keeper.GetServiceBond(sdk.UnwrapSDKContext(f.ctx), sdk.MustAccAddressFromBech32(operator), 1, false)
	require.True(t, found)
	require.True(t, types.IsLiveServiceBondStatus(view.Status))
	require.Equal(t, testWaivedBond, view.EffectiveActiveBond)
	for _, check := range f.keeper.InvariantChecks() {
		require.NoError(t, check.Check(f.ctx), check.Name)
	}
	requireGenesisRoundTrip(t, f)
}

// A node that loses its whole bond to a penalty goes on without one until it is
// stopped by the rules on penalties themselves.
func TestSlashOfTheWholeBondBesideTheWaivedBond(t *testing.T) {
	f := waivedFixture(t)
	operator := econNode(t, f, 0x57, testServiceBondMinInitial)
	_, result := slashForFault(t, f, operator, "all", 5*testServiceBondMinInitial, 3)
	require.Equal(t, testServiceBondMinInitial, result.Applied, "no more than the node put up")
	bond, err := f.keeper.GetServiceBondState(f.ctx, operator)
	require.NoError(t, err)
	require.Zero(t, bond.ActiveBond)
	require.NotEqual(t, types.ServiceBondStatusExited, bond.Status)
	for _, check := range f.keeper.InvariantChecks() {
		require.NoError(t, check.Check(f.ctx), check.Name)
	}
	requireGenesisRoundTrip(t, f)
}

// What a Builder owes a node comes out of the account the Builder has funded, so a node
// without a bond is paid like any other.
func TestBuilderCompensatesANodeWithoutABond(t *testing.T) {
	f := waivedFixture(t)
	builder := hubIdentity(t, 241)
	registerBuilderIdentityForTest(t, f, builder, 10)
	f.bank.seedModule(types.BuilderCompensationModuleName, 100)
	require.NoError(t, f.keeper.WriteBuilderCompensationAccount(f.ctx, types.BuilderCompensationAccountState{
		BuilderAddress: builder.Address, Balance: shared.NewAmount(100), TotalFunded: shared.NewAmount(100), TotalPaid: shared.NewAmount(0), TotalPenalized: shared.NewAmount(0),
	}))
	operator := econNode(t, f, 0x58, 0)
	paid, err := f.keeper.PayDispatchCompensation(f.ctx, builder.Address, operator, bytes.Repeat([]byte{1}, 32), bytes.Repeat([]byte{3}, 32), 60, 20)
	require.NoError(t, err)
	require.Equal(t, uint64(60), paid)
	response, err := keeper.NewQueryServerImpl(f.keeper).Earnings(f.ctx, &types.QueryEarningsRequest{Address: operator})
	require.NoError(t, err)
	require.Equal(t, shared.NewAmount(60), response.Earnings.ClaimableAmount)
	require.NoError(t, f.keeper.EnsureRewardsEarningsInvariant(f.ctx))
}

func TestGenesisRefusesRowsOfMissingRules(t *testing.T) {
	genesis := types.DefaultGenesis()
	genesis.CortexNodes = []types.CortexNodeState{{PreviousKeyRevoked: true}}
	require.ErrorContains(t, genesis.Validate(), "previous_key_revoked is not supported")
	genesis = types.DefaultGenesis()
	genesis.Builders = []types.BuilderState{{PreviousKeyRevoked: true}}
	require.ErrorContains(t, genesis.Validate(), "previous_key_revoked is not supported")
}
