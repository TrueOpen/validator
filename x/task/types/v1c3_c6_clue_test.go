package types

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// The C6 digest clue (BillingCheckVerdictV1 = 3, N-11) in the C3 panel
// judge: a valid reveal, judged and counted on its metrics; a member that revealed a
// clue is never a wrong voter on its billing check.
func TestV1PanelDigestClue(t *testing.T) {
	c := c3LogprobConfig()
	clue := BillingCheckVerdictV1_BILLING_CHECK_VERDICT_V1_DIGEST_CLUE_REFER_ARB
	require.NoError(t, c.ValidateV1SampleShape(c3Sample(1_000, clue)))
	verdict, err := c.JudgeV1Sample(c3Sample(1_000, clue))
	require.NoError(t, err)
	require.Equal(t, vPass, verdict, "a clue is judged on its metrics, never a hard reject")
	for _, samples := range [][]V1Sample{
		{c3Sample(1_000, clue), c3Sample(2_000, clue), c3Sample(3_000, clue)},
		{c3Sample(1_000, c3Passed), c3Sample(2_000, c3Passed), c3Sample(3_000, clue)},
	} {
		out := c.AggregateV1Panel(samples, verdictsOf(t, c, samples), false)
		require.True(t, out.Conclude)
		require.Equal(t, vPass, out.Verdict)
	}
	reference := c3Sample(1_000, c3Passed)
	require.False(t, c.V1ReferenceWrongVote(c3Sample(2_000, clue), reference), "a clue is not a wrong billing vote")
	require.True(t, c.V1ReferenceWrongVote(c3Sample(300_000, clue), reference), "a clue with deviating metrics still is")
	require.True(t, c.V1ReferenceWrongVote(c3Sample(2_000, c3Mismatch), reference))
}
