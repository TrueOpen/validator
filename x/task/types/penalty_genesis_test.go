package types

import (
	"bytes"
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	shared "github.com/TrueOpen/node/x/shared/types"
)

func TestPenaltyWaitGenesisIsChecked(t *testing.T) {
	amount, bad := shared.NewAmount(5), shared.Amount{AtomicUnits: "x"}
	holder := sdk.AccAddress(bytes.Repeat([]byte{7}, 20)).String()
	for want, row := range map[string]penaltyWait{
		"":                               {fixed: &amount, since: 9, heldBy: holder, manualHold: true, used: true, extended: true},
		"lock_reduced needs":             {since: 9, reduced: true},
		"exclude each other":             {fixed: &amount, since: 9, reduced: true, released: true},
		"has no waiting_since_height":    {fixed: &amount, reduced: true},
		"wait that has no":               {fixed: &amount, released: true},
		"fixed_amount":                   {fixed: &bad},
		"held_by_address":                {since: 9, heldBy: "x", manualHold: true, used: true},
		"held_by_address without a hold": {since: 9, heldBy: holder, used: true},
	} {
		worker := V1ConsequenceGenesisState{
			Seq: V1ConsequenceSeqState{NextIncidentSeq: 1, NextEscalationSeq: 1, NextPendingCheatSeq: 2, NextProbeRootSeq: 1, NextReviewSeq: 1},
			PendingCheatEffects: []PendingCheatEffectState{{
				EffectId: 1, ExecuteAtHeight: 3, SlashBps: 1, ModelId: make([]byte, Hash32Len), EffectKind: PendingCheatEffectKindV1_PENDING_CHEAT_EFFECT_KIND_V1_CHEAT,
				FixedAmount: row.fixed, WaitingSinceHeight: row.since, HeldByAddress: row.heldBy, ManualHold: row.manualHold, HoldUsed: row.used,
				Extended: row.extended, LockReduced: row.reduced, LockReleased: row.released,
			}},
		}
		if err := ValidateV1C2Genesis(worker); want == "" {
			require.NoError(t, err)
		} else {
			require.ErrorContains(t, err, want)
		}
		verifier := V1PanelGenesisState{
			Seq: V1PanelSeqState{NextPenaltyId: 2},
			PendingPenalties: []V1VerifierPendingPenaltyState{{
				PenaltyId: 1, Verifier: holder, ExecuteAtHeight: 3, SlashBps: 1,
				FixedAmount: row.fixed, WaitingSinceHeight: row.since, HeldByAddress: row.heldBy, ManualHold: row.manualHold, HoldUsed: row.used,
				Extended: row.extended, LockReduced: row.reduced, LockReleased: row.released,
			}},
		}
		if err := ValidateV1C3Genesis(verifier); want == "" {
			require.NoError(t, err)
		} else {
			require.ErrorContains(t, err, want)
		}
	}
}
