package types

import (
	"testing"

	"github.com/stretchr/testify/require"

	shared "github.com/TrueOpen/node/x/shared/types"
)

func TestArrearsRowsOfAUserRefund(t *testing.T) {
	hash := func(b byte) []byte { out := make([]byte, 32); out[0] = b; return out }
	row := func() VerifierArrearsState {
		return VerifierArrearsState{Seq: 1, TaskId: hash(1), SessionId: hash(2), NetDue: shared.NewAmount(4), MaintDue: shared.NewAmount(0),
			Kind: ArrearsKindV1_ARREARS_KIND_V1_USER_REFUND, RefundTarget: &SessionRefundTargetV1{
				Kind: SessionRefundKindV1_SESSION_REFUND_KIND_V1_ACCOUNT, Destination: &SessionRefundTargetV1_AccountAddress{AccountAddress: "a"},
			}}
	}
	check := func(row VerifierArrearsState) error {
		return ValidateV1Genesis(GenesisState{VerifierArrears: []VerifierArrearsState{row}, AuditPoolLedger: &AuditPoolLedgerState{
			BalanceTotal: shared.NewAmount(0), ArrearsTotal: shared.NewAmount(4), NextSeq: 2, HeadSeq: 1,
		}})
	}
	require.NoError(t, check(row()))
	note := row()
	note.RefundTarget = &SessionRefundTargetV1{Kind: SessionRefundKindV1_SESSION_REFUND_KIND_V1_SHIELD_NOTE, Destination: &SessionRefundTargetV1_NoteCommitment{NoteCommitment: hash(3)}}
	require.NoError(t, check(note))
	for name, change := range map[string]func(*VerifierArrearsState){
		"no target":  func(r *VerifierArrearsState) { r.RefundTarget = nil },
		"no address": func(r *VerifierArrearsState) { r.RefundTarget.Destination = nil },
		"a note without a hash": func(r *VerifierArrearsState) {
			r.RefundTarget.Kind = SessionRefundKindV1_SESSION_REFUND_KIND_V1_SHIELD_NOTE
		},
		"a verifier":           func(r *VerifierArrearsState) { r.Verifier = "v" },
		"a beneficiary":        func(r *VerifierArrearsState) { r.Beneficiary = "v" },
		"maintenance":          func(r *VerifierArrearsState) { r.NetDue, r.MaintDue = shared.NewAmount(3), shared.NewAmount(1) },
		"a seat with a target": func(r *VerifierArrearsState) { r.Kind = 0 },
		"a kind nobody knows":  func(r *VerifierArrearsState) { r.Kind = 2 },
	} {
		t.Run(name, func(t *testing.T) {
			bad := row()
			change(&bad)
			require.Error(t, check(bad))
		})
	}
}

func TestVerifyFeeOfARecheckedOrderRow(t *testing.T) {
	const (
		paid     = VerificationFeeRefundStatusV1_VERIFICATION_FEE_REFUND_STATUS_V1_PAID
		owed     = VerificationFeeRefundStatusV1_VERIFICATION_FEE_REFUND_STATUS_V1_OWED
		released = RecheckOrderStatusV1_RECHECK_ORDER_STATUS_V1_RELEASED
	)
	amount := func(value uint64) *shared.Amount { out := shared.NewAmount(value); return &out }
	for name, tc := range map[string]struct {
		row RecheckOrderState
		ok  bool
	}{
		"not decided":              {RecheckOrderState{Status: released}, true},
		"paid":                     {RecheckOrderState{Status: released, VerificationFeeRefundStatus: paid, VerificationFeeRefund: amount(4)}, true},
		"paid late":                {RecheckOrderState{Status: released, VerificationFeeRefundStatus: paid, VerificationFeeRefund: amount(4), VerificationFeeArrearsSeq: 7}, true},
		"no fee":                   {RecheckOrderState{Status: released, VerificationFeeRefundStatus: paid, VerificationFeeRefund: amount(0)}, true},
		"owed":                     {RecheckOrderState{Status: released, VerificationFeeRefundStatus: owed, VerificationFeeRefund: amount(4), VerificationFeeArrearsSeq: 7}, true},
		"not decided with amount":  {RecheckOrderState{Status: released, VerificationFeeRefund: amount(4)}, false},
		"not decided with arrears": {RecheckOrderState{Status: released, VerificationFeeArrearsSeq: 7}, false},
		"paid without amount":      {RecheckOrderState{Status: released, VerificationFeeRefundStatus: paid}, false},
		"no fee with arrears":      {RecheckOrderState{Status: released, VerificationFeeRefundStatus: paid, VerificationFeeRefund: amount(0), VerificationFeeArrearsSeq: 7}, false},
		"owed without arrears":     {RecheckOrderState{Status: released, VerificationFeeRefundStatus: owed, VerificationFeeRefund: amount(4)}, false},
		"owed nothing":             {RecheckOrderState{Status: released, VerificationFeeRefundStatus: owed, VerificationFeeRefund: amount(0), VerificationFeeArrearsSeq: 7}, false},
		"before the audit ended":   {RecheckOrderState{Status: RecheckOrderStatusV1_RECHECK_ORDER_STATUS_V1_AUDITING, VerificationFeeRefundStatus: paid, VerificationFeeRefund: amount(4)}, false},
		"unknown":                  {RecheckOrderState{Status: released, VerificationFeeRefundStatus: 3, VerificationFeeRefund: amount(4)}, false},
	} {
		require.Equal(t, tc.ok, validateVerifyFeeOfOrder(tc.row) == nil, name)
	}
}
