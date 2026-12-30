package keeper

import (
	"testing"

	"github.com/TrueOpen/node/x/task/types"
)

// An order that its recheck rejects gives back the earnings and the fee, like one
// rejected by its first audit.
func TestRecheckedOrderThatIsRejectedReturnsEverything(t *testing.T) {
	for _, conclusion := range []types.AuditConclusionV1{
		types.AuditConclusionV1_AUDIT_CONCLUSION_V1_GRAY,
		types.AuditConclusionV1_AUDIT_CONCLUSION_V1_HARD_REJECT,
	} {
		t.Run(conclusion.String(), func(t *testing.T) {
			vfBothRules(t, func(t *testing.T, f *vfFixture) { f.requireRecheckEnd(t, conclusion, true, true) })
		})
	}
}
