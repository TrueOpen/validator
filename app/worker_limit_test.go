package app

import (
	"bytes"
	"testing"
	"time"

	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	stakebooktypes "github.com/TrueOpen/node/x/stakebook/types"
)

// The history reads the funds of x/stakebook and the periods of x/task as the
// application connects them.
func TestWorkerLimitsAcrossTheModules(t *testing.T) {
	const day = uint64(20_600)
	role := uint32(stakebooktypes.StakeRole_STAKE_ROLE_GPU)
	for name, change := range map[string]func(*testing.T, *App, sdk.Context, sdk.AccAddress) sdk.Context{
		"the funds expire with the day": func(_ *testing.T, _ *App, ctx sdk.Context, _ sdk.AccAddress) sdk.Context {
			return ctx.WithBlockTime(time.Unix(int64(day+1)*86_400+5, 0))
		},
		"the funds are taken back": func(t *testing.T, app *App, ctx sdk.Context, node sdk.AccAddress) sdk.Context {
			_, err := app.StakebookKeeper.SlashValidatorStake(ctx, node, 5_000, uint64(ctx.BlockTime().Unix()))
			require.NoError(t, err)
			return ctx
		},
	} {
		t.Run(name, func(t *testing.T) {
			app := newTestApp(t)
			state, _ := bootstrapGenesis(t, app)
			require.NoError(t, initChain(app, state))
			var gs stakebooktypes.GenesisState
			app.AppCodec().MustUnmarshalJSON(state[stakebooktypes.ModuleName], &gs)
			node := sdk.MustAccAddressFromBech32(gs.BootstrapSlots[0].Address)
			operator := node.String()
			ctx := app.NewContextLegacy(false, cmtproto.Header{ChainID: SimAppChainID, Height: 3, Time: time.Unix(int64(day)*86_400, 0)})
			require.NoError(t, app.activateEconomics(ctx, proposedEconomics()))
			params, err := app.HubKeeper.Params.Get(ctx)
			require.NoError(t, err)
			params.Service.WorkerQuotaPeriodValueBpsOfBond, params.WorkerLimitHistoryStartHeight = 5_000, 10
			require.NoError(t, params.Validate())
			require.NoError(t, app.HubKeeper.Params.Set(ctx, params))
			task, err := app.TaskKeeper.Params.Get(ctx)
			require.NoError(t, err)
			task.Verification.BatchSettlementPeriodBlocks = 100
			require.NoError(t, app.TaskKeeper.Params.Set(ctx, task))

			ctx = ctx.WithBlockHeight(20)
			pub := (&secp256k1.PrivKey{Key: bytes.Repeat([]byte{0x65}, 32)}).PubKey().(*secp256k1.PubKey)
			require.NoError(t, app.HubKeeper.StoreCortexNode(ctx, operator, hubtypes.CortexNodeState{
				SchemaVersion: 1, OperatorAddress: operator, CurrentServicePubkey: pub.Key, ServiceAuthorizationNonce: 1,
				CurrentServiceAddress: sdk.AccAddress(hubtypes.ServicePubKeyAddress(pub)).String(),
				ServiceKeyStatus:      hubtypes.ServiceKeyStatus_SERVICE_KEY_STATUS_ACTIVE, RegisteredHeight: 1, UpdatedHeight: 1,
			}))
			require.NoError(t, app.HubKeeper.WriteServiceBondValue(ctx, hubtypes.NewServiceBondKey(operator), hubtypes.ServiceBondState{
				OperatorAddress: operator, ActiveBond: 1_000, EffectiveActiveBond: 1_000, BondVersion: 1, Status: hubtypes.ServiceBondStatusActive,
			}))
			stakebook, err := app.StakebookKeeper.Params.Get(ctx)
			require.NoError(t, err)
			require.NoError(t, app.StakebookKeeper.AllocateBootstrapFor(ctx, sdk.MustAccAddressFromBech32(stakebook.BootstrapOperatorAddress), node, role, 300, day+1))
			require.NoError(t, app.HubKeeper.RecordWorkerQuotaUsage(ctx, operator, 0, 100, 20))

			limits := func(from, to uint64) []uint64 {
				got, known, err := app.HubKeeper.WorkerLimitsBetween(ctx, operator, from, to)
				require.NoError(t, err)
				require.True(t, known)
				return []uint64{got.MinBond, got.MinQuotaLeft}
			}
			ctx = ctx.WithBlockHeight(130)
			require.Equal(t, []uint64{1_300, 650}, limits(100, 130), "the order counts in the period before")
			require.LessOrEqual(t, limits(20, 99)[1], uint64(550))
			// A write in this range settles what the ranges before it were.
			require.NoError(t, app.HubKeeper.RecordWorkerQuotaUsage(ctx, operator, 1, 50, 130))
			ctx = change(t, app, ctx.WithBlockHeight(250), node)
			usable, err := app.StakebookKeeper.UsableBootstrapOf(ctx, node, role)
			require.NoError(t, err)
			require.Zero(t, usable)
			require.Equal(t, []uint64{1_000, 500}, limits(200, 250))
		})
	}
}
