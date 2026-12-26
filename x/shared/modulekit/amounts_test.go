package modulekit

import (
	"testing"

	"github.com/stretchr/testify/require"

	shared "github.com/TrueOpen/node/x/shared/types"
)

func TestValidateAmountsLooksAtEveryDepth(t *testing.T) {
	type inner struct{ Fee shared.Amount }
	type outer struct {
		Optional *shared.Amount
		Rows     []inner
	}
	good := outer{Rows: []inner{{Fee: shared.NewAmount(0)}}}
	require.NoError(t, ValidateAmounts(good))
	good.Rows = append(good.Rows, inner{})
	require.ErrorContains(t, ValidateAmounts(good), "Rows[1].Fee")
	require.ErrorContains(t, ValidateAmounts(outer{Optional: &shared.Amount{AtomicUnits: "01"}}), "Optional")
}
