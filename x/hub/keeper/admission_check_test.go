package keeper_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/hub/keeper"
	"github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

const testCheckEnv = "gpu.h100-sxm.vllm-031"

// admissionEnvStub is the Task module: the environment class of the nodes.
type admissionEnvStub struct {
	settlementViewStub
	refuse bool
}

func (s admissionEnvStub) AdmissionEnvClass(context.Context, string, []byte) (string, error) {
	if s.refuse {
		return "", errors.New("no environment class that the model allows")
	}
	return testCheckEnv, nil
}

type checkFixture struct {
	*fixture
	model []byte
}

func newCheckFixture(t *testing.T) *checkFixture {
	t.Helper()
	return newCheckFixtureWith(t, func(*types.HubParamsV2) {})
}

func newCheckFixtureWith(t *testing.T, change func(*types.HubParamsV2)) *checkFixture {
	t.Helper()
	f := waivedFixtureWith(t, change)
	params := waivedParams()
	change(&params)
	params.NoBond.AdmissionCheckRule = types.AdmissionCheckRuleV1
	params.NoBond.AdmissionCheckDeadlineBlocks, params.NoBond.AdmissionCheckRetryBlocks = 100, 20
	require.NoError(t, params.Validate())
	require.NoError(t, f.keeper.Params.Set(f.ctx, params))
	f.keeper = f.keeper.WithWorkerSettlementView(admissionEnvStub{settlementViewStub: settlementViewStub{periodBlocks: 100}})
	registerTestModelProfile(t, f, "checked", 1, testServiceBondMinInitial, 1)
	return &checkFixture{f, testModelID(sdk.UnwrapSDKContext(f.ctx).ChainID(), hubAddress(t, 250), "checked")}
}

func (f *checkFixture) node(t *testing.T, fill byte) string {
	t.Helper()
	operator := econNode(t, f.fixture, fill, 0)
	_, err := f.keeper.DeclareModelSupport(f.ctx, operator, f.model, true, true, false, 1)
	require.NoError(t, err)
	return operator
}

func (f *checkFixture) request(submitter, operator string) error {
	_, err := keeper.NewMsgServerImpl(f.keeper).RequestAdmissionCheck(f.ctx, &types.MsgRequestAdmissionCheck{
		SubmitterAddress: submitter, OperatorAddress: operator, ModelId: f.model,
	})
	return err
}

func (f *checkFixture) row(t *testing.T, operator string) types.AdmissionCheckState {
	t.Helper()
	response, err := keeper.NewQueryServerImpl(f.keeper).AdmissionCheck(f.ctx, &types.QueryAdmissionCheckRequest{OperatorAddress: operator, ModelId: f.model})
	require.NoError(t, err)
	require.Equal(t, types.AdmissionCheckRuleV1, response.Rule)
	if response.Check == nil {
		return types.AdmissionCheckState{}
	}
	return *response.Check
}

func TestAdmissionCheckRequest(t *testing.T) {
	f := newCheckFixture(t)
	operator := f.node(t, 0x60)
	key, err := f.keeper.GetCurrentServiceKey(f.ctx, shared.ParticipantTypeCortexNode, operator)
	require.NoError(t, err)
	stranger := econNode(t, f.fixture, 0x61, 0)

	require.ErrorContains(t, f.request(stranger, operator), "neither the operator nor")
	require.ErrorContains(t, f.request(stranger, stranger), "model capability not found")
	require.ErrorContains(t, f.request(hubAddress(t, 0x62), hubAddress(t, 0x62)), "not in service")
	allowed := f.keeper
	f.keeper = f.keeper.WithWorkerSettlementView(admissionEnvStub{refuse: true})
	require.ErrorContains(t, f.request(operator, operator), "no environment class")
	f.keeper = allowed

	require.NoError(t, f.request(key.ServiceAddress, operator))
	row := f.row(t, operator)
	require.Equal(t, types.AdmissionCheckStatus_ADMISSION_CHECK_STATUS_PENDING, row.Status)
	require.Equal(t, testCheckEnv, row.EnvClassId)
	require.ErrorContains(t, f.request(operator, operator), "ADMISSION_CHECK_STATUS_PENDING")
	requireGenesisRoundTrip(t, f.fixture)

	params := waivedParams()
	require.NoError(t, f.keeper.Params.Set(f.ctx, params))
	require.ErrorContains(t, f.request(operator, operator), "no admission check")
}

func TestAdmissionCheckCourse(t *testing.T) {
	const unspecified = types.AdmissionCheckReason_ADMISSION_CHECK_REASON_UNSPECIFIED
	for _, tc := range []struct {
		reason types.AdmissionCheckReason
		status types.AdmissionCheckStatus
	}{
		{unspecified, types.AdmissionCheckStatus_ADMISSION_CHECK_STATUS_PASSED},
		{types.AdmissionCheckReason_ADMISSION_CHECK_REASON_RESULT_REFUSED, types.AdmissionCheckStatus_ADMISSION_CHECK_STATUS_FAILED},
		{types.AdmissionCheckReason_ADMISSION_CHECK_REASON_NO_RESULT, types.AdmissionCheckStatus_ADMISSION_CHECK_STATUS_FAILED},
		{types.AdmissionCheckReason_ADMISSION_CHECK_REASON_INCONCLUSIVE, types.AdmissionCheckStatus_ADMISSION_CHECK_STATUS_PENDING},
	} {
		t.Run(tc.status.String()+"/"+tc.reason.String(), func(t *testing.T) {
			f := newCheckFixture(t)
			operator := f.node(t, 0x60)
			task, other := hubHashBytes("order"), hubHashBytes("other")
			require.Error(t, f.keeper.StartAdmissionCheck(f.ctx, operator, f.model, task, 5), "it did not ask")
			require.NoError(t, f.request(operator, operator))
			require.NoError(t, f.keeper.StartAdmissionCheck(f.ctx, operator, f.model, task, 5))
			require.Error(t, f.keeper.StartAdmissionCheck(f.ctx, operator, f.model, other, 5))
			waits, err := f.keeper.AdmissionCheckWaits(f.ctx, operator, f.model)
			require.NoError(t, err)
			require.False(t, waits)
			requireGenesisRoundTrip(t, f.fixture)

			require.NoError(t, f.keeper.ConcludeAdmissionCheck(f.ctx, operator, f.model, other, tc.reason, 9))
			require.Equal(t, types.AdmissionCheckStatus_ADMISSION_CHECK_STATUS_TESTING, f.row(t, operator).Status, "another order says nothing")
			require.NoError(t, f.keeper.ConcludeAdmissionCheck(f.ctx, operator, f.model, task, tc.reason, 9))
			row := f.row(t, operator)
			require.Equal(t, tc.status, row.Status)
			require.Zero(t, row.DeadlineHeight)
			due, err := f.keeper.ProcessAdmissionCheckDeadlines(f.ctx, 1_000, 10)
			require.NoError(t, err)
			require.Zero(t, due)
			if tc.status == types.AdmissionCheckStatus_ADMISSION_CHECK_STATUS_FAILED {
				require.Equal(t, uint64(29), row.RetryHeight)
				f.at(28, econStart+28)
				require.ErrorContains(t, f.request(operator, operator), "from height 29")
				f.at(29, econStart+29)
				require.NoError(t, f.request(operator, operator))
				require.Equal(t, uint32(1), f.row(t, operator).Attempts)
			}
			requireGenesisRoundTrip(t, f.fixture)
		})
	}
}

func TestAdmissionCheckDeadline(t *testing.T) {
	f := newCheckFixture(t)
	var operators []string
	for i := byte(0); i < 3; i++ {
		operator := f.node(t, 0x60+i)
		operators = append(operators, operator)
		require.NoError(t, f.request(operator, operator))
		require.NoError(t, f.keeper.StartAdmissionCheck(f.ctx, operator, f.model, hubHashBytes(operator), uint64(5+i)))
	}
	ended, err := f.keeper.ProcessAdmissionCheckDeadlines(f.ctx, 104, 10)
	require.NoError(t, err)
	require.Zero(t, ended)
	for _, want := range []uint64{2, 1, 0} {
		ended, err = f.keeper.ProcessAdmissionCheckDeadlines(f.ctx, 200, 2)
		require.NoError(t, err)
		require.Equal(t, want, ended)
	}
	for _, operator := range operators {
		row := f.row(t, operator)
		require.Equal(t, types.AdmissionCheckStatus_ADMISSION_CHECK_STATUS_PENDING, row.Status, "it is not the node's fault")
		require.Equal(t, types.AdmissionCheckReason_ADMISSION_CHECK_REASON_EXPIRED, row.Reason)
		// The order may still end. It is too late.
		require.NoError(t, f.keeper.ConcludeAdmissionCheck(f.ctx, operator, f.model, hubHashBytes(operator), types.AdmissionCheckReason_ADMISSION_CHECK_REASON_RESULT_REFUSED, 201))
		require.Equal(t, row, f.row(t, operator))
	}
}

func TestAdmissionChecksPages(t *testing.T) {
	f := newCheckFixture(t)
	asked := map[string]bool{}
	for i := byte(0); i < 5; i++ {
		operator := f.node(t, 0x60+i)
		asked[operator] = true
		require.NoError(t, f.request(operator, operator))
	}
	query := keeper.NewQueryServerImpl(f.keeper)
	page := func(status types.AdmissionCheckStatus) map[string]bool {
		got, token := map[string]bool{}, []byte(nil)
		for pages := 0; ; pages++ {
			require.Less(t, pages, 6)
			response, err := query.AdmissionChecks(f.ctx, &types.QueryAdmissionChecksRequest{Status: status, Page: shared.QueryPageRequestV1{Limit: 2, PageToken: token}})
			require.NoError(t, err)
			for _, row := range response.Checks {
				require.Equal(t, status, row.Status)
				require.False(t, got[row.OperatorAddress])
				got[row.OperatorAddress] = true
			}
			if token = response.Page.NextPageToken; len(token) == 0 {
				return got
			}
		}
	}
	require.Equal(t, asked, page(types.AdmissionCheckStatus_ADMISSION_CHECK_STATUS_PENDING))
	require.Empty(t, page(types.AdmissionCheckStatus_ADMISSION_CHECK_STATUS_TESTING))
	_, err := query.AdmissionChecks(f.ctx, &types.QueryAdmissionChecksRequest{Page: shared.QueryPageRequestV1{Limit: 2}})
	require.Error(t, err)
}

// A node that leaves takes its checks along, and one that comes back asks again.
func TestAdmissionCheckEndsWithTheService(t *testing.T) {
	f := newCheckFixture(t)
	operator := f.node(t, 0x60)
	require.NoError(t, f.request(operator, operator))
	require.NoError(t, f.keeper.StartAdmissionCheck(f.ctx, operator, f.model, hubHashBytes("order"), 5))
	_, err := keeper.NewMsgServerImpl(f.keeper).BeginServiceUnstake(f.ctx, &types.MsgBeginServiceUnstake{OperatorAddress: operator, Amount: shared.NewAmount(0)})
	require.NoError(t, err)
	require.Equal(t, types.AdmissionCheckState{}, f.row(t, operator))
	require.NoError(t, f.keeper.ConcludeAdmissionCheck(f.ctx, operator, f.model, hubHashBytes("order"), types.AdmissionCheckReason_ADMISSION_CHECK_REASON_UNSPECIFIED, 9))
	require.Equal(t, types.AdmissionCheckState{}, f.row(t, operator))
	requireGenesisRoundTrip(t, f.fixture)
}

// A jailed node is in service: it keeps its checks and may ask for one, or it could never
// do the orders that end the jail.
func TestAdmissionCheckThroughAJail(t *testing.T) {
	const passed, pending = types.AdmissionCheckStatus_ADMISSION_CHECK_STATUS_PASSED, types.AdmissionCheckStatus_ADMISSION_CHECK_STATUS_PENDING
	f := newCheckFixtureWith(t, func(params *types.HubParamsV2) {
		params.CandidatePool.CandidateSlotHardCapacity = 8
		params.CandidatePool.CandidateBitmapSegmentBytes = 1
		params.CandidatePool.MaxCandidatePoolBuildMembersPerBlock = 8
		params.Service.JailClearNormalActionCount = 1
	})
	jail := func(operator string) bool {
		_, tombstoned, err := f.keeper.IncJail(f.ctx, operator, types.ServiceBondRoleWorker, 1)
		require.NoError(t, err)
		return tombstoned
	}
	status := func(operator string) types.ServiceBondStatus {
		bond, err := f.keeper.GetServiceBondState(f.ctx, operator)
		require.NoError(t, err)
		return bond.Status
	}
	jailed, free, late := f.node(t, 0x60), f.node(t, 0x61), f.node(t, 0x62)
	for _, operator := range []string{jailed, free} {
		require.NoError(t, f.request(operator, operator))
		require.NoError(t, f.keeper.StartAdmissionCheck(f.ctx, operator, f.model, hubHashBytes(operator), 1))
		require.NoError(t, f.keeper.ConcludeAdmissionCheck(f.ctx, operator, f.model, hubHashBytes(operator), types.AdmissionCheckReason_ADMISSION_CHECK_REASON_UNSPECIFIED, 1))
	}
	require.False(t, jail(jailed))
	require.False(t, jail(late))
	require.Equal(t, types.ServiceBondStatusJailed, status(jailed))
	require.Equal(t, passed, f.row(t, jailed).Status)
	key, err := f.keeper.GetCurrentServiceKey(f.ctx, shared.ParticipantTypeCortexNode, late)
	require.NoError(t, err)
	require.NoError(t, f.request(key.ServiceAddress, late), "the node asks by itself")
	require.Equal(t, pending, f.row(t, late).Status)
	_, exempt := f.keeper.V1FeeExemptCortexRole(f.ctx, key.ServiceAddress)
	require.True(t, exempt, "with no fee")
	holder, ok := f.keeper.ChallengeQuotaHolder(f.ctx, key.ServiceAddress)
	require.True(t, ok, "from its allowance")
	require.Equal(t, late, holder)
	_, _, ok = f.keeper.ResolveActiveCortexServiceOperator(f.ctx, key.ServiceAddress)
	require.False(t, ok)
	requireGenesisRoundTrip(t, f.fixture)

	_, err = f.keeper.ProcessDirtyCandidatePools(f.ctx, 1, 8)
	require.NoError(t, err)
	f.at(2, econStart+1)
	_, err = f.keeper.ProcessCandidatePoolExpiries(f.ctx, 2, 1)
	require.NoError(t, err)
	current, err := f.keeper.CurrentCandidatePool.Get(f.ctx)
	require.NoError(t, err)
	pool, err := f.keeper.CandidatePoolSnapshot.Get(f.ctx, current.SnapshotId)
	require.NoError(t, err)
	weight := func(operator string) uint32 {
		reverse, err := f.keeper.ReadOperatorCandidateSlot(f.ctx, operator)
		require.NoError(t, err)
		member, err := f.keeper.ReadCandidatePoolMember(f.ctx, types.NewCandidatePoolMemberKey(0, reverse.Slot))
		require.NoError(t, err)
		require.Len(t, member.WeightInputs.Profiles, 1)
		value, err := types.FrozenWorkerCandidateWeight(pool, member.WeightInputs, member.WeightInputs.Profiles[0])
		require.NoError(t, err)
		return value
	}
	require.NotZero(t, weight(jailed), "it gets the orders that end the jail")
	require.Less(t, weight(jailed), weight(free))
	require.Zero(t, weight(late))

	// ---- one normal order ends the jail ----
	capability, err := f.keeper.GetModelCapabilityState(f.ctx, jailed, f.model)
	require.NoError(t, err)
	order := hubHash("normal order")
	seedOwnedTaskLiabilityForTest(t, f.fixture, order, jailed, shared.DutyWorker, capability.CapabilityVersion, 2)
	require.NoError(t, f.keeper.ReleaseTaskLiabilities(f.ctx, "jail-session", order, 2))
	require.True(t, types.IsLiveServiceBondStatus(status(jailed)))
	require.Equal(t, passed, f.row(t, jailed).Status)

	// ---- the last jail ends the service, and the checks with it ----
	key, err = f.keeper.GetCurrentServiceKey(f.ctx, shared.ParticipantTypeCortexNode, free)
	require.NoError(t, err)
	for !jail(free) {
		require.Equal(t, passed, f.row(t, free).Status)
	}
	require.Equal(t, types.ServiceBondStatusTombstoned, status(free))
	require.Equal(t, types.AdmissionCheckState{}, f.row(t, free))
	require.ErrorContains(t, f.request(free, free), "not in service")
	_, exempt = f.keeper.V1FeeExemptCortexRole(f.ctx, key.ServiceAddress)
	require.False(t, exempt)
	_, ok = f.keeper.ChallengeQuotaHolder(f.ctx, key.ServiceAddress)
	require.False(t, ok)
}

func TestAdmissionCheckGenesis(t *testing.T) {
	f := newCheckFixture(t)
	operator := f.node(t, 0x60)
	require.NoError(t, f.request(operator, operator))
	for name, change := range map[string]func(*types.GenesisState){
		"twice":  func(g *types.GenesisState) { g.AdmissionChecks = append(g.AdmissionChecks, g.AdmissionChecks[0]) },
		"nobody": func(g *types.GenesisState) { g.AdmissionChecks[0].OperatorAddress = hubAddress(t, 0x70) },
		"no deadline": func(g *types.GenesisState) {
			g.AdmissionChecks[0].Status = types.AdmissionCheckStatus_ADMISSION_CHECK_STATUS_TESTING
		},
		"no retry height": func(g *types.GenesisState) {
			g.AdmissionChecks[0].Status = types.AdmissionCheckStatus_ADMISSION_CHECK_STATUS_FAILED
		},
		"no status":      func(g *types.GenesisState) { g.AdmissionChecks[0].Status = 0 },
		"unknown reason": func(g *types.GenesisState) { g.AdmissionChecks[0].Reason = 99 },
		"model":          func(g *types.GenesisState) { g.AdmissionChecks[0].ModelId = []byte{1} },
		"class":          func(g *types.GenesisState) { g.AdmissionChecks[0].EnvClassId = "" },
	} {
		exported, err := f.keeper.ExportGenesis(f.ctx)
		require.NoError(t, err)
		require.NoError(t, exported.Validate())
		change(exported)
		require.ErrorContains(t, exported.Validate(), "admission check", name)
	}
}

// The service address of a new node can sign at once: its messages carry no fee, and
// an address nobody ever paid has no account.
func TestRegistrationOpensTheServiceAccount(t *testing.T) {
	for _, waived := range []bool{true, false} {
		t.Run(fmt.Sprint(waived), func(t *testing.T) {
			f := waivedFixture(t)
			bond := uint64(0)
			if !waived {
				require.NoError(t, f.keeper.Params.Set(f.ctx, econTestParams()))
				bond = 2 * testServiceBondMinInitial
			}
			operator := econNode(t, f, 0x60, bond)
			key, err := f.keeper.GetCurrentServiceKey(f.ctx, shared.ParticipantTypeCortexNode, operator)
			require.NoError(t, err)
			require.Equal(t, waived, f.auth.GetAccount(f.ctx, sdk.MustAccAddressFromBech32(key.ServiceAddress)) != nil)
		})
	}
}
