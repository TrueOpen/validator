package types

import (
	"testing"

	"github.com/stretchr/testify/require"

	shared "github.com/TrueOpen/node/x/shared/types"
)

func TestNativeTokenFlagFollowsTheBusinessDenom(t *testing.T) {
	params := DefaultHubParams()
	params.Phase0.NativeTokenEnabled = true
	require.ErrorContains(t, params.Validate(), "native_token_enabled")
	params.Phase0.BusinessDenom = shared.NativeDenom
	require.NoError(t, params.Validate())
	params.Phase0.NativeTokenEnabled = false
	require.ErrorContains(t, params.Validate(), "native_token_enabled")
}

func TestRegistrationFeesMayBeZeroButSpendLimitsMayNot(t *testing.T) {
	params := DefaultHubParams()
	params.Treasury.ModelProfileRegistrationFee = shared.NewAmount(0)
	params.Treasury.ProfileVersionUpdateFee = shared.NewAmount(0)
	require.NoError(t, params.Validate())
	params.Treasury.TreasurySpendLimitPerProposal = shared.NewAmount(0)
	require.ErrorContains(t, params.Validate(), "treasury_spend_limit_per_proposal")
}

func TestEconomicsParamsNeedALaterSchema(t *testing.T) {
	params := DefaultHubParams()
	params.Economics = &EconomicsParamsV1{}
	require.ErrorContains(t, params.Validate(), "economics")
}
