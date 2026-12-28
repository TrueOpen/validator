package app

import (
	"bytes"
	"testing"
	"time"

	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	hubkeeper "github.com/TrueOpen/node/x/hub/keeper"
	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	stakebooktypes "github.com/TrueOpen/node/x/stakebook/types"
)

// The time the ServiceBond query names is the first second at which the bootstrap
// funds of a node no longer count at admission, with the real stakebook behind it.
// What the query leaves without them is then what admission counts, so a reader that
// stops counting them early never counts more than the chain does.
func TestServiceBondQueryNamesTheEndOfBootstrapFunds(t *testing.T) {
	const (
		unit = uint64(1) // the pool of the fixture is small
		day  = int64(86_400)
		end  = int64(20_700) * day
	)
	app := newTestApp(t)
	state, _ := bootstrapGenesis(t, app)
	require.NoError(t, initChain(app, state))
	ctx := app.NewContextLegacy(false, cmtproto.Header{ChainID: SimAppChainID, Height: 3, Time: time.Unix(20_600*day, 0)})
	require.NoError(t, app.activateEconomics(ctx, proposedEconomics()))
	stakebook, err := app.StakebookKeeper.Params.Get(ctx)
	require.NoError(t, err)
	for i, c := range []struct {
		name           string
		own, lent      uint64
		before, atOnce uint64 // the bond that counts before the end and from it on
	}{
		{name: "own bond and funds", own: 1000 * unit, lent: 200 * unit, before: 1200 * unit, atOnce: 1000 * unit},
		{name: "funds only", lent: 300 * unit, before: 300 * unit},
		{name: "own bond only", own: 1000 * unit, before: 1000 * unit, atOnce: 1000 * unit},
	} {
		t.Run(c.name, func(t *testing.T) {
			raw := make([]byte, 20)
			raw[0], raw[1] = 1, byte(i+1)
			node, operator := sdk.AccAddress(raw), sdk.AccAddress(raw).String()
			pub := (&secp256k1.PrivKey{Key: bytes.Repeat([]byte{byte(0x64 + i)}, 32)}).PubKey().(*secp256k1.PubKey)
			require.NoError(t, app.HubKeeper.StoreCortexNode(ctx, operator, hubtypes.CortexNodeState{
				SchemaVersion: 1, OperatorAddress: operator, CurrentServicePubkey: pub.Key, ServiceAuthorizationNonce: 1,
				CurrentServiceAddress: sdk.AccAddress(hubtypes.ServicePubKeyAddress(pub)).String(),
				ServiceKeyStatus:      hubtypes.ServiceKeyStatus_SERVICE_KEY_STATUS_ACTIVE, RegisteredHeight: 1, UpdatedHeight: 1,
			}))
			if c.lent > 0 {
				require.NoError(t, app.StakebookKeeper.AllocateBootstrapFor(ctx, sdk.MustAccAddressFromBech32(stakebook.BootstrapOperatorAddress), node,
					uint32(stakebooktypes.StakeRole_STAKE_ROLE_GPU), c.lent, uint64(end/day), 1))
			}
			require.NoError(t, app.HubKeeper.WriteServiceBondValue(ctx, hubtypes.NewServiceBondKey(operator), hubtypes.ServiceBondState{
				OperatorAddress: operator, ActiveBond: c.own, BondVersion: 1, Status: hubtypes.ServiceBondStatusActive,
			}))
			at := func(seconds int64) (*hubtypes.ServiceBondAdmissionV1, uint64) {
				then := ctx.WithBlockTime(time.Unix(seconds, 0))
				answer, err := hubkeeper.NewQueryServerImpl(app.HubKeeper).ServiceBond(then, &hubtypes.QueryServiceBondRequest{OperatorAddress: operator})
				require.NoError(t, err)
				require.NotNil(t, answer.Admission)
				counted, ok := app.HubKeeper.GetServiceBond(then, node, 1, false)
				require.True(t, ok)
				require.Equal(t, shared.NewAmount(counted.EffectiveActiveBond), answer.Admission.EffectiveBond)
				return answer.Admission, counted.EffectiveActiveBond
			}
			wantEnd := uint64(0)
			if c.lent > 0 {
				wantEnd = uint64(end)
			}
			for _, seconds := range []int64{20_600 * day, end - 1} {
				view, counted := at(seconds)
				require.Equal(t, c.before, counted)
				require.Equal(t, shared.NewAmount(c.lent), view.BootstrapBond)
				require.Equal(t, wantEnd, view.BootstrapExpiryTime)
				require.Equal(t, c.atOnce, counted-c.lent, "what is left without the funds is what counts from the end on")
			}
			for _, seconds := range []int64{end, end + 1} {
				view, counted := at(seconds)
				require.Equal(t, c.atOnce, counted)
				require.Equal(t, shared.NewAmount(0), view.BootstrapBond)
				require.Zero(t, view.BootstrapExpiryTime)
			}
		})
	}
}
