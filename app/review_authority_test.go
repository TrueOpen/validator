package app

import (
	"bytes"
	"encoding/json"
	"testing"

	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	taskkeeper "github.com/TrueOpen/node/x/task/keeper"
	tasktypes "github.com/TrueOpen/node/x/task/types"
)

// setV1Tasks turns the V1 protocol on in a genesis.
func setV1Tasks(t *testing.T, app *App, state map[string]json.RawMessage) {
	t.Helper()
	var task tasktypes.GenesisState
	app.AppCodec().MustUnmarshalJSON(state[tasktypes.ModuleName], &task)
	task.Params = task.Params.WithV1Recommended(1).WithFeeRuleV3()
	task.Params.Dispatch.DispatchChallengeWindowBlocks = tasktypes.RecommendedDispatchChallengeWindowBlocks
	task.Params.Dispatch.DispatchChallengeResponseBlocks = tasktypes.RecommendedDispatchChallengeResponseBlocks
	task.Params.Evidence.MaxEvidenceRetentionBlocks = max(task.Params.Evidence.MaxEvidenceRetentionBlocks, tasktypes.RecommendedDispatchChallengeWindowBlocks)
	state[tasktypes.ModuleName] = app.AppCodec().MustMarshalJSON(&task)
	var hub hubtypes.GenesisState
	app.AppCodec().MustUnmarshalJSON(state[hubtypes.ModuleName], &hub)
	schema := hub.Params.SchemaVersion
	hub.Params = hub.Params.WithV1C3Recommended()
	hub.Params.SchemaVersion = max(schema, hub.Params.SchemaVersion)
	hub.Params.Beacon.VrfRequiredFromHeight = 1
	service, verification := &hub.Params.Service, task.Params.Verification
	service.ServiceUnbondingPeriodBlocks = max(service.ServiceUnbondingPeriodBlocks, verification.BatchSettlementPeriodBlocks+verification.BatchPublicationWindowBlocks)
	service.StopDispatchOnUnbondRequest, service.UnbondRequiresNoOpenTasks, service.MinValidatorSeparation = true, true, true
	hub.Params.DispatchWeight.StakelessAdmission = false
	var staking stakingtypes.GenesisState
	app.AppCodec().MustUnmarshalJSON(state[stakingtypes.ModuleName], &staking)
	for _, validator := range staking.Validators {
		operator, err := sdk.ValAddressFromBech32(validator.OperatorAddress)
		require.NoError(t, err)
		hub.VrfKeys = append(hub.VrfKeys, hubtypes.VrfKeyState{
			ParticipantType: shared.ParticipantType_PARTICIPANT_TYPE_VALIDATOR, OperatorAddress: sdk.AccAddress(operator).String(),
			ActiveVrfPubkey: bytes.Repeat([]byte{0x41}, hubtypes.VrfPubkeyLen), VrfAuthorizationNonce: 1,
		})
	}
	state[hubtypes.ModuleName] = app.AppCodec().MustMarshalJSON(&hub)
}

// On a chain with real value governance cannot turn the V1 protocol off again.
func TestGovernanceKeepsV1OnWhereThereIsRealValue(t *testing.T) {
	app := newTestApp(t)
	state, _ := custodyGenesis(t, app)
	setV1Tasks(t, app, state)
	require.NoError(t, initChain(app, state))
	for chainID, keeps := range map[string]bool{
		"trueopen-1": true, "trueopen-rehearsal-1": true, "trueopen-testnet-1": false, "trueopen-localnet-1": false, "trueopen-test-1": false,
	} {
		ctx, _ := app.NewContextLegacy(false, cmtproto.Header{ChainID: chainID, Height: 2}).CacheContext()
		params, err := app.TaskKeeper.Params.Get(ctx)
		require.NoError(t, err)
		meta, err := app.TaskKeeper.GetTaskParamsMeta(ctx)
		require.NoError(t, err)
		params.Verification.V1ProtocolEnabled = false
		_, err = taskkeeper.NewMsgServerImpl(app.TaskKeeper).UpdateTaskParams(ctx, &tasktypes.MsgUpdateTaskParams{
			Authority: authtypes.NewModuleAddress(govtypes.ModuleName).String(), ExpectedVersion: meta.ParamsVersion, Params: params,
		})
		if keeps {
			require.ErrorContains(t, err, "v1_protocol_enabled stays true", chainID)
		} else {
			require.NoError(t, err, chainID)
		}
	}
}

// Without the hooks nothing would hold governance back, so the app does not start.
func TestTheAppNeedsTheGovernanceHooks(t *testing.T) {
	app := newTestApp(t)
	require.NoError(t, app.TaskKeeper.CheckGovernanceHooks())
	app.TaskKeeper.SetEconHooks(taskkeeper.EconHooks{Review: reviewAuthority{app.CustodyKeeper}})
	require.ErrorContains(t, app.TaskKeeper.CheckGovernanceHooks(), "SetEconHooks was not called")
	require.NoError(t, app.HubKeeper.CheckEconomicsWiring())
	app.HubKeeper.SetEconomicsHooks(nil, nil, nil)
	require.ErrorContains(t, app.HubKeeper.CheckEconomicsWiring(), "SetEconomicsHooks was not called")
}

// The check for mixed proposals passes this one, so only the timelock check can
// refuse it.
func TestProposalTimelockGuardIsWiredIntoApp(t *testing.T) {
	app := bootAppMinimal(t)
	ctx := app.NewUncachedContext(true, cmtproto.Header{ChainID: SimAppChainID, Height: 2})
	_, err := app.App.BaseApp.AnteHandler()(ctx, stubTx{msgs: []sdk.Msg{submission(t, &hubtypes.MsgUpdateHubParams{})}}, false)
	require.ErrorContains(t, err, "must be wrapped")
}
