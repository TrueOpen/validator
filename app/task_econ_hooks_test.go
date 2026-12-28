package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"cosmossdk.io/collections"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"

	emissiontypes "github.com/TrueOpen/node/x/emission/types"
	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	stakebookkeeper "github.com/TrueOpen/node/x/stakebook/keeper"
	stakebooktypes "github.com/TrueOpen/node/x/stakebook/types"
	tasktypes "github.com/TrueOpen/node/x/task/types"
	timelocktypes "github.com/TrueOpen/node/x/timelock/types"
)

// setV1Tasks sets the fee rule and the protocol a genesis needs to move to fee
// rule 5.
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
	hub.Params = hub.Params.WithV1C3Recommended()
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

func TestTaskEconHooksReachTheModules(t *testing.T) {
	app := newTestApp(t)
	state, valHash := nativeTokenGenesis(t, app)
	require.NoError(t, initChain(app, state))
	commitFirstBlocks(t, app, valHash, 1)
	ctx := app.NewUncachedContext(false, cmtproto.Header{ChainID: SimAppChainID, Height: 2, Time: time.Unix(20_600*86_400, 0)})
	hooks := app.taskEconHooks()
	account := func(b byte) sdk.AccAddress {
		raw := make([]byte, 20)
		raw[0] = b
		return raw
	}

	inQuota, overQuota, err := hooks.Quota.ChannelFeeRates(ctx)
	require.NoError(t, err)
	params, err := app.StakebookKeeper.Params.Get(ctx)
	require.NoError(t, err)
	require.Equal(t, []uint32{params.FeeInQuotaBps, params.FeeOverQuotaBps}, []uint32{inQuota, overQuota})

	// Account 5 is bound to the channel of account 6 in the genesis.
	channel, reserved, err := hooks.Quota.ReserveQuota(ctx, account(5), 20_600, 1)
	require.NoError(t, err)
	require.Equal(t, account(6).String(), channel)
	require.LessOrEqual(t, reserved, uint64(1))
	channel, _, err = hooks.Quota.ReserveQuota(ctx, account(77), 20_600, 1)
	require.NoError(t, err)
	require.Empty(t, channel)

	model := append([]byte{1}, make([]byte, 31)...)
	spec, listed, err := hooks.Policy.WhitelistedSpec(ctx, model, 1)
	require.NoError(t, err)
	require.True(t, listed)
	require.Equal(t, model, spec)
	_, listed, err = hooks.Policy.WhitelistedSpec(ctx, model, 2)
	require.NoError(t, err)
	require.False(t, listed)
	for payer, want := range map[byte]bool{2: true, 3: false} {
		subsidy, err := hooks.Policy.IsSubsidyPayer(ctx, account(payer))
		require.NoError(t, err)
		require.Equal(t, want, subsidy)
	}

	allowed, err := hooks.Gateway.GatewayMayDispatch(ctx, account(4))
	require.NoError(t, err)
	require.False(t, allowed, "a gateway without stake takes no order")

	pool, err := app.EmissionKeeper.ValidatorCashPool.Get(ctx)
	require.NoError(t, err)
	require.NoError(t, hooks.Ledger.CreditValidatorCash(ctx, 3))
	after, err := app.EmissionKeeper.ValidatorCashPool.Get(ctx)
	require.NoError(t, err)
	before, err := shared.ParseAmount(pool.Balance)
	require.NoError(t, err)
	require.Equal(t, shared.NewAmount(before+3), after.Balance)

	// The per-order limit reaches the samples of the model.
	limiter, ok := hooks.Policy.(tasktypes.OrderEmissionLimiter)
	require.True(t, ok)
	require.NoError(t, app.EmissionKeeper.DayRecords.Set(ctx, 20_600, emissiontypes.DayRecord{
		Day: 20_600, Status: emissiontypes.DayStatus_DAY_STATUS_OPEN, Params: emissiontypes.DefaultParams(),
	}))
	samples := func() (total uint64) {
		row, err := app.EmissionKeeper.DayModelSamples.Get(ctx, collections.Join(uint64(20_600), collections.Join(model, uint32(1))))
		require.NoError(t, err)
		for _, bucket := range row.QuantityBuckets {
			total += bucket.Count
		}
		return total
	}
	sampled := samples()
	counted, err := limiter.LimitOrderAmount(ctx, account(5), model, 1, 1, 4, 100)
	require.NoError(t, err)
	require.Equal(t, uint64(25), counted, "the reference quantity of the genesis is one")
	require.Equal(t, sampled+1, samples())
}

func TestTaskEconHooksKeepV1OnWhereThereIsRealValue(t *testing.T) {
	keepsV1On := newTestApp(t).taskEconHooks().KeepsV1On
	for chainID, keeps := range map[string]bool{
		"trueopen-1": true, "trueopen-rehearsal-1": true, "trueopen-testnet-1": false, "trueopen-localnet-1": false, "trueopen-test-1": false,
	} {
		require.Equal(t, keeps, keepsV1On(chainID), chainID)
	}
}

func TestTaskEconHooksKeepTheMaterialRuleWhereThereIsRealValue(t *testing.T) {
	allows := newTestApp(t).taskEconHooks().AllowsMaterialLockRule
	materialLockReady = false
	t.Cleanup(func() { materialLockReady = true })
	for ready, onMainnet := range map[bool]map[uint32]bool{false: {0: false, 1: false}, true: {0: false, 1: true}} {
		materialLockReady = ready
		for rule, allowed := range onMainnet {
			require.Equal(t, allowed, allows("trueopen-1", rule), "rule %d, ready %t", rule, ready)
			require.True(t, allows("trueopen-testnet-2", rule))
		}
	}
}

// Every field is set to a value of its own, so a field the conversion forgets or
// swaps shows up.
// The penalties of x/task reach the rewards of x/emission.
func TestTaskPenaltiesReachTheDayLedger(t *testing.T) {
	const day = uint64(20_600)
	app := newTestApp(t)
	state, valHash := nativeTokenGenesis(t, app)
	require.NoError(t, initChain(app, state))
	commitFirstBlocks(t, app, valHash, 1)
	ctx := app.NewUncachedContext(false, cmtproto.Header{ChainID: SimAppChainID, Height: 2, Time: time.Unix(int64(day)*86_400, 0)})
	record := emissiontypes.DayRecord{Day: day, Status: emissiontypes.DayStatus_DAY_STATUS_OPEN}
	require.NoError(t, app.EmissionKeeper.DayRecords.Set(ctx, day, record))
	account := func(b byte) sdk.AccAddress { return append([]byte{b}, make([]byte, 19)...) }
	model := append([]byte{1}, make([]byte, 31)...)
	row := func(payee sdk.AccAddress, role emissiontypes.RewardRole) emissiontypes.DayPayeeWeight {
		value, err := app.EmissionKeeper.DayPayeeWeights.Get(ctx, collections.Join4(day, collections.Join(model, uint32(1)), payee.String(), uint32(role)))
		if !errors.Is(err, collections.ErrNotFound) {
			require.NoError(t, err)
		}
		return value
	}
	worker, gateway := account(3), account(4)
	ledger := app.taskEconHooks().Ledger
	flow := tasktypes.OrderFlow{
		TaskID: []byte{9}, Day: day, ModelID: model, ProfileVersion: 1, Payer: account(5), Gateway: gateway, Worker: worker,
		ComputeAmount: 100, InferenceFee: 90, Basis: tasktypes.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_DRAWN,
	}
	before := row(worker, emissiontypes.RewardRole_REWARD_ROLE_INFERENCE).Weight
	require.NoError(t, ledger.OnOrderFinal(ctx, flow))
	require.Equal(t, before+90, row(worker, emissiontypes.RewardRole_REWARD_ROLE_INFERENCE).Weight)
	require.Equal(t, uint64(100), row(gateway, emissiontypes.RewardRole_REWARD_ROLE_GATEWAY).Weight)
	require.ErrorIs(t, ledger.RevokeOrderFlow(ctx, flow, account(5)), tasktypes.ErrFlowNotRevocable, "the payer is no party to blame")
	require.NoError(t, ledger.RevokeOrderFlow(ctx, flow, gateway))
	require.Equal(t, before, row(worker, emissiontypes.RewardRole_REWARD_ROLE_INFERENCE).Weight)
	require.Zero(t, row(gateway, emissiontypes.RewardRole_REWARD_ROLE_GATEWAY).Weight)
	flow.Day = day - 50
	require.ErrorIs(t, ledger.RevokeOrderFlow(ctx, flow, gateway), tasktypes.ErrFlowNotRevocable)

	require.NoError(t, ledger.ForfeitDayReward(ctx, day, worker, true))
	require.True(t, row(worker, emissiontypes.RewardRole_REWARD_ROLE_CHECKER).Forfeited)
	require.False(t, row(worker, emissiontypes.RewardRole_REWARD_ROLE_INFERENCE).Forfeited, "the other role is kept")
	require.NoError(t, ledger.ForfeitDayReward(ctx, day, worker, false))
	require.True(t, row(worker, emissiontypes.RewardRole_REWARD_ROLE_INFERENCE).Forfeited)
	record.Status = emissiontypes.DayStatus_DAY_STATUS_MATURED
	require.NoError(t, app.EmissionKeeper.DayRecords.Set(ctx, day, record))
	require.NoError(t, ledger.ForfeitDayReward(ctx, day, worker, false), "a minted day is left alone")
}

func TestEmissionOrderFlowKeepsEveryField(t *testing.T) {
	flow := tasktypes.OrderFlow{
		TaskID: []byte{9}, Day: 5, RecordDay: 4, ModelID: bytes.Repeat([]byte{2}, 32), ProfileVersion: 3,
		Payer: sdk.AccAddress{4}, Gateway: sdk.AccAddress{5}, Worker: sdk.AccAddress{6}, ComputeAmount: 8, InferenceFee: 7,
		CheckerFees: []tasktypes.OrderCheckerFee{{Checker: sdk.AccAddress{10}, Amount: 11}, {Checker: sdk.AccAddress{12}, Amount: 13}},
	}
	for kind, basis := range map[tasktypes.DispatchBasisKindV1]emissiontypes.DispatchBasis{
		tasktypes.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_DRAWN:      emissiontypes.DispatchBasisDrawn,
		tasktypes.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_RENEWAL:    emissiontypes.DispatchBasisRenewal,
		tasktypes.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_COMMERCIAL: emissiontypes.DispatchBasisCommercial,
	} {
		flow.Basis = kind
		want := emissiontypes.OrderFlow{
			Day: 5, RecordDay: 4, ModelID: flow.ModelID, ProfileVersion: 3, Payer: flow.Payer, Gateway: flow.Gateway, Worker: flow.Worker,
			ComputeAmount: 8, InferenceFee: 7, Basis: basis,
			CheckerFees: []emissiontypes.CheckerFee{{Checker: sdk.AccAddress{10}, Amount: 11}, {Checker: sdk.AccAddress{12}, Amount: 13}},
		}
		require.Equal(t, want, emissionOrderFlow(flow))
		require.NoError(t, emissionOrderFlow(flow).Validate())
	}
	require.Len(t, tasktypes.DispatchBasisKindV1_name, 4, "a new kind needs its emission counterpart")
}

// The upgrade must not start fee rule 5 by itself. A later upgrade starts it, which
// also fails when the application stops connecting the hooks.
func TestFeeRule5StartsOnlyWhenCalled(t *testing.T) {
	app := newTestApp(t)
	state, _ := nativeTokenGenesis(t, app)
	setV1Tasks(t, app, state)
	require.NoError(t, initChain(app, state))
	// No block is committed: with V1 a block needs the beacon of its proposer.
	ctx := app.NewContextLegacy(false, cmtproto.Header{ChainID: SimAppChainID, Height: 2, Time: time.Unix(20_600*86_400, 0)})
	require.NoError(t, app.activateEconomics(ctx, proposedEconomics()))
	hub, err := app.HubKeeper.Params.Get(ctx)
	require.NoError(t, err)
	require.Equal(t, hubtypes.HubParamsSchemaVersionV4, hub.SchemaVersion)
	task, err := app.TaskKeeper.Params.Get(ctx)
	require.NoError(t, err)
	require.Equal(t, uint64(tasktypes.TaskFeeRuleVersionV3), uint64(task.Fee.FeeRuleVersion))
	require.NoError(t, app.TaskKeeper.MigrateFeeRuleV5(ctx))
	task, err = app.TaskKeeper.Params.Get(ctx)
	require.NoError(t, err)
	require.Equal(t, uint64(tasktypes.TaskFeeRuleVersionV5), uint64(task.Fee.FeeRuleVersion))

	// The stakebook reads the parts of the protocol fee through the hub the
	// application gave it. Without them it would refuse every lower rate.
	stakebook, err := app.StakebookKeeper.Params.Get(ctx)
	require.NoError(t, err)
	meta, err := app.StakebookKeeper.ParamsMeta.Get(ctx)
	require.NoError(t, err)
	lower := func(bps uint32) error {
		cache, _ := ctx.CacheContext()
		changed := stakebook
		changed.FeeInQuotaBps = bps
		_, err := stakebookkeeper.NewMsgServerImpl(app.StakebookKeeper).UpdateStakebookParams(cache, &stakebooktypes.MsgUpdateStakebookParams{
			Authority: authtypes.NewModuleAddress(govtypes.ModuleName).String(), ExpectedVersion: meta.ParamsVersion, Params: changed,
		})
		return err
	}
	parts := tasktypes.RecommendedGatewayFeeBps + tasktypes.RecommendedValidatorFeeBps
	require.NoError(t, lower(parts))
	require.ErrorContains(t, lower(parts-1), "is below gateway_fee_bps")
}

func TestGenesisChecksFeeRule5AcrossModules(t *testing.T) {
	start := func(native bool, change func(*tasktypes.TaskParamsV1, *stakebooktypes.StakebookParamsV1)) error {
		app := newTestApp(t)
		build := minimalGenesisMap
		if native {
			build = nativeTokenGenesis
		}
		state, _ := build(t, app)
		setV1Tasks(t, app, state)
		var task tasktypes.GenesisState
		app.AppCodec().MustUnmarshalJSON(state[tasktypes.ModuleName], &task)
		task.Params = task.Params.WithFeeRuleV5()
		var stakebook stakebooktypes.GenesisState
		app.AppCodec().MustUnmarshalJSON(state[stakebooktypes.ModuleName], &stakebook)
		change(&task.Params, &stakebook.Params)
		state[tasktypes.ModuleName] = app.AppCodec().MustMarshalJSON(&task)
		state[stakebooktypes.ModuleName] = app.AppCodec().MustMarshalJSON(&stakebook)
		return initChain(app, state)
	}
	same := func(*tasktypes.TaskParamsV1, *stakebooktypes.StakebookParamsV1) {}
	require.NoError(t, start(true, same))
	require.ErrorContains(t, start(false, same), "needs the native token")
	require.ErrorContains(t, start(true, func(_ *tasktypes.TaskParamsV1, p *stakebooktypes.StakebookParamsV1) {
		p.FeeInQuotaBps = tasktypes.RecommendedGatewayFeeBps + tasktypes.RecommendedValidatorFeeBps
	}), "less than both total rates")
}

func TestEconModulesUpgradeShortensTheTestnetTimelock(t *testing.T) {
	app := bootAppMinimal(t)
	for chainID, want := range map[string]uint64{
		"trueopen-1": timelocktypes.MainnetMinDelaySeconds, "trueopen-testnet-1": timelocktypes.RecommendedTestnetDelaySeconds,
	} {
		ctx, _ := app.NewUncachedContext(false, cmtproto.Header{ChainID: chainID, Height: 2}).CacheContext()
		require.NoError(t, app.econModulesUpgrade().afterMigrations(ctx))
		params, err := app.TimelockKeeper.Params.Get(ctx)
		require.NoError(t, err)
		require.Equal(t, want, params.DelaySeconds, chainID)
	}
}

// The check for mixed proposals passes this one, so only the timelock check can
// refuse it.
func TestProposalTimelockGuardIsWiredIntoApp(t *testing.T) {
	app := bootAppMinimal(t)
	ctx := app.NewUncachedContext(true, cmtproto.Header{ChainID: SimAppChainID, Height: 2})
	_, err := app.App.BaseApp.AnteHandler()(ctx, stubTx{msgs: []sdk.Msg{submission(t, &hubtypes.MsgUpdateHubParams{})}}, false)
	require.ErrorContains(t, err, "must be wrapped")
}

func TestEconModulesUpgradeListsTasksWithoutTheirRefund(t *testing.T) {
	app := bootAppMinimal(t)
	ctx := app.NewUncachedContext(false, cmtproto.Header{ChainID: SimAppChainID, Height: 2})
	task := tasktypes.TaskKey(bytes.Repeat([]byte{3}, 32))
	require.NoError(t, app.TaskKeeper.TaskCore.Set(ctx, task, tasktypes.TaskCoreState{TaskId: task}))
	require.NoError(t, app.TaskKeeper.V1.AuditMeta.Set(ctx, task, tasktypes.TaskAuditMetaState{ForceClosedHeight: 1}))
	require.NoError(t, app.econModulesUpgrade().afterMigrations(ctx))
	listed, err := app.TaskKeeper.Sweep.UnrefundedTasks.Has(ctx, tasktypes.NewDeadlineIndexKey(1, task))
	require.NoError(t, err)
	require.True(t, listed)
}

func TestEconModulesUpgradeRefusesWorkWithoutABond(t *testing.T) {
	app := newTestApp(t)
	state, valHash := nativeTokenGenesis(t, app)
	require.NoError(t, initChain(app, state))
	commitFirstBlocks(t, app, valHash, 1)
	ctx := app.NewUncachedContext(false, cmtproto.Header{ChainID: SimAppChainID, Height: 2})
	params, err := app.HubKeeper.Params.Get(ctx)
	require.NoError(t, err)
	params.DispatchWeight.WeightRuleVersion = hubtypes.WeightRuleVersionV2
	params.DispatchWeight.StakelessAdmission = true
	require.NoError(t, app.HubKeeper.Params.Set(ctx, params))
	require.ErrorContains(t, app.econModulesUpgrade().afterMigrations(ctx), "economics upgrade refused")
}

// What feeRule5Ready relies on: the app cuts a large order, and a closed day leaves
// out the flow above the concentration limit. Both reach the ledger as in a block.
func TestFeeRule5NeedsTheOrderLimits(t *testing.T) {
	const day = uint64(20_601)
	app := newTestApp(t)
	state, valHash := nativeTokenGenesis(t, app)
	require.NoError(t, initChain(app, state))
	commitFirstBlocks(t, app, valHash, 1)
	ctx := app.NewUncachedContext(false, cmtproto.Header{ChainID: SimAppChainID, Height: 2, Time: time.Unix(int64(day)*86_400+5, 0)})
	require.NoError(t, app.EmissionKeeper.BeginBlocker(ctx))
	record, err := app.EmissionKeeper.DayRecords.Get(ctx, day)
	require.NoError(t, err)
	require.NotZero(t, record.Params.ConcentrationMultipleBps)

	account := func(b byte) sdk.AccAddress { return append([]byte{b}, make([]byte, 19)...) }
	model := append([]byte{1}, make([]byte, 31)...)
	key := collections.Join(model, uint32(1))
	const sent = uint64(100_000_000_000)
	hooks := app.taskEconHooks()
	counted, err := hooks.Policy.(tasktypes.OrderEmissionLimiter).LimitOrderAmount(ctx, account(5), model, 1, 7, 1_000_000_000, sent)
	require.NoError(t, err)
	require.Less(t, counted, sent)

	require.NoError(t, hooks.Ledger.OnOrderFinal(ctx, tasktypes.OrderFlow{
		TaskID: []byte{9}, Day: day, ModelID: model, ProfileVersion: 1, Payer: account(5), Gateway: account(4), Worker: account(3),
		ComputeAmount: sent, InferenceFee: sent, Basis: tasktypes.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_DRAWN,
	}))
	require.NoError(t, app.EmissionKeeper.ShareTotals.Set(ctx, collections.Join(day, key), 100))
	require.NoError(t, app.EmissionKeeper.WorkerShares.Set(ctx, collections.Join3(day, key, account(3).String()), emissiontypes.ShareDenominator/100))
	next := ctx.WithBlockTime(ctx.BlockTime().Add(24 * time.Hour))
	require.NoError(t, app.EmissionKeeper.BeginBlocker(next))
	record, err = app.EmissionKeeper.DayRecords.Get(next, day)
	require.NoError(t, err)
	require.Equal(t, emissiontypes.DayStatus_DAY_STATUS_PUBLISHED, record.Status, record.LastFailureReason)
	row, err := app.EmissionKeeper.DayDispatchFlows.Get(next, collections.Join4(day, account(4).String(), key, account(3).String()))
	require.NoError(t, err)
	excluded, err := shared.ParseAmount(row.ExcludedAmount)
	require.NoError(t, err)
	require.Greater(t, excluded, sent*9/10)
}
