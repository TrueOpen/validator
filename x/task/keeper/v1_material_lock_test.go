package keeper

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// Tests of material_lock_rule 1 (v1_material_lock.go).

const (
	matUnavailable = types.AuditConclusionV1_AUDIT_CONCLUSION_V1_MATERIAL_UNAVAILABLE
	matVersion     = types.DataUnavailableReasonV1_DATA_UNAVAILABLE_REASON_V1_CHECK_VERSION_UNSUPPORTED

	whyNotRegistered = types.V1MaterialUnavailableReasonV1_V1_MATERIAL_UNAVAILABLE_REASON_V1_NOT_REGISTERED
	whyUnreachable   = types.V1MaterialUnavailableReasonV1_V1_MATERIAL_UNAVAILABLE_REASON_V1_UNREACHABLE
	whyUnconfirmed   = types.V1MaterialUnavailableReasonV1_V1_MATERIAL_UNAVAILABLE_REASON_V1_FAULT_UNCONFIRMED

	openNoHolder   = types.V1MaterialSourcesOpenReasonV1_V1_MATERIAL_SOURCES_OPEN_REASON_V1_NO_HOLDER
	openHolder     = types.V1MaterialSourcesOpenReasonV1_V1_MATERIAL_SOURCES_OPEN_REASON_V1_HOLDER_UNAVAILABLE
	openNoProgress = types.V1MaterialSourcesOpenReasonV1_V1_MATERIAL_SOURCES_OPEN_REASON_V1_NO_PROGRESS
	openReference  = types.V1MaterialSourcesOpenReasonV1_V1_MATERIAL_SOURCES_OPEN_REASON_V1_REFERENCE_REPORT

	applied  = shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED
	noop     = shared.MutationStatusV1_MUTATION_STATUS_V1_NOOP
	rejected = shared.MutationStatusV1_MUTATION_STATUS_V1_REJECTED
)

func (f *v1Fixture) workerRule(t *testing.T) {
	t.Helper()
	params, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	params = params.WithRecommendedMaterialLock()
	require.NoError(t, f.keeper.Params.Set(f.ctx, params))
	f.v1Params = params
}

func newWorkerRuleFixture(t *testing.T) *v1C3Fixture {
	t.Helper()
	f := newV1C3Fixture(t)
	f.workerRule(t)
	return f
}

// commitmentHub accepts a commitment signature only when it is the digest
// twice.
type commitmentHub struct{ v1HubStub }

func (h commitmentHub) VerifyCurrentCortexServiceDigest(_ context.Context, _ string, signature, digest []byte, _ uint64) error {
	if !bytes.Equal(signature, append(append([]byte(nil), digest...), digest...)) {
		return errors.New("wrong signature")
	}
	return nil
}

func (f *v1Fixture) committed(t *testing.T, height uint64, bundle byte) types.MaterialReceiptAttestationV1 {
	t.Helper()
	nonce := f.hub.nonce
	digest, err := types.WorkerMaterialCommitmentDigest(sdkChainID(f.ctx), f.taskID, f.worker, bytes32(bundle), 1024, bytes32(0x4b), nonce)
	require.NoError(t, err)
	return types.MaterialReceiptAttestationV1{
		TaskId: f.taskID, MaterialBundleHash: bytes32(bundle), MaterialSizeBytes: 1024, LockedAtHeight: height, AuditKeyFingerprint: bytes32(0x4b),
		WorkerServiceAuthorizationNonce: nonce, WorkerServiceSignature: append(append([]byte(nil), digest[:]...), digest[:]...),
	}
}

func (f *v1Fixture) submitAs(t *testing.T, submitter string, height uint64, item types.MaterialReceiptAttestationV1) shared.MutationStatusV1 {
	t.Helper()
	response, err := f.server.BatchAttestMaterialReceipts(f.at(int64(height)), &types.MsgBatchAttestMaterialReceipts{
		SubmitterAddress: submitter, Items: []types.MaterialReceiptAttestationV1{item},
	})
	require.NoError(t, err)
	return response.Results[0].Status
}

func (f *v1Fixture) register(height uint64, submitter string, bundle byte) (shared.MutationStatusV1, error) {
	response, err := f.server.RegisterAuditMaterial(f.at(int64(height)), &types.MsgRegisterAuditMaterial{
		TaskId: f.taskID, MaterialBundleHash: bytes32(bundle), MaterialSizeBytes: 1024, AuditKeyFingerprint: bytes32(0x4b), SubmitterAddress: submitter,
	})
	if err != nil {
		return rejected, err
	}
	return response.Status, nil
}

// workerRuleC2 is the C2 fixture under the rule with checked signatures,
// sampled.
func workerRuleC2(t *testing.T) (*v1Fixture, *v1TestPanel) {
	t.Helper()
	f, panel := newV1C2Fixture(t)
	f.workerRule(t)
	f.sample(t)
	f.keeper.hubKeeper = commitmentHub{f.keeper.hubKeeper.(v1HubStub)}
	f.server = msgServer{k: f.keeper}
	return f, panel
}

func TestMaterialOnlyACommittedBundleIsLocked(t *testing.T) {
	f, panel := workerRuleC2(t)
	good := f.committed(t, 15, 0xa1)

	unsigned := good
	unsigned.WorkerServiceSignature = nil
	require.Equal(t, rejected, f.submitAs(t, f.builders[0], 15, unsigned))
	other := good
	other.MaterialBundleHash = bytes32(0xa2)
	require.Equal(t, rejected, f.submitAs(t, f.builders[0], 15, other), "a signature over another bundle")
	stale := good
	stale.WorkerServiceAuthorizationNonce++
	require.Equal(t, rejected, f.submitAs(t, f.builders[0], 15, stale))
	require.Zero(t, f.lock(t).LockedHeight)

	require.Equal(t, applied, f.submitAs(t, f.builders[0], 15, good))
	lock := f.lock(t)
	require.Equal(t, []string{f.builders[0]}, lock.HolderBuilders)
	require.Zero(t, lock.SourcesOpenHeight)
	require.Equal(t, 1, panel.locked)

	// The same bundle again changes nothing; another holder is added; another
	// bundle and a re-upload are refused.
	require.Equal(t, noop, f.submitAs(t, f.builders[0], 16, good))
	require.Equal(t, applied, f.submitAs(t, f.builders[1], 16, f.committed(t, 16, 0xa1)))
	require.Equal(t, []string{f.builders[0], f.builders[1]}, f.lock(t).HolderBuilders)
	require.Equal(t, uint64(15), f.lock(t).LockedHeight)
	require.Equal(t, rejected, f.submitAs(t, f.builders[1], 17, f.committed(t, 17, 0xa2)))
	again := f.committed(t, 17, 0xa2)
	again.IsReupload = true
	require.Equal(t, rejected, f.submitAs(t, f.builders[1], 17, again))
	require.Equal(t, 1, panel.locked, "no window restarts")
	require.Equal(t, bytes32(0xa1), f.lock(t).BundleHash)
}

func TestMaterialTheWorkerRegistersItself(t *testing.T) {
	f, panel := workerRuleC2(t)
	_, err := f.register(15, f.builders[0], 0xa1)
	pbCode(t, err, codes.PermissionDenied)
	status, err := f.register(15, f.worker, 0xa1)
	require.NoError(t, err)
	require.Equal(t, applied, status)
	lock := f.lock(t)
	require.True(t, lock.WorkerRegistered)
	require.Empty(t, lock.HolderBuilders)
	require.Equal(t, uint64(15), lock.SourcesOpenHeight)
	require.Equal(t, openNoHolder, lock.SourcesOpenReason)
	require.Equal(t, 1, panel.locked)

	status, err = f.register(16, f.worker, 0xa1)
	require.NoError(t, err)
	require.Equal(t, noop, status)
	_, err = f.register(16, f.worker, 0xa2)
	pbCode(t, err, codes.AlreadyExists)

	// A Task Builder that uploads it later becomes a holder.
	require.Equal(t, applied, f.submitAs(t, f.builders[0], 17, f.committed(t, 17, 0xa1)))
	require.Equal(t, []string{f.builders[0]}, f.lock(t).HolderBuilders)
}

func TestMaterialRegistrationIsClosedUnderTheOldRule(t *testing.T) {
	f, _ := newV1C2Fixture(t)
	f.sample(t)
	_, err := f.register(15, f.worker, 0xa1)
	require.ErrorIs(t, err, types.ErrV1ProtocolDisabled)
	require.Equal(t, applied, f.attest(t, 15, 0xa1, false))
	lock := f.lock(t)
	require.Empty(t, lock.HolderBuilders)
	require.False(t, lock.WorkerRegistered)
	require.Zero(t, lock.SourcesOpenHeight)
}

// Nobody registers any material: the user is refunded, the Worker keeps its
// record.
func TestMaterialNeverRegisteredRefundsWithoutAFault(t *testing.T) {
	f, _ := workerRuleC2(t)
	f.quietBlocks(t, 14, 14+c2UploadWindow+c2LateWindow+1)
	meta := f.meta(t)
	require.Equal(t, matUnavailable, meta.Conclusion)
	require.Equal(t, whyNotRegistered, meta.UnavailableReason)
	require.Empty(t, f.pendingEffects(t))
	require.Empty(t, f.hits(t))
	require.Empty(t, f.st.c2.penalties)
	balance, frozen := f.sessionBalance(t)
	require.Equal(t, v1Reserved, balance)
	require.Zero(t, frozen)
	f.requireConserved(t)
}

func (f *v1C3Fixture) requireRefunded(t *testing.T, why types.V1MaterialUnavailableReasonV1, verifiers ...string) {
	t.Helper()
	meta := f.meta(t)
	require.Equal(t, matUnavailable, meta.Conclusion, meta.Conclusion.String())
	require.Equal(t, why, meta.UnavailableReason)
	balance, frozen := f.sessionBalance(t)
	require.Equal(t, v1Reserved, balance)
	require.Zero(t, frozen)
	require.Empty(t, f.pendingEffects(t))
	require.Empty(t, f.hits(t))
	require.Empty(t, f.c3.slashes)
	for _, verifier := range verifiers {
		require.Zero(t, cf1Owed(t, f, verifier), verifier)
		require.Zero(t, f.inflight(t, verifier), verifier)
	}
	f.requireConserved(t)
}

func (f *v1C3Fixture) mustReport(t *testing.T, height uint64, reason types.DataUnavailableReasonV1, who ...string) {
	t.Helper()
	for i, reporter := range who {
		_, _, err := f.pbReport(height+uint64(i), reporter, reason)
		require.NoError(t, err)
	}
}

// runOut runs blocks from height until the audit concludes.
func (f *v1C3Fixture) runOut(t *testing.T, height uint64) {
	t.Helper()
	for last := height + 12_000; f.hasPanel(t); height++ {
		require.Less(t, height, last)
		f.quietBlocks(t, height, height)
	}
}

func TestMaterialNobodyCanFetchIt(t *testing.T) {
	f := newWorkerRuleFixture(t)
	seats := refPanel(t, f)
	f.mustReport(t, 20, pbUnavailable, seats...)
	due := f.lock(t).DueHeight
	f.quietBlocks(t, 24, due)
	require.Equal(t, openNoProgress, f.lock(t).SourcesOpenReason)
	f.runOut(t, due+1)
	f.requireRefunded(t, whyUnreachable, seats...)
	for _, seat := range seats {
		require.Empty(t, f.standing(t, seat).MissedPeriods_30D)
	}
}

// One seat commits and never reveals: it cannot get the Worker paid.
func TestMaterialACommitWithoutARevealPaysNobody(t *testing.T) {
	f := newWorkerRuleFixture(t)
	seats := refPanel(t, f)
	require.NoError(t, f.commit(t, seats[2], c3Pass(), 20))
	f.mustReport(t, 21, pbUnavailable, seats[0], seats[1])
	f.runOut(t, 24)
	f.requireRefunded(t, whyUnreachable, seats...)
}

// One seat reveals a result nobody else could reproduce.
func TestMaterialASingleRevealPaysNobody(t *testing.T) {
	f := newWorkerRuleFixture(t)
	seats := refPanel(t, f)
	require.NoError(t, f.commit(t, seats[2], c3Pass(), 20))
	f.mustReport(t, 21, pbUnavailable, seats[0], seats[1])
	height := uint64(24)
	for ; !f.panel(t).EarlyRevealOpen; height++ {
		require.Less(t, height, uint64(8_000))
		f.quietBlocks(t, height, height)
	}
	require.NoError(t, f.reveal(t, seats[2], c3Pass(), height))
	f.runOut(t, height)
	f.requireRefunded(t, whyUnreachable, seats...)
}

// ---- opening the sources ---------------------------------------------------------

func TestMaterialSourcesOpenWithoutProgress(t *testing.T) {
	f := newWorkerRuleFixture(t)
	seats := refPanel(t, f)
	before := f.panel(t)
	f.mustReport(t, 20, pbUnavailable, seats[0])
	due := uint64(20) + types.RecommendedMaterialNoProgressBlocks
	require.Equal(t, due, f.lock(t).DueHeight)
	require.NoError(t, f.commit(t, seats[1], c3Pass(), 21))
	f.quietBlocks(t, 22, due-1)
	require.Zero(t, f.lock(t).SourcesOpenHeight)
	f.quietBlocks(t, due, due)
	lock := f.lock(t)
	require.Equal(t, due, lock.SourcesOpenHeight)
	require.Equal(t, openNoProgress, lock.SourcesOpenReason)
	require.True(t, lock.WindowsRestarted)
	require.Zero(t, lock.DueHeight)

	panel := f.panel(t)
	require.Equal(t, due+f.v1Params.Verification.PrimaryCommitWindowBlocks, panel.PrimaryCommitDeadlineHeight)
	require.Greater(t, panel.VerifyDeadlineHeight, before.VerifyDeadlineHeight)
	// Both seats finish with the bundle taken from the Worker.
	require.NoError(t, f.commit(t, seats[0], c3Pass(), due+1))
	require.NoError(t, f.commit(t, seats[2], c3Pass(), due+1))
	f.quietBlocks(t, due+2, due+2)
	for _, seat := range seats {
		require.NoError(t, f.reveal(t, seat, c3Pass(), due+3))
	}
	require.Equal(t, pass, f.meta(t).Conclusion)
	for _, seat := range seats {
		require.NotZero(t, cf1Owed(t, f, seat))
	}
	f.requireConserved(t)
}

// The reporter fetched the bundle after all: nothing opens.
func TestMaterialACommitCancelsTheNoProgressWait(t *testing.T) {
	f := newWorkerRuleFixture(t)
	seats := refPanel(t, f)
	f.mustReport(t, 20, pbUnavailable, seats[0])
	require.NoError(t, f.commit(t, seats[0], c3Pass(), 30))
	due := f.lock(t).DueHeight
	f.quietBlocks(t, 31, due)
	require.Zero(t, f.lock(t).SourcesOpenHeight)
	require.Zero(t, f.lock(t).DueHeight)
}

// A report late in the commit window opens the sources at the seat's
// deadline, and the seat vacated there comes back.
func TestMaterialALateReportStillRestartsTheWindow(t *testing.T) {
	f := newWorkerRuleFixture(t)
	seats := refPanel(t, f)
	deadline := f.panel(t).PrimaryCommitDeadlineHeight
	f.quietBlocks(t, 16, deadline-10)
	f.mustReport(t, deadline-9, pbUnavailable, seats...)
	require.Equal(t, deadline, f.lock(t).DueHeight)
	f.quietBlocks(t, deadline-5, deadline+1)
	lock := f.lock(t)
	require.Equal(t, openNoProgress, lock.SourcesOpenReason)
	require.True(t, lock.WindowsRestarted)
	for _, seat := range seats {
		require.Empty(t, f.standing(t, seat).MissedPeriods_30D)
		require.NoError(t, f.commit(t, seat, c3Pass(), deadline+2))
	}
}

func TestMaterialAHolderThatCannotServeOpensTheSourcesAtOnce(t *testing.T) {
	f := newWorkerRuleFixture(t)
	seats := refPanel(t, f)
	pbCode(t, f.pbRule(20, f.builders[0], seats[0], pbInfra), codes.FailedPrecondition)
	f.mustReport(t, 20, pbUnavailable, seats[0])
	pbCode(t, f.pbRule(21, f.builders[1], seats[0], pbInfra), codes.PermissionDenied)
	pbCode(t, f.pbRule(21, f.builders[0], seats[0], pbReupload), codes.FailedPrecondition)
	require.NoError(t, f.pbRule(21, f.builders[0], seats[0], pbInfra))
	lock := f.lock(t)
	require.Equal(t, uint64(21), lock.SourcesOpenHeight)
	require.Equal(t, openHolder, lock.SourcesOpenReason)
	require.False(t, f.panel(t).InfraOutageExcused, "a ruling excuses nobody")
	pbCode(t, f.pbRule(22, f.builders[0], seats[0], pbInfra), codes.FailedPrecondition)
}

// A ruling that the object is available costs the reporter nothing, and the
// sources still open when it has made no progress.
func TestMaterialAFalseReportRulingHarmsNobody(t *testing.T) {
	f := newWorkerRuleFixture(t)
	seats := refPanel(t, f)
	f.mustReport(t, 20, pbUnavailable, seats[0])
	require.NoError(t, f.pbRule(21, f.builders[0], seats[0], pbFalse))
	require.Empty(t, f.standing(t, seats[0]).MissedPeriods_30D)
	require.Equal(t, seats, f.panel(t).SeatOccupants)
	f.quietBlocks(t, 22, 20+types.RecommendedMaterialNoProgressBlocks)
	require.Equal(t, openNoProgress, f.lock(t).SourcesOpenReason)
	f.runOut(t, 21+types.RecommendedMaterialNoProgressBlocks)
	require.Empty(t, f.standing(t, seats[0]).MissedPeriods_30D)
	require.Equal(t, matUnavailable, f.meta(t).Conclusion)
}

func TestMaterialAReferenceReportOpensTheSources(t *testing.T) {
	f := newWorkerRuleFixture(t)
	seats := refPanel(t, f)
	f.mustReport(t, 20, pbEvidence, seats[2])
	f.toReference(t, types.ReferenceArbReasonV1_REFERENCE_ARB_REASON_V1_WORKER_EVIDENCE_INVALID, 21)
	deadline := f.panel(t).ReferenceArbDeadlineHeight
	f.mustReport(t, 100, pbUnavailable, c3Addr(0xe1))
	lock := f.lock(t)
	require.Equal(t, uint64(100), lock.SourcesOpenHeight)
	require.Equal(t, openReference, lock.SourcesOpenReason)
	require.Greater(t, f.panel(t).ReferenceArbDeadlineHeight, deadline)
	f.runOut(t, 101)
	f.requireRefunded(t, whyUnconfirmed, seats...)
}

// ---- faults ---------------------------------------------------------------------

func TestMaterialOneReferenceDoesNotConvict(t *testing.T) {
	f := newWorkerRuleFixture(t)
	seats := refPanel(t, f)
	f.mustReport(t, 20, pbEvidence, seats[2])
	f.toReference(t, types.ReferenceArbReasonV1_REFERENCE_ARB_REASON_V1_WORKER_EVIDENCE_INVALID, 21)
	f.mustReport(t, 21, pbEvidence, c3Addr(0xe1))
	f.runOut(t, 23)
	f.requireRefunded(t, whyUnconfirmed, seats...)
}

func TestMaterialTwoReferencesConvict(t *testing.T) {
	f := newWorkerRuleFixture(t)
	seats := refPanel(t, f)
	f.mustReport(t, 20, pbEvidence, seats[2])
	f.toReference(t, types.ReferenceArbReasonV1_REFERENCE_ARB_REASON_V1_WORKER_EVIDENCE_INVALID, 21)
	f.mustReport(t, 21, pbEvidence, c3Addr(0xe1))
	// A repeated report is not a second reference.
	_, _, err := f.pbReport(22, c3Addr(0xe1), pbEvidence)
	require.NoError(t, err)
	require.True(t, f.hasPanel(t))
	// One that could not fetch it at first may find it invalid later, not the
	// other way round.
	f.mustReport(t, 23, pbUnavailable, c3Addr(0xe2))
	pbCode(t, func() error { _, _, err := f.pbReport(24, c3Addr(0xe1), pbUnavailable); return err }(), codes.FailedPrecondition)
	f.mustReport(t, 25, pbEvidence, c3Addr(0xe2))
	require.False(t, f.hasPanel(t))
	require.Equal(t, hardReject, f.meta(t).Conclusion)
	require.Zero(t, cf1Owed(t, f, seats[2]))
	require.NotZero(t, cf1Owed(t, f, c3Addr(0xe1)))
	require.Equal(t, cf1Owed(t, f, c3Addr(0xe1)), cf1Owed(t, f, c3Addr(0xe2)))
	f.requireConserved(t)
}

// ---- the check version ------------------------------------------------------------

func TestMaterialAnUnknownCheckVersionVacatesTheSeat(t *testing.T) {
	f := newWorkerRuleFixture(t)
	seats := refPanel(t, f)
	require.Equal(t, types.V1MaterialCheckVersion, f.panel(t).Judge.MaterialCheckVersion)
	f.mustReport(t, 20, matVersion, seats[0])
	require.NotEqual(t, seats[0], f.panel(t).SeatOccupants[0])
	require.Empty(t, f.standing(t, seats[0]).MissedPeriods_30D)
	require.Zero(t, f.inflight(t, seats[0]))
	require.Zero(t, f.pbRows(t), "it says nothing about the material")
	_, _, err := f.pbReport(21, seats[0], matVersion)
	pbCode(t, err, codes.PermissionDenied)
}

func TestMaterialCheckVersionReasonIsUnknownToTheOldRule(t *testing.T) {
	f := newV1C3Fixture(t)
	seats := refPanel(t, f)
	_, _, err := f.pbReport(20, seats[0], matVersion)
	pbCode(t, err, codes.InvalidArgument)
}

// ---- the escalation ------------------------------------------------------------------

func TestMaterialUnavailableOrdersDoNotAdvanceTheEscalation(t *testing.T) {
	f, _ := newV1C2Fixture(t)
	f.workerRule(t)
	f.closeFixtureAudit(t)
	e := f.openEscalation(t, 1, 100)
	for i := byte(0); i < 3*byte(types.RecommendedEscalationOrders); i++ {
		_, ok := f.drawEscalated(t, 101)
		require.True(t, ok)
		f.concludeSynth(t, 200+uint64(i), f.synth(t, 10+i, 0x52, 101, escalTier, e.EscalationId, matUnavailable))
	}
	e, active := f.escalation(t)
	require.True(t, active)
	require.Zero(t, e.DrawnOrders)
	require.Empty(t, f.hits(t))
}

func TestMaterialAnEscalationWithoutOrdersExtends(t *testing.T) {
	f, _ := newV1C2Fixture(t)
	f.workerRule(t)
	f.closeFixtureAudit(t)
	e := f.openEscalation(t, 1, 100)
	phases := 0
	for active := true; active; phases++ {
		require.Less(t, phases, 10)
		due := e.PhaseDeadlineHeight
		require.NoError(t, f.keeper.v1RunEscalationDue(f.at(int64(due)), due, 16))
		e, active = f.escalation(t)
	}
	// natural, supplement and the extensions
	require.Equal(t, 2+int(types.RecommendedEscalationExtensionsMax), phases)
}

func TestMaterialGenesisWithAReportWaiting(t *testing.T) {
	f := newWorkerRuleFixture(t)
	seats := refPanel(t, f)
	f.mustReport(t, 20, pbUnavailable, seats[0])
	var exported types.GenesisState
	require.NoError(t, f.keeper.exportV1Genesis(f.ctx, &exported))
	require.NoError(t, types.ValidateV1Genesis(exported))
	require.NoError(t, types.ValidateV1WiringGenesis(*exported.V1Wiring))
	require.NotZero(t, exported.V1Wiring.DataUnavailableReports[0].NoProgressDueHeight)

	exported.V1Wiring.DataUnavailableReports[0].NoProgressDueHeight = 1
	require.Error(t, types.ValidateV1WiringGenesis(*exported.V1Wiring))
	exported.TaskAuditMetas[0].UnavailableReason = whyUnreachable
	require.ErrorContains(t, types.ValidateV1Genesis(exported), "unavailable_reason")
}
