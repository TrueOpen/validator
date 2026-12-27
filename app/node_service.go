package app

import (
	"context"

	sdkmath "cosmossdk.io/math"
	"github.com/cosmos/cosmos-sdk/client"
	nodeservice "github.com/cosmos/cosmos-sdk/client/grpc/node"
	"github.com/cosmos/cosmos-sdk/server/config"
	sdk "github.com/cosmos/cosmos-sdk/types"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
)

// RegisterNodeService registers the node service, whose Config names the gas
// price a client must pay on this node: its own lowest price or the one of the
// chain's transaction policy, whichever is higher.
func (app *App) RegisterNodeService(clientCtx client.Context, cfg config.Config) {
	nodeservice.RegisterServiceServer(app.GRPCQueryRouter(), nodeServiceServer{ServiceServer: nodeservice.NewQueryServer(clientCtx, cfg), hub: app.HubKeeper})
}

type nodeServiceServer struct {
	nodeservice.ServiceServer
	hub interface {
		TxPolicy(ctx context.Context) (hubtypes.TxPolicyState, error)
		GetHubParams(ctx sdk.Context) hubtypes.HubParamsSnapshot
	}
}

func (s nodeServiceServer) Config(ctx context.Context, req *nodeservice.ConfigRequest) (*nodeservice.ConfigResponse, error) {
	response, err := s.ServiceServer.Config(ctx, req)
	if err != nil {
		return nil, err
	}
	policy, err := s.hub.TxPolicy(ctx)
	if err != nil {
		return nil, err
	}
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	response.MinimumGasPrice = lowestGasPrice(sdkCtx.MinGasPrices(), policy.Params, s.hub.GetHubParams(sdkCtx).BusinessDenom).String()
	return response, nil
}

// lowestGasPrice combines the node's prices with the policy, which takes the
// business denom only. The chain's price is rounded up to 18 decimals.
func lowestGasPrice(local sdk.DecCoins, params hubtypes.TxPolicyParamsV1, denom string) sdk.DecCoins {
	if !params.Enabled() {
		return local
	}
	chain := sdkmath.LegacyNewDecFromInt(sdkmath.NewIntFromUint64(params.MinGasPriceNumerator)).QuoRoundUp(sdkmath.LegacyNewDecFromInt(sdkmath.NewIntFromUint64(params.MinGasPriceDenominator)))
	return sdk.NewDecCoins(sdk.NewDecCoinFromDec(denom, sdkmath.LegacyMaxDec(chain, local.AmountOf(denom))))
}
