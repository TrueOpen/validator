package keeper_test

import (
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/hub/keeper"
	"github.com/TrueOpen/node/x/hub/types"
)

const (
	gatewayBucket   = types.ProtocolQuotaBucketKind_PROTOCOL_QUOTA_BUCKET_KIND_GATEWAY
	challengeBucket = types.ProtocolQuotaBucketKind_PROTOCOL_QUOTA_BUCKET_KIND_CHALLENGE
)

func TestUpdateTxPolicy(t *testing.T) {
	f := initFixture(t)
	server, query := keeper.NewMsgServerImpl(f.keeper), keeper.NewQueryServerImpl(f.keeper)
	update := func(version uint64, params types.TxPolicyParamsV1) error {
		_, err := server.UpdateTxPolicy(f.ctx, &types.MsgUpdateTxPolicy{Authority: authorityOf(f), ExpectedVersion: version, Params: params})
		return err
	}
	state, err := f.keeper.TxPolicy(f.ctx)
	require.NoError(t, err)
	require.False(t, state.Params.Enabled(), "off until governance turns it on")

	_, err = server.UpdateTxPolicy(f.ctx, &types.MsgUpdateTxPolicy{Authority: hubAddress(t, 1), Params: types.RecommendedTxPolicyParams()})
	require.Error(t, err)
	require.ErrorIs(t, update(1, types.RecommendedTxPolicyParams()), types.ErrExpectedVersionMismatch)
	require.ErrorIs(t, update(0, types.TxPolicyParamsV1{RuleVersion: 1}), types.ErrInvalidTxPolicy)
	require.NoError(t, update(0, types.RecommendedTxPolicyParams()))
	next := types.RecommendedTxPolicyParams()
	next.MinGasPriceNumerator *= 11
	require.ErrorIs(t, update(1, next), types.ErrTxPolicyStep)
	require.NoError(t, update(1, types.TxPolicyParamsV1{}))

	response, err := query.TxPolicy(f.ctx, &types.QueryTxPolicyRequest{})
	require.NoError(t, err)
	require.Equal(t, uint64(2), response.Policy.Version)
	require.False(t, response.Policy.Params.Enabled())
	require.Equal(t, f.keeper.GetHubParams(sdk.UnwrapSDKContext(f.ctx)).BusinessDenom, response.FeeDenom)
}

func TestProtocolQuota(t *testing.T) {
	f, _ := econFixture(t)
	params := types.RecommendedTxPolicyParams()
	params.GatewayQuotaGas, params.GatewayQuotaRefillBlocks = 90_000_000, 900
	require.NoError(t, f.keeper.TxPolicyRecord.Set(f.ctx, types.TxPolicyState{Version: 1, Params: params}))
	holder := hubAddress(t, 7)
	charge := func(gas uint64, want bool) {
		t.Helper()
		ok, err := f.keeper.ChargeProtocolQuota(f.ctx, params, gatewayBucket, holder, gas)
		require.NoError(t, err)
		require.Equal(t, want, ok)
	}
	available := func() *types.QueryProtocolQuotaResponse {
		t.Helper()
		response, err := keeper.NewQueryServerImpl(f.keeper).ProtocolQuota(f.ctx, &types.QueryProtocolQuotaRequest{HolderAddress: holder, BucketKind: gatewayBucket})
		require.NoError(t, err)
		return response
	}
	reserve := func(want bool) {
		t.Helper()
		ok, err := f.keeper.UseGatewayReserve(f.ctx, params, holder)
		require.NoError(t, err)
		require.Equal(t, want, ok)
	}
	refund := func(gas uint64) {
		t.Helper()
		require.NoError(t, f.keeper.RefundProtocolQuota(f.ctx, params, gatewayBucket, holder, gas))
	}

	f.at(100, 1)
	refund(5)
	charge(60_000_000, true)
	charge(30_000_001, false)
	require.Equal(t, uint64(30_000_000), available().AvailableGas, "a refusal takes nothing")
	refund(10_000_000)
	require.Equal(t, uint64(40_000_000), available().AvailableGas)
	f.at(110, 1)
	require.Equal(t, uint64(41_000_000), available().AvailableGas)
	charge(41_000_000, true)
	charge(1, false)

	reserve(true)
	reserve(false)
	require.Equal(t, uint64(114), available().NextReserveHeight)
	f.at(113, 1)
	reserve(false)
	require.Equal(t, uint64(0), available().NextReserveHeight, "the next block may use it")
	requireGenesisRoundTrip(t, f)
	f.at(114, 1)
	reserve(true)

	other, err := f.keeper.ChargeProtocolQuota(f.ctx, params, challengeBucket, holder, 1_000_000)
	require.NoError(t, err)
	require.True(t, other, "the allowances are independent")
	refund(1 << 60)
	require.Equal(t, uint64(90_000_000), available().AvailableGas)
}

func TestChallengeQuotaNeedsAWorkingBond(t *testing.T) {
	f := initFixture(t)
	require.NoError(t, f.keeper.InitGenesis(f.ctx, *types.DefaultGenesis()))
	minimum, err := types.AmountToUint64(types.DefaultHubParams().Service.ServiceBondMinInitial, false)
	require.NoError(t, err)
	operator := hubAddress(t, 9)
	bond := func(amount uint64) {
		require.NoError(t, f.keeper.WriteServiceBondValue(f.ctx, operator, types.ServiceBondState{
			OperatorAddress: operator, ActiveBond: amount, EffectiveActiveBond: amount, BondVersion: 1,
			Status: types.ServiceBondStatusActive, LastStakeHeight: 1,
		}))
	}
	_, ok := f.keeper.ChallengeQuotaHolder(f.ctx, operator)
	require.False(t, ok)
	bond(1)
	_, ok = f.keeper.ChallengeQuotaHolder(f.ctx, operator)
	require.False(t, ok, "a bond too small to get work")
	bond(minimum)
	holder, ok := f.keeper.ChallengeQuotaHolder(f.ctx, operator)
	require.True(t, ok)
	require.Equal(t, operator, holder)

	require.NoError(t, f.keeper.CreditUpheldChallenge(f.ctx, operator), "nothing to do while the policy is off")
	params := types.RecommendedTxPolicyParams()
	require.NoError(t, f.keeper.TxPolicyRecord.Set(f.ctx, types.TxPolicyState{Version: 1, Params: params}))
	f.at(50, 1)
	ok, err = f.keeper.ChargeProtocolQuota(f.ctx, params, challengeBucket, operator, 12_000_000)
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, f.keeper.CreditUpheldChallenge(f.ctx, operator))
	rows, err := f.keeper.ExportGenesis(f.ctx)
	require.NoError(t, err)
	require.Empty(t, rows.ProtocolQuotas, "a full allowance has no row")
}
