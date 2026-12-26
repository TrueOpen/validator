package app

import (
	"testing"
	"time"

	"cosmossdk.io/collections"
	sdkmath "cosmossdk.io/math"
	abci "github.com/cometbft/cometbft/abci/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/cosmos/cosmos-sdk/baseapp"
	sdk "github.com/cosmos/cosmos-sdk/types"
	slashingtypes "github.com/cosmos/cosmos-sdk/x/slashing/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"

	emissiontypes "github.com/TrueOpen/node/x/emission/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// doubleSignChain is a chain with the native token whose one consensus Validator
// is the operator that has 7 of its own stake and 7 delegated in x/stakebook. It
// earns on day 20600, which is open.
func doubleSignChain(t *testing.T) (app *App, ctx sdk.Context, operator sdk.AccAddress, cons sdk.ConsAddress) {
	t.Helper()
	const day = uint64(20_600)
	operator = make(sdk.AccAddress, 20)
	operator[0] = 8
	app = newTestApp(t)
	state, valHash := nativeTokenGenesis(t, app)
	var staking stakingtypes.GenesisState
	app.AppCodec().MustUnmarshalJSON(state[stakingtypes.ModuleName], &staking)
	require.Len(t, staking.Validators, 1)
	staking.Validators[0].OperatorAddress = sdk.ValAddress(operator).String()
	for i := range staking.Delegations {
		staking.Delegations[i].ValidatorAddress = staking.Validators[0].OperatorAddress
	}
	state[stakingtypes.ModuleName] = app.AppCodec().MustMarshalJSON(&staking)
	var emission emissiontypes.GenesisState
	app.AppCodec().MustUnmarshalJSON(state[emissiontypes.ModuleName], &emission)
	emission.DayPayeeWeights = append(emission.DayPayeeWeights, emissiontypes.DayPayeeWeight{
		Day: day, ModelId: make([]byte, 32), PayeeAddress: operator.String(), Role: emissiontypes.RewardRole_REWARD_ROLE_VALIDATOR, StakeWeight: "0",
	})
	state[emissiontypes.ModuleName] = app.AppCodec().MustMarshalJSON(&emission)
	require.NoError(t, initChain(app, state))
	commitFirstBlocks(t, app, valHash, 1)

	limits := cmtproto.EvidenceParams{MaxAgeNumBlocks: 100, MaxAgeDuration: time.Hour}
	ctx = app.NewUncachedContext(false, cmtproto.Header{ChainID: SimAppChainID, Height: 50, Time: time.Unix(int64(day)*86_400+5_000, 0).UTC()}).
		WithConsensusParams(cmtproto.ConsensusParams{Evidence: &limits})
	require.NoError(t, app.EmissionKeeper.DayRecords.Set(ctx, day, emissiontypes.DayRecord{Day: day, Status: emissiontypes.DayStatus_DAY_STATUS_OPEN}))
	params, err := app.SlashingKeeper.GetParams(ctx)
	require.NoError(t, err)
	params.SlashFractionDoubleSign = sdkmath.LegacyMustNewDecFromStr("0.5")
	require.NoError(t, app.SlashingKeeper.SetParams(ctx, params))
	validator, err := app.StakingKeeper.GetValidator(ctx, sdk.ValAddress(operator))
	require.NoError(t, err)
	raw, err := validator.GetConsAddr()
	require.NoError(t, err)
	// An imported Validator has signed nothing yet; x/slashing opens its record with
	// its first signature.
	require.NoError(t, app.SlashingKeeper.SetValidatorSigningInfo(ctx, raw, slashingtypes.NewValidatorSigningInfo(raw, 1, 0, time.Unix(0, 0).UTC(), false, 0)))
	return app, ctx, operator, raw
}

func reportDoubleSign(ctx sdk.Context, cons sdk.ConsAddress) sdk.Context {
	return ctx.WithCometInfo(baseapp.NewBlockInfo([]abci.Misbehavior{{
		Type: abci.MisbehaviorType_DUPLICATE_VOTE, Validator: abci.Validator{Address: cons, Power: 1},
		Height: ctx.BlockHeight() - 1, Time: ctx.BlockTime().Add(-time.Second), TotalVotingPower: 1,
	}}, nil, nil, abci.CommitInfo{}))
}

func economicPenalty(t *testing.T, app *App, ctx sdk.Context, operator sdk.AccAddress) (self, delegated string, forfeited bool) {
	t.Helper()
	stake, err := app.StakebookKeeper.ValidatorStakes.Get(ctx, operator.String())
	require.NoError(t, err)
	reward, err := app.EmissionKeeper.ValidatorDayRewards.Get(ctx, collections.Join(uint64(20_600), operator.String()))
	require.NoError(t, err)
	return stake.SelfReal.AtomicUnits, stake.DelegatedTotal.AtomicUnits, reward.Forfeited
}

func TestDoubleSignTakesTheNativeStakeAndTheReward(t *testing.T) {
	app, ctx, operator, cons := doubleSignChain(t)
	supply := app.BankKeeper.GetSupply(ctx, shared.NativeDenom)
	require.NoError(t, app.EvidenceKeeper.BeginBlocker(reportDoubleSign(ctx, cons)))
	require.True(t, app.SlashingKeeper.IsTombstoned(ctx, cons))
	self, delegated, forfeited := economicPenalty(t, app, ctx, operator)
	require.Equal(t, "0", self, "half of 14 is taken from the operator's own stake first")
	require.Equal(t, "7", delegated)
	require.True(t, forfeited)
	require.Equal(t, supply, app.BankKeeper.GetSupply(ctx, shared.NativeDenom), "nothing is burned")
	require.NoError(t, app.ensureNativeTokenState(ctx))

	require.NoError(t, app.EvidenceKeeper.BeginBlocker(reportDoubleSign(ctx, cons)))
	_, delegated, _ = economicPenalty(t, app, ctx, operator)
	require.Equal(t, "7", delegated, "a second report costs nothing more")
}

// An offline Validator is slashed by x/slashing itself, never through x/evidence.
func TestOfflineValidatorKeepsItsNativeStake(t *testing.T) {
	app, ctx, operator, cons := doubleSignChain(t)
	keeper := ProvideEvidenceSlashingKeeper(app.SlashingKeeper, app.StakingKeeper, app.StakebookKeeper, app.EmissionKeeper)
	half := sdkmath.LegacyMustNewDecFromStr("0.5")
	require.NoError(t, app.SlashingKeeper.Slash(ctx, cons, half, 1, 48))
	require.NoError(t, keeper.SlashWithInfractionReason(ctx, cons, half, 1, 48, stakingtypes.Infraction_INFRACTION_DOWNTIME))
	self, delegated, forfeited := economicPenalty(t, app, ctx, operator)
	require.Equal(t, []any{"7", "7", false}, []any{self, delegated, forfeited})
}

// Broken economic state must not keep a double signer in the set or stop the chain.
func TestDoubleSignRemovesTheValidatorWhenTheStakebookFails(t *testing.T) {
	app, ctx, operator, cons := doubleSignChain(t)
	stake, err := app.StakebookKeeper.ValidatorStakes.Get(ctx, operator.String())
	require.NoError(t, err)
	stake.SelfReal = shared.Amount{AtomicUnits: "not a number"}
	require.NoError(t, app.StakebookKeeper.ValidatorStakes.Set(ctx, operator.String(), stake))
	require.NoError(t, app.EvidenceKeeper.BeginBlocker(reportDoubleSign(ctx, cons)))
	require.True(t, app.SlashingKeeper.IsTombstoned(ctx, cons))
	self, delegated, forfeited := economicPenalty(t, app, ctx, operator)
	require.Equal(t, []any{"not a number", "7", true}, []any{self, delegated, forfeited}, "the reward is taken all the same")
}

func TestDoubleSignTimeComesFromTheReport(t *testing.T) {
	cons := sdk.ConsAddress{1}
	ctx := sdk.Context{}.WithBlockHeight(9).WithBlockTime(time.Unix(1_000, 0))
	require.Equal(t, uint64(1_000), doubleSignTime(ctx, cons, 8))
	ctx = reportDoubleSign(ctx, cons)
	require.Equal(t, uint64(999), doubleSignTime(ctx, cons, 8))
	require.Equal(t, uint64(1_000), doubleSignTime(ctx, cons, 7))
	require.Equal(t, uint64(1_000), doubleSignTime(ctx, sdk.ConsAddress{2}, 8))
}
