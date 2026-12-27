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
	require.Equal(t, price("0.1uother"), lowestGasPrice(price("0.1uother"), hubtypes.TxPolicyParamsV1{}, "uto1"))
	policy := hubtypes.RecommendedTxPolicyParams()
	require.Equal(t, price("5.25uto1"), lowestGasPrice(price("0.1uother,1uto1"), policy, "uto1"))
	require.Equal(t, price("6uto1"), lowestGasPrice(price("6uto1"), policy, "uto1"))
	policy.MinGasPriceNumerator, policy.MinGasPriceDenominator = 1, 3
	require.Equal(t, price("0.333333333333333334uto1"), lowestGasPrice(nil, policy, "uto1"), "never less than a block asks for")
}
