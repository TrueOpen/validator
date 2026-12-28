package app

import (
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
)

func TestLowestGasPrice(t *testing.T) {
	price := func(s string) sdk.DecCoins {
		coins, err := sdk.ParseDecCoins(s)
		require.NoError(t, err)
		return coins
	}
	require.Equal(t, price("0.1uother"), lowestGasPrice(price("0.1uother"), hubtypes.TxPolicyParamsV1{}, "uusdc"))
	policy := hubtypes.RecommendedTxPolicyParams()
	require.Equal(t, price("0.005uusdc"), lowestGasPrice(price("0.1uother,0.001uusdc"), policy, "uusdc"))
	require.Equal(t, price("6uusdc"), lowestGasPrice(price("6uusdc"), policy, "uusdc"))
	policy.MinGasPriceNumerator, policy.MinGasPriceDenominator = 1, 3
	require.Equal(t, price("0.333333333333333334uusdc"), lowestGasPrice(nil, policy, "uusdc"), "never less than a block asks for")
}
