package types

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	shared "github.com/TrueOpen/node/x/shared/types"
)

func TestRecheckParams(t *testing.T) {
	base := DefaultTaskParams().WithV1Recommended(2)
	require.NoError(t, base.Validate())
	require.True(t, base.Verification.recheckFieldsUnset())
	on := base.WithRecommendedMaterialLock()
	require.NoError(t, on.Validate())
	require.True(t, on.Verification.RecheckOn())
	require.True(t, on.Verification.MustAuditOn())

	for name, change := range map[string]func(*TaskParamsV1){
		"no forced audits":    func(p *TaskParamsV1) { p.Verification.MustAuditOrders = 0 },
		"no recheck":          func(p *TaskParamsV1) { p.Verification.RecheckUnpaidOrders = 0 },
		"many orders":         func(p *TaskParamsV1) { p.Verification.RecheckUnpaidOrders = RecheckUnpaidOrdersMaximum + 1 },
		"maximum below start": func(p *TaskParamsV1) { p.Verification.MustAuditOrdersMax = p.Verification.MustAuditOrders - 1 },
		"no decay":            func(p *TaskParamsV1) { p.Verification.MustAuditDecayBlocks = 0 },
		"short age":           func(p *TaskParamsV1) { p.Verification.RecheckMaxOrderAgeBlocks-- },
		"short hold": func(p *TaskParamsV1) {
			p.Verification.RecheckHoldMaxBlocks = p.Verification.MaxAuditLifecycleBlocks - 1
		},
		"two references": func(p *TaskParamsV1) { p.Verification.RecheckUnseatedReferenceReports = 2 },
		"many references": func(p *TaskParamsV1) {
			p.Verification.RecheckUnseatedReferenceReports = V1MaxReferenceVerifiers + 1
		},
		"reference switch": func(p *TaskParamsV1) { p.Verification.RecheckCountReferenceReports = 2 },
		"immediate settlement": func(p *TaskParamsV1) {
			p.Fee.ImmediateSettlementEnabled = true
		},
		"all unset under rule 1": func(p *TaskParamsV1) {
			v := &p.Verification
			v.MustAuditOrders, v.MustAuditOrdersMax, v.RecheckUnpaidOrders, v.MustAuditNetworkMaxOpen = 0, 0, 0, 0
			v.RecheckMaxOrderAgeBlocks, v.RecheckHoldMaxBlocks, v.MustAuditDecayBlocks, v.RecheckUnseatedReferenceReports = 0, 0, 0, 0
		},
	} {
		p := on
		change(&p)
		require.Error(t, p.validateRecheck(), name)
		require.Error(t, p.Validate(), name)
	}

	// Without material_lock_rule 1 none of the fields may be set.
	p := base
	p.Verification.MustAuditOrders = 20
	require.Error(t, p.Validate())
}

// Unset fields leave the canonical framing as it was; each set field changes it.
func TestRecheckCanonicalFields(t *testing.T) {
	require.Nil(t, recheckCanonicalFields(VerificationParamsV1{}))
	on := DefaultTaskParams().WithV1Recommended(2).WithRecommendedMaterialLock().Verification
	seen := map[string]bool{}
	for _, change := range []func(*VerificationParamsV1){
		func(*VerificationParamsV1) {},
		func(v *VerificationParamsV1) { v.MustAuditOrders++ },
		func(v *VerificationParamsV1) { v.MustAuditOrdersMax++ },
		func(v *VerificationParamsV1) { v.RecheckUnpaidOrders++ },
		func(v *VerificationParamsV1) { v.MustAuditNetworkMaxOpen++ },
		func(v *VerificationParamsV1) { v.RecheckMaxOrderAgeBlocks++ },
		func(v *VerificationParamsV1) { v.RecheckHoldMaxBlocks++ },
		func(v *VerificationParamsV1) { v.RecheckCountReferenceReports++ },
		func(v *VerificationParamsV1) { v.MustAuditDecayBlocks++ },
		func(v *VerificationParamsV1) { v.RecheckUnseatedReferenceReports++ },
	} {
		v := on
		change(&v)
		key := ""
		for _, field := range recheckCanonicalFields(v) {
			key += fmt.Sprintf("%v|", field)
		}
		require.False(t, seen[key])
		seen[key] = true
	}
}

// The params hash commits to every field of the group, the last one included.
func TestRecheckFieldsChangeTheParamsHash(t *testing.T) {
	on := DefaultTaskParams().WithV1Recommended(2).WithRecommendedMaterialLock()
	base, err := TaskParamsHashV1("recheck", 1, on)
	require.NoError(t, err)
	for name, change := range map[string]func(*VerificationParamsV1){
		"must_audit_orders":                  func(v *VerificationParamsV1) { v.MustAuditOrders++ },
		"must_audit_orders_max":              func(v *VerificationParamsV1) { v.MustAuditOrdersMax++ },
		"recheck_unpaid_orders":              func(v *VerificationParamsV1) { v.RecheckUnpaidOrders++ },
		"must_audit_network_max_open":        func(v *VerificationParamsV1) { v.MustAuditNetworkMaxOpen++ },
		"recheck_max_order_age_blocks":       func(v *VerificationParamsV1) { v.RecheckMaxOrderAgeBlocks++ },
		"recheck_hold_max_blocks":            func(v *VerificationParamsV1) { v.RecheckHoldMaxBlocks++ },
		"recheck_count_reference_reports":    func(v *VerificationParamsV1) { v.RecheckCountReferenceReports = 1 - v.RecheckCountReferenceReports },
		"must_audit_decay_blocks":            func(v *VerificationParamsV1) { v.MustAuditDecayBlocks++ },
		"recheck_unseated_reference_reports": func(v *VerificationParamsV1) { v.RecheckUnseatedReferenceReports = 0 },
	} {
		p := on
		change(&p.Verification)
		hash, err := TaskParamsHashV1("recheck", 1, p)
		require.NoError(t, err, name)
		require.NotEqual(t, base, hash, name)
	}
}

// Whichever of the optional groups are set, no two choices give the same fields,
// not even with the same values in both: each group starts with its field number.
func TestOptionalVerificationGroupsStayApart(t *testing.T) {
	groups := []func(*VerificationParamsV1){
		func(v *VerificationParamsV1) { v.LateSubmissionSlashBps = 1 },
		func(v *VerificationParamsV1) { v.EscalationExtensionsMax = 1 },
		func(v *VerificationParamsV1) { v.ReceiptWorkerWindowBlocks = 1 },
		func(v *VerificationParamsV1) { v.ReceiptPendingBlocks = 1 },
		func(v *VerificationParamsV1) { v.RecheckUnseatedReferenceReports = 1 },
		func(v *VerificationParamsV1) { v.ObjectiveFaultLadderKinds = 1 },
		func(v *VerificationParamsV1) { v.TimeoutFaultRule = 1 },
		func(v *VerificationParamsV1) { v.MaxRefusedReceiptRecordsPerPeriod = 1 },
		func(v *VerificationParamsV1) { v.FaultPauseRules = []*FaultPauseRuleV1{{Kind: 1}} },
		func(v *VerificationParamsV1) { v.FreezeRule = 1 },
	}
	seen := map[string]int{}
	for choice := 0; choice < 1<<len(groups); choice++ {
		var v VerificationParamsV1
		for i, set := range groups {
			if choice&(1<<i) != 0 {
				set(&v)
			}
		}
		key := ""
		for _, fields := range [][]shared.CanonicalFieldV1{lateUnsubmittedCanonicalFields(v), materialLockCanonicalFields(v), receiptWindowCanonicalFields(v),
			penaltyCanonicalFields(v), receiptPendingCanonicalFields(v), recheckCanonicalFields(v), timeoutFaultCanonicalFields(v), refusedReceiptCanonicalFields(v),
			faultPauseCanonicalFields(v), freezeCanonicalFields(v)} {
			for _, field := range fields {
				key += fmt.Sprintf("%v|", field)
			}
		}
		other, taken := seen[key]
		require.False(t, taken, "choices %b and %b", other, choice)
		seen[key] = choice
	}
}
