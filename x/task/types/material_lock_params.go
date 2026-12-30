package types

import (
	"fmt"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/wire/auditmaterial"
)

// Rule for locking and concluding audit material, VerificationParamsV1 199, 200,
// 214 and 215.
const (
	// MaterialLockRuleBuilder is the rule of every body recorded before the
	// fields existed: a Task Builder's receipt locks the material.
	MaterialLockRuleBuilder = uint32(0)
	// MaterialLockRuleWorker locks only a bundle the Worker committed to, lets
	// Verifiers fetch it from the Worker, and concludes an audit whose material
	// was not verified with MATERIAL_UNAVAILABLE.
	MaterialLockRuleWorker = uint32(1)

	// Recommended values, set by genesis or governance
	// (WithRecommendedMaterialLock). No Default* value changes.
	RecommendedMaterialLockRule            = MaterialLockRuleWorker
	RecommendedMaterialNoProgressBlocks    = uint64(600)
	RecommendedEscalationExtensionsMax     = uint32(3)
	RecommendedMaterialFaultMinReferences  = uint32(2)
	RecommendedMaterialLockLifecycleBlocks = uint64(200_000)

	escalationExtensionsMaximum       = uint32(20)
	materialFaultMinReferencesMinimum = uint32(2)

	// V1MaterialCheckVersion is the version of the bundle checks frozen on a
	// panel under MaterialLockRuleWorker.
	V1MaterialCheckVersion = uint32(1)
)

// WithRecommendedMaterialLock switches the parameters to MaterialLockRuleWorker
// at the recommended values, with the late-unsubmitted, forced audit and recheck
// rules it requires. It is not part of WithV1Recommended.
func (p TaskParamsV1) WithRecommendedMaterialLock() TaskParamsV1 {
	p = p.WithRecommendedLateUnsubmitted()
	v := &p.Verification
	v.MaterialLockRule = RecommendedMaterialLockRule
	v.MaterialNoProgressBlocks = RecommendedMaterialNoProgressBlocks
	v.EscalationExtensionsMax = RecommendedEscalationExtensionsMax
	v.MaterialFaultMinReferences = RecommendedMaterialFaultMinReferences
	// The commit window may run once more under this rule (V1AuditLifecycleFloor).
	v.MaxAuditLifecycleBlocks = max(v.MaxAuditLifecycleBlocks, RecommendedMaterialLockLifecycleBlocks)
	return p.WithRecommendedRecheck()
}

// MaterialLockedByWorker reports whether MaterialLockRuleWorker applies.
func (v VerificationParamsV1) MaterialLockedByWorker() bool {
	return v.MaterialLockRule == MaterialLockRuleWorker
}

func (v VerificationParamsV1) materialLockFieldsUnset() bool {
	return v.MaterialLockRule == 0 && v.MaterialNoProgressBlocks == 0 && v.EscalationExtensionsMax == 0 &&
		v.MaterialFaultMinReferences == 0
}

// validateMaterialLock checks fields 199, 200, 214 and 215, whether or not the
// V1 protocol is switched on.
func (v VerificationParamsV1) validateMaterialLock() error {
	switch v.MaterialLockRule {
	case MaterialLockRuleBuilder:
		if !v.materialLockFieldsUnset() {
			return fmt.Errorf("verification.material_lock_rule %d requires fields 200, 214 and 215 to be unset", MaterialLockRuleBuilder)
		}
		return nil
	case MaterialLockRuleWorker:
	default:
		return fmt.Errorf("verification.material_lock_rule must be %d or %d", MaterialLockRuleBuilder, MaterialLockRuleWorker)
	}
	if !v.LateUnsubmittedOff() || v.LateSubmissionSlashBps != 0 {
		return fmt.Errorf("verification.material_lock_rule %d requires late_unsubmitted_rule %d with every late_unsubmitted and late_submission consequence zero",
			MaterialLockRuleWorker, LateUnsubmittedRuleParams)
	}
	if v.MaterialNoProgressBlocks == 0 || v.MaterialNoProgressBlocks > v1YearBlocks {
		return fmt.Errorf("verification.material_no_progress_blocks must be in [1, %d]", v1YearBlocks)
	}
	if v.EscalationExtensionsMax > escalationExtensionsMaximum {
		return fmt.Errorf("verification.escalation_extensions_max must be in [0, %d]", escalationExtensionsMaximum)
	}
	if v.MaterialFaultMinReferences < materialFaultMinReferencesMinimum || v.MaterialFaultMinReferences > uint32(V1MaxReferenceVerifiers) {
		return fmt.Errorf("verification.material_fault_min_references must be in [%d, %d]", materialFaultMinReferencesMinimum, V1MaxReferenceVerifiers)
	}
	return nil
}

// materialLockCanonicalFields frames fields 199, 200, 214 and 215 after field
// 198, and nothing while they are unset. The leading field number keeps the
// group apart from any later optional group.
func materialLockCanonicalFields(v VerificationParamsV1) []shared.CanonicalFieldV1 {
	if v.materialLockFieldsUnset() {
		return nil
	}
	return shared.RawCanonicalFieldsV1(
		shared.Uint32BE(199),
		shared.Uint32BE(v.MaterialLockRule),
		shared.Uint64BE(v.MaterialNoProgressBlocks),
		shared.Uint32BE(v.EscalationExtensionsMax),
		shared.Uint32BE(v.MaterialFaultMinReferences),
	)
}

// WorkerMaterialCommitmentDigest is what the Worker's service key signs to
// commit to a bundle (task.v1.WorkerMaterialCommitmentV1).
func WorkerMaterialCommitmentDigest(chainID string, taskID []byte, worker string, bundleHash []byte, sizeBytes uint64, keyFingerprint []byte, nonce uint64) ([32]byte, error) {
	c := auditmaterial.Commitment{
		SchemaVersion: auditmaterial.CommitmentSchemaVersion, ChainID: chainID, WorkerOperatorAddress: worker,
		MaterialSizeBytes: sizeBytes, ServiceAuthorizationNonce: nonce,
	}
	for _, field := range []struct {
		name string
		out  *[32]byte
		in   []byte
	}{{"task_id", &c.TaskID, taskID}, {"material_bundle_hash", &c.MaterialBundleHash, bundleHash}, {"audit_key_fingerprint", &c.AuditKeyFingerprint, keyFingerprint}} {
		raw, err := canonicalHash32(field.name, field.in)
		if err != nil {
			return [32]byte{}, err
		}
		copy(field.out[:], raw)
	}
	return auditmaterial.CommitmentSigningDigest(c)
}
