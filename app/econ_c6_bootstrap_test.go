package app

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	sdkmath "cosmossdk.io/math"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	stakebooktypes "github.com/TrueOpen/node/x/stakebook/types"
)

// bootstrapGenesis is nativeTokenGenesis with 1,000 uto1 in the pool account,
// 400 of them lent to the validator of that fixture.
func bootstrapGenesis(t *testing.T, app *App) (map[string]json.RawMessage, []byte) {
	t.Helper()
	state, valHash := nativeTokenGenesis(t, app)
	cdc := app.AppCodec()

	var gs stakebooktypes.GenesisState
	cdc.MustUnmarshalJSON(state[stakebooktypes.ModuleName], &gs)
	validator := gs.ValidatorStakes[0].ValidatorAddress
	gs.Params.BootstrapOperatorAddress = gs.ChannelStakes[0].ChannelAddress
	gs.ValidatorStakes[0].SelfBootstrap = shared.NewAmount(400)
	gs.BootstrapSlots = []stakebooktypes.BootstrapSlot{{
		Address: validator, Role: stakebooktypes.StakeRole_STAKE_ROLE_VALIDATOR, Amount: shared.NewAmount(400), ExpiryDay: 20_700, AllocationId: 1,
	}}
	gs.NextAllocationId = 2
	gs.BootstrapPool.Available, gs.BootstrapPool.Allocated = shared.NewAmount(600), shared.NewAmount(400)
	gs.BootstrapPool.RoleUsage = []stakebooktypes.BootstrapRoleUsage{{Role: stakebooktypes.StakeRole_STAKE_ROLE_VALIDATOR, Allocated: shared.NewAmount(400), Frozen: shared.NewAmount(0)}}
	state[stakebooktypes.ModuleName] = cdc.MustMarshalJSON(&gs)

	var bank banktypes.GenesisState
	cdc.MustUnmarshalJSON(state[banktypes.ModuleName], &bank)
	moved := sdk.NewCoins(sdk.NewCoin(shared.NativeDenom, sdkmath.NewInt(1_000)))
	payer := -1
	for i := range bank.Balances {
		if bank.Balances[i].Coins.IsAllGTE(moved) {
			payer = i
			break
		}
	}
	require.GreaterOrEqual(t, payer, 0, "an account of the fixture must have the coins")
	bank.Balances[payer].Coins = bank.Balances[payer].Coins.Sub(moved...)
	bank.Balances = append(bank.Balances, banktypes.Balance{
		Address: authtypes.NewModuleAddress(stakebooktypes.BootstrapPoolModuleName).String(), Coins: moved,
	})
	state[banktypes.ModuleName] = cdc.MustMarshalJSON(&bank)
	return state, valHash
}

func TestBootstrapFundsInTheApplication(t *testing.T) {
	app := newTestApp(t)
	state, valHash := bootstrapGenesis(t, app)
	require.NoError(t, initChain(app, state))
	commitFirstBlocks(t, app, valHash, 2)
	exported, err := app.ExportAppStateAndValidators(false, nil, nil)
	require.NoError(t, err)
	modules := map[string]json.RawMessage{}
	require.NoError(t, json.Unmarshal(exported.AppState, &modules))
	require.JSONEq(t, string(state[stakebooktypes.ModuleName]), string(modules[stakebooktypes.ModuleName]))

	ctx := app.NewUncachedContext(false, cmtproto.Header{ChainID: SimAppChainID, Height: 3, Time: time.Unix(20_600*86_400, 0)})
	k := app.StakebookKeeper
	require.NoError(t, k.EnsureBootstrapInvariant(ctx))
	var gs stakebooktypes.GenesisState
	app.AppCodec().MustUnmarshalJSON(state[stakebooktypes.ModuleName], &gs)
	operator := sdk.MustAccAddressFromBech32(gs.Params.BootstrapOperatorAddress)
	validator := sdk.MustAccAddressFromBech32(gs.BootstrapSlots[0].Address)
	role := uint32(stakebooktypes.StakeRole_STAKE_ROLE_VALIDATOR)
	require.ErrorIs(t, k.AllocateBootstrapFor(ctx, operator, validator, role, 100, 20_780, 0), stakebooktypes.ErrNotRegistered)
	require.NoError(t, app.StakingKeeper.SetValidator(ctx, stakingtypes.Validator{
		OperatorAddress: sdk.ValAddress(validator).String(), Tokens: sdkmath.ZeroInt(), DelegatorShares: sdkmath.LegacyZeroDec(), MinSelfDelegation: sdkmath.OneInt(),
	}))
	require.NoError(t, k.AllocateBootstrapFor(ctx, operator, validator, role, 100, 20_780, 0))
	taken, err := k.SlashBootstrap(ctx, validator, role, 50, true)
	require.NoError(t, err)
	require.Equal(t, uint64(50), taken)
	require.NoError(t, k.EnsureBootstrapInvariant(ctx))
}

// The coins a GPU node adds to its bond send the same amount of bootstrap funds
// back to the pool, through the modules as the application connects them.
func TestGPUBondReturnsBootstrapFundsToThePool(t *testing.T) {
	app := newTestApp(t)
	state, _ := bootstrapGenesis(t, app)
	require.NoError(t, initChain(app, state))
	ctx := app.NewContextLegacy(false, cmtproto.Header{ChainID: SimAppChainID, Height: 3, Time: time.Unix(20_600*86_400, 0)})
	require.NoError(t, app.activateEconomics(ctx, proposedEconomics()))

	raw := make([]byte, 20)
	raw[0] = 1
	node, operator := sdk.AccAddress(raw), sdk.AccAddress(raw).String()
	pub := (&secp256k1.PrivKey{Key: bytes.Repeat([]byte{0x64}, 32)}).PubKey().(*secp256k1.PubKey)
	require.NoError(t, app.HubKeeper.StoreCortexNode(ctx, operator, hubtypes.CortexNodeState{
		SchemaVersion: 1, OperatorAddress: operator, CurrentServicePubkey: pub.Key, ServiceAuthorizationNonce: 1,
		CurrentServiceAddress: sdk.AccAddress(hubtypes.ServicePubKeyAddress(pub)).String(),
		ServiceKeyStatus:      hubtypes.ServiceKeyStatus_SERVICE_KEY_STATUS_ACTIVE, RegisteredHeight: 1, UpdatedHeight: 1,
	}))
	require.NoError(t, app.HubKeeper.WriteServiceBondValue(ctx, hubtypes.NewServiceBondKey(operator), hubtypes.ServiceBondState{
		OperatorAddress: operator, ActiveBond: 0, BondVersion: 1, Status: hubtypes.ServiceBondStatus_SERVICE_BOND_STATUS_REGISTERED,
	}))
	params, err := app.StakebookKeeper.Params.Get(ctx)
	require.NoError(t, err)
	role := uint32(stakebooktypes.StakeRole_STAKE_ROLE_GPU)
	require.NoError(t, app.StakebookKeeper.AllocateBootstrapFor(ctx, sdk.MustAccAddressFromBech32(params.BootstrapOperatorAddress), node, role, 300, 20_780, 0))

	for _, step := range []struct{ amount, lent, available uint64 }{{100, 200, 400}, {250, 0, 600}} {
		_, err := app.HubKeeper.StakeService(ctx, operator, step.amount, 3, 0)
		require.NoError(t, err)
		lent, err := app.StakebookKeeper.BootstrapOf(ctx, node, role)
		require.NoError(t, err)
		require.Equal(t, step.lent, lent)
		pool, err := app.StakebookKeeper.BootstrapPool.Get(ctx)
		require.NoError(t, err)
		require.Equal(t, shared.NewAmount(step.available), pool.Available)
		require.NoError(t, app.StakebookKeeper.EnsureBootstrapInvariant(ctx))
	}
	bond, err := app.HubKeeper.GetServiceBondState(ctx, operator)
	require.NoError(t, err)
	require.Equal(t, uint64(350), bond.ActiveBond)
	require.Equal(t, uint64(300), bond.EffectiveActiveBond, "what replaced the funds is in force at once")
}

func TestBootstrapPoolMustMatchItsAccount(t *testing.T) {
	app := newTestApp(t)
	state, _ := bootstrapGenesis(t, app)
	var gs stakebooktypes.GenesisState
	app.AppCodec().MustUnmarshalJSON(state[stakebooktypes.ModuleName], &gs)
	gs.BootstrapPool.Available = shared.NewAmount(601)
	state[stakebooktypes.ModuleName] = app.AppCodec().MustMarshalJSON(&gs)
	require.ErrorContains(t, initChain(app, state), "bootstrap book does not add up")
}
