package types

import (
	"bytes"
	"encoding/hex"
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/bech32"
	"github.com/stretchr/testify/require"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

func c3LogprobConfig() V1JudgeConfig {
	return V1JudgeConfig{
		Mode: V1JudgeLogprob,
		Spec: shared.MetricSpec{NumericScale: shared.NumericScale_NUMERIC_SCALE_FP_1E6, CompareLogprobDiff: true},
		Thresholds: shared.VerificationThresholds{
			PassMeanAbsLogprobDiffMax: 10_000, PassAbsLogprobDiffP95Max: 900_000, PassAbsLogprobDiffP99Max: 900_000,
			RejectMeanAbsLogprobDiffMin: 100_000, RejectAbsLogprobDiffP95Min: 1_000_000, RejectAbsLogprobDiffP99Min: 1_000_000,
		},
		Deviation: hubtypes.VerifierDeviationConfigV1{TolMeanLogprobDiffFp_1E6: 20_000},
	}
}

func c3Sample(mean uint32, billing BillingCheckVerdictV1) V1Sample {
	return V1Sample{MetricSummary: MetricSummaryV1{FiniteCount: 10, MeanAbsLogprobDiffFp_1E6: mean}, BillingCheckVerdict: billing}
}

const (
	c3Passed     = BillingCheckVerdictV1_BILLING_CHECK_VERDICT_V1_PASSED
	c3Mismatch   = BillingCheckVerdictV1_BILLING_CHECK_VERDICT_V1_MISMATCH
	vPass        = V1SampleVerdictV1_V1_SAMPLE_VERDICT_V1_PASS
	vGray        = V1SampleVerdictV1_V1_SAMPLE_VERDICT_V1_GRAY
	vUnspecified = V1SampleVerdictV1_V1_SAMPLE_VERDICT_V1_UNSPECIFIED
	vReject      = V1SampleVerdictV1_V1_SAMPLE_VERDICT_V1_HARD_REJECT
)

func TestJudgeV1SampleLogprobAndBilling(t *testing.T) {
	c := c3LogprobConfig()
	for _, tc := range []struct {
		mean    uint32
		billing BillingCheckVerdictV1
		want    V1SampleVerdictV1
	}{
		{5_000, c3Passed, vPass},
		{50_000, c3Passed, vGray},
		{200_000, c3Passed, vReject},
		{5_000, c3Mismatch, vReject},
	} {
		got, err := c.JudgeV1Sample(c3Sample(tc.mean, tc.billing))
		require.NoError(t, err)
		require.Equal(t, tc.want, got, "mean %d billing %v", tc.mean, tc.billing)
	}
	_, err := c.JudgeV1Sample(c3Sample(5_000, BillingCheckVerdictV1_BILLING_CHECK_VERDICT_V1_UNSPECIFIED))
	require.Error(t, err, "an explicit billing check is required")
	bad := c3Sample(5_000, c3Passed)
	bad.PrimaryMetrics = []uint32{1}
	_, err = c.JudgeV1Sample(bad)
	require.Error(t, err)
}

func TestJudgeV1SampleStepSlots(t *testing.T) {
	c := V1JudgeConfig{Mode: V1JudgeStep, Slots: []hubtypes.StepSlotThresholdV1{
		{SlotIndex: 0, PassMaxFp_1E6: 100, HardRejectMinFp_1E6: 1_000},
		{SlotIndex: 1, PassMaxFp_1E6: 200, HardRejectMinFp_1E6: 2_000},
	}}
	step := func(a, b uint32, breach bool) V1Sample {
		return V1Sample{PrimaryMetrics: []uint32{a, b}, IsolatedPositionBreach: breach, BillingCheckVerdict: c3Passed}
	}
	for _, tc := range []struct {
		s    V1Sample
		want V1SampleVerdictV1
	}{
		{step(50, 150, false), vPass},
		{step(50, 150, true), vGray},
		{step(101, 150, false), vGray},
		{step(50, 2_000, false), vReject},
	} {
		got, err := c.JudgeV1Sample(tc.s)
		require.NoError(t, err)
		require.Equal(t, tc.want, got)
	}
	_, err := c.JudgeV1Sample(V1Sample{PrimaryMetrics: []uint32{1}, BillingCheckVerdict: c3Passed})
	require.Error(t, err, "one value per slot")
	_, err = c.JudgeV1Sample(V1Sample{PrimaryMetrics: []uint32{1, 1}, MetricSummary: MetricSummaryV1{FiniteCount: 1}, BillingCheckVerdict: c3Passed})
	require.Error(t, err, "a step reveal carries no metric summary")
}

func verdictsOf(t *testing.T, c V1JudgeConfig, samples []V1Sample) []V1SampleVerdictV1 {
	out := make([]V1SampleVerdictV1, len(samples))
	for i, s := range samples {
		v, err := c.JudgeV1Sample(s)
		require.NoError(t, err)
		out[i] = v
	}
	return out
}

// Two votes for a conclusion conclude the task, however far their measured values are
// apart; GRAY and HARD_REJECT are both a vote against it.
func TestAggregateV1PanelRules(t *testing.T) {
	c := c3LogprobConfig()
	pass, gray, hard := c3Sample(1_000, c3Passed), c3Sample(25_000, c3Passed), c3Sample(200_000, c3Passed)
	invalid := V1Sample{MaterialInvalid: true}
	clue := c3Sample(1_000, BillingCheckVerdictV1_BILLING_CHECK_VERDICT_V1_DIGEST_CLUE_REFER_ARB)
	verdicts := func(samples []V1Sample) []V1SampleVerdictV1 {
		out := make([]V1SampleVerdictV1, len(samples))
		for i, s := range samples {
			if s.MaterialInvalid {
				out[i] = vReject
				continue
			}
			out[i] = verdictsOf(t, c, []V1Sample{s})[0]
		}
		return out
	}
	require.Equal(t, []V1SampleVerdictV1{vPass, vGray, vReject, vReject, vPass}, verdicts([]V1Sample{pass, gray, hard, invalid, clue}))
	for name, tc := range map[string]struct {
		samples []V1Sample
		verdict V1SampleVerdictV1 // unspecified: no majority
		short   int
	}{
		"3 pass":                      {[]V1Sample{pass, pass, pass}, vPass, 0},
		"2 pass, 1 gray":              {[]V1Sample{pass, gray, pass}, vPass, 0},
		"2 pass, 1 hard":              {[]V1Sample{hard, pass, pass}, vPass, 0},
		"2 pass alone":                {[]V1Sample{pass, pass}, vPass, 0},
		"2 hard, 1 pass":              {[]V1Sample{hard, pass, hard}, vReject, 0},
		"2 hard, 1 gray":              {[]V1Sample{hard, gray, hard}, vReject, 0},
		"1 hard, 1 gray, 1 pass":      {[]V1Sample{hard, gray, pass}, vGray, 0},
		"1 hard, 1 gray":              {[]V1Sample{hard, gray}, vGray, 0},
		"2 gray, 1 hard":              {[]V1Sample{gray, gray, hard}, vGray, 0},
		"2 gray, 1 pass":              {[]V1Sample{gray, gray, pass}, vGray, 0},
		"2 invalid":                   {[]V1Sample{invalid, invalid}, vReject, 0},
		"1 invalid, 1 hard, 1 pass":   {[]V1Sample{invalid, hard, pass}, vReject, 0},
		"1 invalid, 1 gray":           {[]V1Sample{invalid, gray}, vGray, 0},
		"1 invalid, 2 pass":           {[]V1Sample{invalid, pass, pass}, vPass, 0},
		"2 pass, 1 digest clue":       {[]V1Sample{pass, pass, clue}, vPass, 0},
		"3 digest clues that measure": {[]V1Sample{clue, clue, clue}, vPass, 0},
		"1 pass, 1 gray":              {[]V1Sample{pass, gray}, vUnspecified, 1},
		"1 pass, 1 hard":              {[]V1Sample{pass, hard}, vUnspecified, 1},
		"1 pass, 1 invalid":           {[]V1Sample{pass, invalid}, vUnspecified, 1},
		"1 pass":                      {[]V1Sample{pass}, vUnspecified, 1},
		"1 hard":                      {[]V1Sample{hard}, vUnspecified, 1},
		"no votes":                    {nil, vUnspecified, 2},
	} {
		out := c.AggregateV1Panel(tc.samples, verdicts(tc.samples), false)
		require.Equal(t, tc.verdict != vUnspecified, out.Conclude, name)
		require.Equal(t, tc.verdict, out.Verdict, name)
		require.Equal(t, tc.short, out.Short, name)
	}
	// On an order paid by the measured quantity the passing votes have to agree on one.
	c.Deviation.TolVerifiedBillingUnits = 2
	units := func(s V1Sample, units uint64) V1Sample { s.VerifiedBillingUnits = units; return s }
	for name, tc := range map[string]struct {
		samples []V1Sample
		verdict V1SampleVerdictV1
		units   uint64
	}{
		"one reads 0":                   {[]V1Sample{units(pass, 10), units(pass, 12), units(pass, 0)}, vPass, 10},
		"all agree":                     {[]V1Sample{units(pass, 10), units(pass, 12), units(pass, 11)}, vPass, 10},
		"two agree, one votes against":  {[]V1Sample{units(pass, 12), units(gray, 3), units(pass, 10)}, vPass, 10},
		"two apart, one against":        {[]V1Sample{units(pass, 10), units(pass, 0), hard}, vUnspecified, 0},
		"two apart":                     {[]V1Sample{units(pass, 10), units(pass, 0)}, vUnspecified, 0},
		"three apart":                   {[]V1Sample{units(pass, 10), units(pass, 0), units(pass, 20)}, vUnspecified, 0},
		"two groups in a chain":         {[]V1Sample{units(pass, 10), units(pass, 12), units(pass, 14)}, vUnspecified, 0},
		"a fourth vote agrees with one": {[]V1Sample{units(pass, 10), units(pass, 0), hard, units(pass, 9)}, vPass, 9},
		"a fourth vote makes it even":   {[]V1Sample{units(pass, 10), units(pass, 0), hard, hard}, vUnspecified, 0},
		"a fifth vote decides against":  {[]V1Sample{units(pass, 10), units(pass, 0), hard, hard, gray}, vReject, 0},
		"a fifth vote decides for it":   {[]V1Sample{units(pass, 10), units(pass, 0), hard, hard, units(pass, 10)}, vPass, 10},
		"two groups of two":             {[]V1Sample{units(pass, 0), units(pass, 1), units(pass, 10), units(pass, 11)}, vUnspecified, 0},
		"the larger group":              {[]V1Sample{units(pass, 0), units(pass, 1), units(pass, 10), units(pass, 11), units(pass, 12)}, vPass, 10},
		"both sides agree on zero":      {[]V1Sample{units(pass, 0), units(pass, 0)}, vPass, 0},
		"a quantity of votes against":   {[]V1Sample{units(hard, 12), units(hard, 12)}, vReject, 0},
	} {
		out := c.AggregateV1Panel(tc.samples, verdicts(tc.samples), true)
		require.Equal(t, tc.verdict, out.Verdict, name)
		require.Equal(t, tc.verdict != vUnspecified, out.Conclude, name)
		require.Equal(t, tc.units, out.Units, name)
		if !out.Conclude {
			require.Equal(t, 1, out.Short, name)
		}
	}
	// An order paid by its receipt does not need the quantity.
	apart := []V1Sample{units(pass, 10), units(pass, 0)}
	require.True(t, c.AggregateV1Panel(apart, verdicts(apart), false).Conclude)
	// Whether the measured values are apart still decides how an unrevealed commit
	// is charged (R3-01 (b)); a vote on the material measured none.
	disagree := func(samples ...V1Sample) bool { return c.AggregateV1Panel(samples, verdicts(samples), false).Disagree }
	require.False(t, disagree(pass, c3Sample(2_000, c3Passed)))
	require.True(t, disagree(pass, c3Sample(300_000, c3Passed)))
	require.True(t, disagree(pass, c3Sample(1_000, c3Mismatch)))
	require.False(t, disagree(pass))
	require.False(t, disagree(pass, invalid))
}

func TestV1ReferenceWrongVote(t *testing.T) {
	c := c3LogprobConfig()
	ref := c3Sample(1_000, c3Passed)
	require.False(t, c.V1ReferenceWrongVote(c3Sample(20_000, c3Passed), ref))
	require.True(t, c.V1ReferenceWrongVote(c3Sample(30_000, c3Passed), ref))
	require.True(t, c.V1ReferenceWrongVote(c3Sample(1_000, c3Mismatch), ref))
}

// TestV1PanelValueRootFieldOrder pins the registered field order of
// TRUEOPEN_V1_PANEL_RESULT_V1.
func TestV1PanelValueRootFieldOrder(t *testing.T) {
	operator := c3TestOperator()
	in := V1PanelResultInput{ChainID: "c", TaskID: make([]byte, 32), VerifyRound: 1, VerifierOperatorAddress: operator,
		MetricSummary: MetricSummaryV1{FiniteCount: 3}, PrimaryMetrics: []uint32{7, 8}, IsolatedPositionBreach: true,
		BillingCheckVerdict: c3Mismatch, VerifiedBillingUnits: 9}
	got, err := V1PanelValueRoot(in)
	require.NoError(t, err)
	raw, err := CanonicalOperatorAddressBytes("op", operator)
	require.NoError(t, err)
	summary, err := MetricSummaryHash(in.MetricSummary)
	require.NoError(t, err)
	primary := append(append(shared.Uint32BE(2), shared.Uint32BE(7)...), shared.Uint32BE(8)...)
	want := shared.CanonicalHashBytes(shared.DomainV1PanelResultV1, []byte("c"), make([]byte, 32), shared.Uint32BE(1), raw, summary[:],
		primary, shared.Uint32BE(1), shared.Uint32BE(uint32(c3Mismatch)), shared.Uint64BE(9))
	require.Equal(t, want, got[:])
	in.VerifiedBillingUnits = 10
	other, err := V1PanelValueRoot(in)
	require.NoError(t, err)
	require.NotEqual(t, got, other, "the measured units are bound")
}

func TestResultReceiptSigningDigestFramesBillingOnlyAtSchemaFour(t *testing.T) {
	operator := c3TestOperator()
	h := make([]byte, 32)
	h[0] = 1
	receipt := ResultReceiptV3{SchemaVersion: ResultReceiptSchemaVersionV3, ChainId: "c", TaskId: h, VerifyRound: 1,
		VerifierOperatorAddress: operator, GenerationParamsDigest: h, MetricRoot: h, AggregateProofHash: h,
		VerifierEvidenceBundleHash: h, Salt: h, VerifierValueRoot: h, VerifierEvidenceKeyCommitment: make([]byte, 32)}
	base, err := ResultReceiptSigningDigest(receipt)
	require.NoError(t, err)
	receipt.BillingCheckVerdict, receipt.VerifiedBillingUnits = c3Passed, 5
	same, err := ResultReceiptSigningDigest(receipt)
	require.NoError(t, err)
	require.Equal(t, base, same, "schema 3 frames neither field: its digest is unchanged")
	receipt.SchemaVersion = ResultReceiptSchemaVersionV1Panel
	four, err := ResultReceiptSigningDigest(receipt)
	require.NoError(t, err)
	receipt.VerifiedBillingUnits = 6
	fourOther, err := ResultReceiptSigningDigest(receipt)
	require.NoError(t, err)
	require.NotEqual(t, four, fourOther, "schema 4 signs the measured units")
}

func c3TestOperator() string {
	raw := make([]byte, 20)
	for i := range raw {
		raw[i] = 0x5a
	}
	return sdk.AccAddress(raw).String()
}

// TestV1PanelValueRootMatchesWireVectors executes the producer on the inputs of
// Wire's testdata/v1/task/v1_panel_result_v1.json.
func TestV1PanelValueRootMatchesWireVectors(t *testing.T) {
	verifier, err := bech32.ConvertAndEncode("cosmos", bytes.Repeat([]byte{0x22}, 20))
	require.NoError(t, err)
	summary := bytes.Repeat([]byte{0x33}, 32)
	cases := []struct {
		primary []uint32
		breach  bool
		billing BillingCheckVerdictV1
		units   uint64
		want    string
	}{
		{nil, false, c3Passed, 10, "92842d3902fe726636cb5d33a8f351492a2df46edb6bb15d2390a700a661b68b"},
		{[]uint32{120, 4500}, true, c3Mismatch, 7, "ec1e41a126b9070c09d9f7bf209b9dd150e96a1b7aa2dc3d5473e20cb2ff3b1e"},
	}
	for _, c := range cases {
		got, err := V1PanelValueRootFromSummaryHash(V1PanelResultInput{ChainID: "trueopen-test-1", TaskID: bytes.Repeat([]byte{0x11}, 32),
			VerifyRound: 1, VerifierOperatorAddress: verifier, PrimaryMetrics: c.primary, IsolatedPositionBreach: c.breach,
			BillingCheckVerdict: c.billing, VerifiedBillingUnits: c.units}, summary)
		require.NoError(t, err)
		require.Equal(t, c.want, hex.EncodeToString(got[:]))
	}
}
