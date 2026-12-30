package cmd

// V1 chain integration test, fourth part: package B (a seat's
// material-unavailable report and the holder's ruling on it, evidence
// reports as votes, the corrupt-material freeze, per-declarer
// manual outages) and C6 (billing anomaly classes, the digest clue, the rule
// uncovered timeout, session withdrawal) on the same chain and message entry
// as TestV1ChainIntegration.

import (
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	shared "github.com/TrueOpen/node/x/shared/types"
	tasktypes "github.com/TrueOpen/node/x/task/types"
)

// voteSeats has every current seat commit its vote, then reveal it.
func (c *v1Chain) voteSeats(task *v1Task, votes map[string]v1Vote) {
	c.t.Helper()
	seats := c.panel(task).SeatOccupants
	for _, seat := range seats {
		require.NoErrorf(c.t, c.commitVote(task, c.operatorByAddress(seat), votes[seat]), "commit of %s", seat)
	}
	c.run(1)
	for _, seat := range seats {
		if c.concluded(task) {
			break
		}
		require.NoErrorf(c.t, c.revealVote(task, c.operatorByAddress(seat), votes[seat]), "reveal of %s", seat)
	}
}

func (c *v1Chain) independentSeat(task *v1Task) string {
	c.t.Helper()
	panel := c.panel(task)
	for i, seat := range panel.SeatOccupants {
		if !panel.SeatIsReference[i] {
			return seat
		}
	}
	c.t.Fatalf("the panel has no independent seat")
	return ""
}

func (c *v1Chain) outageClock() tasktypes.OutagePauseClockState {
	c.t.Helper()
	clock, err := c.app.TaskKeeper.V1.OutageClock.Get(c.ctx())
	require.NoError(c.t, err)
	return clock
}

func (c *v1Chain) outageDeclarers() map[string]bool {
	c.t.Helper()
	out := map[string]bool{}
	require.NoError(c.t, c.app.TaskKeeper.V1PB.OutageDecl.Walk(c.ctx(), nil, func(key tasktypes.AddrKey, _ tasktypes.V1ManualOutageDeclarationState) (bool, error) {
		out[sdk.AccAddress(key).String()] = true
		return false, nil
	}))
	return out
}

func TestV1ChainReportsOutagesAndBilling(t *testing.T) {
	c := bootV1Chain(t)
	c.run(1)
	c.register()
	epochLength := c.app.HubKeeper.GetHubParams(c.ctx()).EpochLengthBlocks
	c.runUntil(int(2*epochLength), "the first epoch with a candidate pool", func() bool {
		pool, err := c.app.HubKeeper.CurrentCandidatePool.Get(c.ctx())
		return err == nil && pool.Epoch >= 1 && uint64(c.height+1) > pool.Epoch*epochLength
	})
	session := c.openSessionFor(c.users[0])
	c.run(1)
	conserved := func() { c.t.Helper(); c.requireConserved(session) }
	builderUnavailable := tasktypes.DataUnavailableReasonV1_DATA_UNAVAILABLE_REASON_V1_BUILDER_UNAVAILABLE
	evidenceInvalid := tasktypes.DataUnavailableReasonV1_DATA_UNAVAILABLE_REASON_V1_WORKER_EVIDENCE_INVALID

	// ---- PB-1. a false report: the holder finds the object valid, the reporter is booked a miss and replaced ----
	falseReport := c.sampledWithPanel(session, c.workers[0], false)
	c.attest(falseReport)
	reporter := c.independentSeat(falseReport)
	require.Error(t, c.reportUnavailable(falseReport, c.workers[1].address, builderUnavailable), "only a seat of the panel reports")
	require.NoError(t, c.reportUnavailable(falseReport, reporter, builderUnavailable))
	require.NoError(t, c.reportUnavailable(falseReport, reporter, builderUnavailable), "the same open report again is a no-op")
	require.Error(t, c.reportUnavailable(falseReport, reporter, evidenceInvalid), "an open report does not change its reason")
	require.NoError(t, c.rule(falseReport, c.builders[0], reporter, tasktypes.MaterialDisputeOutcomeV1_MATERIAL_DISPUTE_OUTCOME_V1_OBJECT_VALID_FALSE_REPORT,
		realHash("material", falseReport.id), 0))
	panel := c.panel(falseReport)
	require.NotContains(t, panel.SeatOccupants, reporter, "a false reporter loses its seat")
	require.NotEmpty(t, c.standing(reporter).MissedPeriods_30D, "a false reporter is booked a miss")
	votes := map[string]v1Vote{}
	for _, seat := range panel.SeatOccupants {
		votes[seat] = v1PassVote()
	}
	c.voteSeats(falseReport, votes)
	c.runUntil(20, "the conclusion", func() bool { return c.concluded(falseReport) })
	require.Equal(t, tasktypes.AuditConclusionV1_AUDIT_CONCLUSION_V1_PASS, c.meta(falseReport).Conclusion)
	conserved()

	// ---- PB-2. evidence reported invalid is the seat's vote against the order: two passing votes outvote it, and it costs nothing ----
	evidence := c.sampledWithPanel(session, c.workers[1], false)
	c.attest(evidence)
	reporter = c.independentSeat(evidence)
	before := len(c.standing(reporter).MissedPeriods_30D)
	require.NoError(t, c.reportUnavailable(evidence, reporter, evidenceInvalid))
	require.False(t, c.concluded(evidence), "one vote does not conclude")
	var others []string
	for _, seat := range c.panel(evidence).PrimaryVerifiers {
		if seat != reporter {
			others = append(others, seat)
			require.NoError(t, c.commitVote(evidence, c.operatorByAddress(seat), v1PassVote()))
		}
	}
	c.run(1)
	for _, seat := range others {
		require.NoError(t, c.revealVote(evidence, c.operatorByAddress(seat), v1PassVote()))
	}
	c.runUntil(20, "the conclusion", func() bool { return c.concluded(evidence) })
	require.Equal(t, tasktypes.AuditConclusionV1_AUDIT_CONCLUSION_V1_PASS, c.meta(evidence).Conclusion)
	require.Len(t, c.standing(reporter).MissedPeriods_30D, before, "a vote on the evidence is no miss")
	require.Empty(t, c.pendingVerifierPenalties())
	conserved()

	// ---- PB-3. a corrupt-material ruling freezes the panel; the re-upload reopens full windows ----
	frozen := c.sampledWithPanel(session, c.workers[2], false)
	c.attest(frozen)
	panel = c.panel(frozen)
	deadline := panel.PrimaryCommitDeadlineHeight
	for _, seat := range panel.SeatOccupants {
		require.NoError(t, c.reportUnavailable(frozen, seat, builderUnavailable))
	}
	require.NoError(t, c.rule(frozen, c.builders[0], panel.SeatOccupants[0], tasktypes.MaterialDisputeOutcomeV1_MATERIAL_DISPUTE_OUTCOME_V1_OBJECT_CORRUPT_REUPLOAD,
		realHash("material", frozen.id), 3))
	require.Equal(t, tasktypes.V1PanelStageV1_V1_PANEL_STAGE_V1_AWAITING_MATERIAL, c.panel(frozen).Stage, "the ruling freezes the panel")
	c.run(int(deadline-uint64(c.height)) + 5)
	require.Equal(t, panel.SeatOccupants, c.panel(frozen).SeatOccupants, "nobody is vacated while frozen")
	require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, c.attestBy(frozen, c.builders[0], realHash("material-2", frozen.id), true))
	relock := uint64(c.height + 1)
	panel = c.panel(frozen)
	t.Logf("re-locked at %d: commit deadline %d, verify deadline %d (old commit deadline %d)", relock, panel.PrimaryCommitDeadlineHeight, panel.VerifyDeadlineHeight, deadline)
	require.Equal(t, relock+v1cPrimaryCommit, panel.PrimaryCommitDeadlineHeight, "the re-upload gives a full commit window")
	for _, seat := range panel.SeatOccupants {
		require.Empty(t, c.standing(seat).MissedPeriods_30D, "%s is not charged for the frozen time", seat)
	}
	c.passAll(frozen)
	require.Equal(t, tasktypes.AuditConclusionV1_AUDIT_CONCLUSION_V1_PASS, c.meta(frozen).Conclusion)
	conserved()

	// ---- C6-1. a suspected billing mismatch: always audited; a digest clue counts by its metrics ----
	clue := c.dispatchTask(c.users[0], session, c.workers[3])
	c.run(1)
	digest := realHash("billing-digest", clue.id)
	var receipts tasktypes.MsgBatchSubmitInferReceiptsResponse
	c.mustExec(&tasktypes.MsgBatchSubmitInferReceipts{SubmitterAddress: c.builders[0], Entries: []tasktypes.BatchReceiptEntryV1{{
		Receipt: c.signedReceipt(clue), BillingStatus: tasktypes.BillingCheckStatusV1_BILLING_CHECK_STATUS_V1_PENDING,
		AttestedBillingDigest: digest, BillingAnomalyClass: tasktypes.BillingAnomalyClassV1_BILLING_ANOMALY_CLASS_V1_SUSPECTED_MISMATCH,
	}}}, &receipts)
	require.Equalf(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, receipts.Results[0].Status, "receipt %+v", receipts.Results[0])
	clueMeta := c.drawn(clue)
	require.True(t, clueMeta.Sampled)
	require.Equal(t, tasktypes.AuditTriggerKindV1_AUDIT_TRIGGER_KIND_V1_BILLING_PENDING, clueMeta.TriggerKind)
	require.Equal(t, digest, clueMeta.AttestedBillingDigest)
	c.runUntil(10, "the panel", func() bool { return c.hasPanel(clue) })
	c.attest(clue)
	votes = c.allVotes(clue, v1PassVote())
	clueVoter := c.panel(clue).SeatOccupants[0]
	votes[clueVoter] = v1Vote{mean: v1cPassMean, billing: tasktypes.BillingCheckVerdictV1_BILLING_CHECK_VERDICT_V1_DIGEST_CLUE_REFER_ARB, units: v1cGenerated}
	c.voteSeats(clue, votes)
	c.runUntil(20, "the conclusion", func() bool { return c.concluded(clue) })
	require.Equal(t, tasktypes.AuditConclusionV1_AUDIT_CONCLUSION_V1_PASS, c.meta(clue).Conclusion)
	require.Empty(t, c.pendingVerifierPenalties(), "a clue is never a wrong vote")
	conserved()

	// ---- C6-2. rule uncovered: audited; an audit without a majority settles at the receipt's quantity ----
	uncovered := c.dispatchTask(c.users[0], session, c.workers[4])
	c.run(1)
	c.mustExec(&tasktypes.MsgBatchSubmitInferReceipts{SubmitterAddress: c.builders[0], Entries: []tasktypes.BatchReceiptEntryV1{{
		Receipt: c.signedReceipt(uncovered), BillingStatus: tasktypes.BillingCheckStatusV1_BILLING_CHECK_STATUS_V1_PENDING,
		AttestedBillingUnits: v1cGenerated, BillingAnomalyClass: tasktypes.BillingAnomalyClassV1_BILLING_ANOMALY_CLASS_V1_RULE_UNCOVERED,
	}}}, &receipts)
	require.Equalf(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, receipts.Results[0].Status, "receipt %+v", receipts.Results[0])
	require.True(t, c.drawn(uncovered).Sampled)
	c.runUntil(10, "the panel", func() bool { return c.hasPanel(uncovered) })
	c.attest(uncovered)
	balance := c.sessionBalance(session)
	c.splitPanel(uncovered, v1PassVote(), v1HardRejectVote())
	c.runUntil(int(2*(v1cBackupCommit+tasktypes.V1RevealMarginBlocks))+10, "the end without a majority", func() bool { return c.concluded(uncovered) })
	require.Equal(t, tasktypes.AuditConclusionV1_AUDIT_CONCLUSION_V1_UNVERIFIED_TIMEOUT, c.meta(uncovered).Conclusion)
	charged := balance - c.sessionBalance(session)
	t.Logf("rule-uncovered task settled without a majority, session charged %d", charged)
	require.Equal(t, v1cGenerated*v1cPriceBid/1_000_000, charged, "the receipt's quantity is billed, never zero, and no verify share")
	conserved()

	// ---- C6-3. a session withdrawal waits its delay and takes what is free then ----
	params, err := c.app.TaskKeeper.Params.Get(c.ctx())
	require.NoError(t, err)
	userBefore := c.balance(c.users[0].address)
	var withdraw tasktypes.MsgWithdrawSessionResponse
	c.mustExec(&tasktypes.MsgWithdrawSession{SessionId: session, SignerAddress: c.users[0].address,
		Action: &tasktypes.MsgWithdrawSession_Amount{Amount: &tasktypes.WithdrawAmountV1{Amount: shared.NewAmount(1_000_000)}}}, &withdraw)
	t.Logf("withdrawal pending %s, effective at %d (delay %d)", withdraw.PendingAmount.AtomicUnits, withdraw.EffectiveHeight, params.Session.SessionWithdrawDelayBlocks)
	inflight := c.dispatchTask(c.users[0], session, c.workers[5])
	c.run(1)
	c.receipt(inflight)
	c.runUntil(int(params.Session.SessionWithdrawDelayBlocks)+20, "the withdrawal", func() bool {
		return c.balance(c.users[0].address) > userBefore
	})
	t.Logf("user received %d", c.balance(c.users[0].address)-userBefore)
	require.Equal(t, uint64(1_000_000), c.balance(c.users[0].address)-userBefore)
	conserved()

	// ---- PB-4. two Task Builders declare manual outages; each lifts only its own ----
	declare := func(builder string, active bool) {
		c.t.Helper()
		c.mustExec(&tasktypes.MsgSetInfraOutage{Active: active, Reason: "object store maintenance", MaxDurationBlocks: v1cOutageDuration(active), SubmitterAddress: builder}, nil)
	}
	declare(c.builders[0], true)
	declare(c.builders[1], true)
	c.run(1)
	require.True(t, c.outageClock().ManualOutageActive)
	require.Equal(t, map[string]bool{c.builders[0]: true, c.builders[1]: true}, c.outageDeclarers())
	declare(c.builders[1], false)
	c.run(1)
	require.True(t, c.outageClock().ManualOutageActive, "another Builder's lift leaves the first declaration in force")
	require.Equal(t, map[string]bool{c.builders[0]: true}, c.outageDeclarers())
	declare(c.builders[1], false)
	c.run(1)
	require.True(t, c.outageClock().ManualOutageActive, "lifting again lifts nothing of the other Builder")
	declare(c.builders[0], false)
	c.run(1)
	require.False(t, c.outageClock().ManualOutageActive, "the outage ends with the last declaration")
	conserved()
}

// v1cOutageDuration is a declaration's duration; a lift carries none.
func v1cOutageDuration(active bool) uint64 {
	if active {
		return v1cOutageExt / 2
	}
	return 0
}
