package keeper_test

import (
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/hub/keeper"
	"github.com/TrueOpen/node/x/hub/types"
)

// A chain may register models for free. The message, the export and the import
// all have to accept a fee of zero, and a stake of zero stays refused.
func TestModelRegistrationMayBeFree(t *testing.T) {
	f := initFixture(t)
	const denom = "uusdc"
	f.ctx = sdk.WrapSDKContext(sdk.UnwrapSDKContext(f.ctx).WithChainID("registration-chain"))
	genesis := types.DefaultGenesis()
	genesis.Params.Treasury.ModelProfileRegistrationFee = types.AmountFromUint64(0)
	genesis.Params.Treasury.ProfileVersionUpdateFee = types.AmountFromUint64(0)
	require.NoError(t, f.keeper.InitGenesis(f.ctx, *genesis))
	registrant := hubIdentity(t, 170)
	registerHubTestAccount(t, f, registrant)
	f.ctx = sdk.WrapSDKContext(sdk.UnwrapSDKContext(f.ctx).WithBlockHeight(25))
	server := keeper.NewMsgServerImpl(f.keeper, types.MsgServerDependencies{TaskSafetyWindowProvider: staticTaskSafetyWindows{}})

	profile := testModelProfileProjection("registration-chain", registrant.Address, "free-model", 1, testServiceBondMinInitial)
	profile.MinStake.Denom = denom
	profile.RegistrationFee = sdk.NewInt64Coin(denom, 0)

	noStake := profile
	noStake.MinStake = sdk.NewInt64Coin(denom, 0)
	_, err := server.RegisterModelProfile(f.ctx, signedModelProfileRequest(t, f, registrant, noStake))
	require.ErrorContains(t, err, "min_stake amount must be positive")

	response, err := server.RegisterModelProfile(f.ctx, signedModelProfileRequest(t, f, registrant, profile))
	require.NoError(t, err)
	require.Equal(t, types.AmountFromUint64(0), response.RegistrationFeePaid)
	require.Zero(t, f.bank.balance(authtypes.NewModuleAddress(types.TreasuryModuleName).String(), denom))

	exported, err := f.keeper.ExportGenesis(f.ctx)
	require.NoError(t, err)
	require.NoError(t, exported.Validate())
	require.Len(t, exported.Profiles, 1)
}
