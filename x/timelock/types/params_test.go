package types

import (
	"strings"
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"
)

func TestParamsValidate(t *testing.T) {
	require.NoError(t, DefaultParams().Validate())
	for name, mutate := range map[string]func(*TimelockParamsV1){
		"zero delay":    func(p *TimelockParamsV1) { p.DelaySeconds = 0 },
		"no gas":        func(p *TimelockParamsV1) { p.MaxOperationGas = 0 },
		"bad canceller": func(p *TimelockParamsV1) { p.CancellerAddress = "nobody" },
		"case canceller": func(p *TimelockParamsV1) {
			p.CancellerAddress = strings.ToUpper(sdk.AccAddress(make([]byte, 20)).String())
		},
	} {
		t.Run(name, func(t *testing.T) {
			params := DefaultParams()
			mutate(&params)
			require.Error(t, params.Validate())
		})
	}
	params := DefaultParams()
	params.CancellerAddress = sdk.AccAddress(make([]byte, 20)).String()
	require.NoError(t, params.Validate())
}
