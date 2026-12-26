package types

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/cosmos/gogoproto/jsonpb"
	"github.com/stretchr/testify/require"
)

// Hashes of the default parameters, WithV1Recommended(2) and the testnet genesis
// seed, computed on the tree before the fields existed.
const (
	lateUnsubmittedDefaultHash = "d757606571fd605a1b9520c5dbeb246ccf029ac79a9c822436cc5d469fb5762c"
	lateUnsubmittedGoldenHash  = "f78aa78023f62e697bdd59101680d4fd9940d5ca3c696ce4836c71738628b7d0"
	lateUnsubmittedTestnetHash = "fffc6abea5edb5c3bc45e95106eabff383cbd9eb762c87732c37220c4e7c7faa"
)

func lateUnsubmittedHash(t *testing.T, p TaskParamsV1) string {
	t.Helper()
	h, err := TaskParamsHashV1("late-unsubmitted", 1, p)
	require.NoError(t, err)
	return hex.EncodeToString(h)
}

// The fields leave every body recorded without them alone: no Default* or
// Recommended value of the V1 protocol moves, and its params hash is the one
// computed before the fields existed.
func TestLateUnsubmittedFieldsDoNotChangeARecordedBody(t *testing.T) {
	require.True(t, DefaultTaskParams().Verification.lateUnsubmittedFieldsUnset())
	p := DefaultTaskParams().WithV1Recommended(2)
	require.True(t, p.Verification.lateUnsubmittedFieldsUnset())
	require.Equal(t, uint32(5_000), p.Verification.LateUnsubmittedSlashTier1Bps)
	require.Equal(t, lateUnsubmittedGoldenHash, lateUnsubmittedHash(t, p))
	require.Equal(t, lateUnsubmittedDefaultHash, lateUnsubmittedHash(t, DefaultTaskParams()))

	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "config", "testnet_genesis_seed.json"))
	require.NoError(t, err)
	var seed struct {
		TaskParams json.RawMessage `json:"task_params"`
	}
	require.NoError(t, json.Unmarshal(raw, &seed))
	var testnet TaskParamsV1
	require.NoError(t, jsonpb.Unmarshal(bytes.NewReader(seed.TaskParams), &testnet))
	require.Equal(t, lateUnsubmittedTestnetHash, lateUnsubmittedHash(t, testnet))
}

func TestLateUnsubmittedFixedRule(t *testing.T) {
	v := DefaultTaskParams().WithV1Recommended(2).Verification
	require.Equal(t, LateUnsubmittedConsequence{SlashBps: 5_000, JailBlocks: 172_800}, v.LateUnsubmittedConsequenceOf(1))
	for _, count := range []uint32{2, 3, 64} {
		require.Equal(t, LateUnsubmittedConsequence{SlashBps: 10_000, Tombstone: true}, v.LateUnsubmittedConsequenceOf(count))
	}
}

// Rule 1 at the values rule 0 has fixed gives the same consequences.
func TestLateUnsubmittedParamsRuleReproducesTheFixedRule(t *testing.T) {
	p := DefaultTaskParams().WithV1Recommended(2)
	q := p
	v := &q.Verification
	v.LateUnsubmittedRule, v.LateUnsubmittedSlashTier2Bps, v.LateUnsubmittedTombstoneCount = LateUnsubmittedRuleParams, 10_000, 2
	v.LateUnsubmittedForfeitBatch, v.LateUnsubmittedJailBlocks = true, p.Verification.TransitionCheatJailTier1Blocks
	v.LateSubmissionSlashBps = p.Verification.AnchorTimeoutSlashBps
	require.NoError(t, q.Validate())
	require.NotEqual(t, lateUnsubmittedHash(t, p), lateUnsubmittedHash(t, q))
	for count := uint32(1); count <= V1LateLedgerEntriesMax; count++ {
		require.Equal(t, p.Verification.LateUnsubmittedConsequenceOf(count), q.Verification.LateUnsubmittedConsequenceOf(count))
	}
	oldBps, oldBooked := p.Verification.LateSubmissionSlash()
	newBps, newBooked := q.Verification.LateSubmissionSlash()
	require.Equal(t, uint32(500), oldBps)
	require.Equal(t, oldBps, newBps)
	require.True(t, oldBooked && newBooked)
	require.False(t, p.Verification.LateUnsubmittedOff() || q.Verification.LateUnsubmittedOff())
}

func TestLateUnsubmittedRecommendedCostsNothing(t *testing.T) {
	p := DefaultTaskParams().WithV1Recommended(2).WithRecommendedLateUnsubmitted()
	require.NoError(t, p.Validate())
	for _, count := range []uint32{1, 2, 64} {
		require.True(t, p.Verification.LateUnsubmittedConsequenceOf(count).None())
	}
	require.True(t, p.Verification.LateUnsubmittedOff())
	_, booked := p.Verification.LateSubmissionSlash()
	require.False(t, booked)
	// Nothing else moved.
	require.Equal(t, uint32(500), p.Verification.AnchorTimeoutSlashBps)
	require.Equal(t, RecommendedTransitionCheatJailTier1, p.Verification.TransitionCheatJailTier1Blocks)
	require.Equal(t, RecommendedTransitionCheatSlashTier3Bps, p.Verification.TransitionCheatSlashTier3Bps)
}

func TestLateUnsubmittedValidation(t *testing.T) {
	for name, tc := range map[string]struct {
		mutate func(*VerificationParamsV1)
		want   string
	}{
		"rule 0 tier 1 zero":          {func(v *VerificationParamsV1) { v.LateUnsubmittedSlashTier1Bps = 0 }, "late_unsubmitted_slash_tier1_bps"},
		"rule 0 with tier 2":          {func(v *VerificationParamsV1) { v.LateUnsubmittedSlashTier2Bps = 1 }, "to be unset"},
		"rule 0 with tombstone count": {func(v *VerificationParamsV1) { v.LateUnsubmittedTombstoneCount = 2 }, "to be unset"},
		"rule 0 with forfeit":         {func(v *VerificationParamsV1) { v.LateUnsubmittedForfeitBatch = true }, "to be unset"},
		"rule 0 with jail":            {func(v *VerificationParamsV1) { v.LateUnsubmittedJailBlocks = 100 }, "to be unset"},
		"rule 0 with late slash":      {func(v *VerificationParamsV1) { v.LateSubmissionSlashBps = 1 }, "to be unset"},
		"rule 1 late slash beyond the bond": {func(v *VerificationParamsV1) {
			v.LateUnsubmittedRule, v.LateUnsubmittedSlashTier2Bps, v.LateSubmissionSlashBps = 1, 5_000, 10_001
		}, "late_submission_slash_bps"},
		"unknown rule":                 {func(v *VerificationParamsV1) { v.LateUnsubmittedRule = 2 }, "late_unsubmitted_rule"},
		"rule 1 tier 2 below tier 1":   {func(v *VerificationParamsV1) { v.LateUnsubmittedRule = 1 }, "late_unsubmitted_slash_tier2_bps"},
		"rule 1 tier 2 above the bond": {func(v *VerificationParamsV1) { v.LateUnsubmittedRule, v.LateUnsubmittedSlashTier2Bps = 1, 10_001 }, "late_unsubmitted_slash_tier2_bps"},
		"rule 1 tombstone at 1": {func(v *VerificationParamsV1) {
			v.LateUnsubmittedRule, v.LateUnsubmittedSlashTier2Bps, v.LateUnsubmittedTombstoneCount = 1, 5_000, 1
		}, "late_unsubmitted_tombstone_count"},
		"rule 1 tombstone beyond the ledger": {func(v *VerificationParamsV1) {
			v.LateUnsubmittedRule, v.LateUnsubmittedSlashTier2Bps, v.LateUnsubmittedTombstoneCount = 1, 5_000, 65
		}, "late_unsubmitted_tombstone_count"},
		"rule 1 jail too short": {func(v *VerificationParamsV1) {
			v.LateUnsubmittedRule, v.LateUnsubmittedSlashTier2Bps, v.LateUnsubmittedJailBlocks = 1, 5_000, 99
		}, "late_unsubmitted_jail_blocks"},
	} {
		t.Run(name, func(t *testing.T) {
			p := DefaultTaskParams().WithV1Recommended(2)
			tc.mutate(&p.Verification)
			require.ErrorContains(t, p.Validate(), tc.want)
		})
	}
	legacy := DefaultTaskParams()
	legacy.Verification.LateUnsubmittedRule = 1
	require.ErrorContains(t, legacy.Validate(), "schema_version")
}

// Each field reaches the params hash on its own.
func TestLateUnsubmittedFieldsAreHashed(t *testing.T) {
	base := DefaultTaskParams().WithV1Recommended(2).WithRecommendedLateUnsubmitted()
	seen := map[string]bool{lateUnsubmittedHash(t, base): true}
	for _, mutate := range []func(*VerificationParamsV1){
		func(v *VerificationParamsV1) { v.LateUnsubmittedSlashTier2Bps = 1 },
		func(v *VerificationParamsV1) { v.LateUnsubmittedTombstoneCount = 2 },
		func(v *VerificationParamsV1) { v.LateUnsubmittedForfeitBatch = true },
		func(v *VerificationParamsV1) { v.LateUnsubmittedJailBlocks = 100 },
		func(v *VerificationParamsV1) { v.LateSubmissionSlashBps = 1 },
	} {
		p := base
		mutate(&p.Verification)
		h := lateUnsubmittedHash(t, p)
		require.False(t, seen[h])
		seen[h] = true
	}
}
