package types

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMaterialLockParams(t *testing.T) {
	base := DefaultTaskParams().WithV1Recommended(2)
	require.NoError(t, base.Validate())
	require.True(t, base.Verification.materialLockFieldsUnset())
	on := base.WithRecommendedMaterialLock()
	require.NoError(t, on.Validate())
	require.True(t, on.Verification.MaterialLockedByWorker())

	for name, change := range map[string]func(*VerificationParamsV1){
		"unknown rule":        func(v *VerificationParamsV1) { v.MaterialLockRule = 2 },
		"rule 0 with a value": func(v *VerificationParamsV1) { v.MaterialLockRule = 0 },
		"no wait":             func(v *VerificationParamsV1) { v.MaterialNoProgressBlocks = 0 },
		"one reference":       func(v *VerificationParamsV1) { v.MaterialFaultMinReferences = 1 },
		"many extensions":     func(v *VerificationParamsV1) { v.EscalationExtensionsMax = 21 },
		"late rule":           func(v *VerificationParamsV1) { v.LateUnsubmittedRule = LateUnsubmittedRuleFixed },
		"late slash":          func(v *VerificationParamsV1) { v.LateSubmissionSlashBps = 1 },
	} {
		p := on
		change(&p.Verification)
		require.Error(t, p.Validate(), name)
	}
}

// Unset fields leave the canonical framing as it was; each set field changes
// it.
func TestMaterialLockCanonicalFields(t *testing.T) {
	require.Nil(t, materialLockCanonicalFields(VerificationParamsV1{}))
	on := DefaultTaskParams().WithV1Recommended(2).WithRecommendedMaterialLock().Verification
	seen := map[string]bool{}
	for _, change := range []func(*VerificationParamsV1){
		func(*VerificationParamsV1) {},
		func(v *VerificationParamsV1) { v.MaterialLockRule++ },
		func(v *VerificationParamsV1) { v.MaterialNoProgressBlocks++ },
		func(v *VerificationParamsV1) { v.EscalationExtensionsMax++ },
		func(v *VerificationParamsV1) { v.MaterialFaultMinReferences++ },
	} {
		v := on
		change(&v)
		key := ""
		for _, field := range materialLockCanonicalFields(v) {
			key += fmt.Sprintf("%v|", field)
		}
		require.False(t, seen[key])
		seen[key] = true
	}
}
