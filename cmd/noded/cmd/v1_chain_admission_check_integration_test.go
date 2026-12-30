package cmd

import (
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	tasktypes "github.com/TrueOpen/node/x/task/types"
)

const v1cCheckRetry = uint64(50)

func withAdmissionCheck(_ *tasktypes.GenesisState, hub *hubtypes.GenesisState) {
	minimum, err := shared.ParseAmount(hub.Params.Service.ServiceBondMinInitial)
	if err != nil {
		panic(err)
	}
	hub.Params.SchemaVersion = hubtypes.HubParamsSchemaVersionV4
	hub.Params.Economics = &hubtypes.EconomicsParamsV1{
		ServiceUnbondingSeconds: 1_209_600, ModelRegistrationDeposit: shared.NewAmount(0),
		TreasuryAnnualSpendCap: shared.NewAmount(1_000), TreasuryLargeSpendAmount: shared.NewAmount(0), RoleFaultRetentionSeconds: 2_592_000,
	}
	for i := range hub.Models {
		hub.Models[i].StatusSinceTime = 1
	}
	// A receipt is due soon, so that the test sees one missing.
	for i := range hub.ParameterBucketVersions {
		bucket := &hub.ParameterBucketVersions[i]
		for j := range bucket.TimeoutEntries.Entries {
			bucket.TimeoutEntries.Entries[j].TimeoutBlocks = 60 + uint64(j)
		}
		if _, bucket.EncodedSizeBytes, err = hubtypes.CanonicalTimeoutBucketEntries(bucket.TimeoutEntries.Entries); err != nil {
			panic(err)
		}
		if bucket.ContentHash, err = hubtypes.ParameterBucketContentHash(realPanelChainID, *bucket); err != nil {
			panic(err)
		}
	}
	hub.Params.NoBond = &hubtypes.NoBondParamsV1{
		WaivedBond: shared.NewAmount(10 * minimum), AdmissionCheckRule: hubtypes.AdmissionCheckRuleV1,
		AdmissionCheckDeadlineBlocks: 3_000, AdmissionCheckRetryBlocks: v1cCheckRetry,
	}
}

func (c *v1Chain) requestCheck(worker realOperator) error {
	_, err := c.exec(&hubtypes.MsgRequestAdmissionCheck{SubmitterAddress: worker.address, OperatorAddress: worker.address, ModelId: c.modelID})
	return err
}

func (c *v1Chain) check(worker realOperator) hubtypes.AdmissionCheckState {
	c.t.Helper()
	row, err := c.app.HubKeeper.AdmissionCheck.Get(c.ctx(), hubtypes.NewAdmissionCheckKey(worker.address, c.modelID))
	require.NoError(c.t, err)
	return row
}

// requireUnhurt holds that a check cost the Worker nothing.
func (c *v1Chain) requireUnhurt(worker realOperator, before hubtypes.ServiceBondSnapshot) {
	c.t.Helper()
	after := c.bond(worker.address)
	require.Equal(c.t, before.ActiveBond, after.ActiveBond)
	require.False(c.t, after.DispatchPaused)
	require.Zero(c.t, after.ReservedLiability)
	require.Zero(c.t, c.jailCount(worker.address, hubtypes.ServiceBondRoleWorker))
	require.Empty(c.t, c.pendingCheatEffects(worker.address))
	_, err := c.app.TaskKeeper.WorkerTimeoutLedger.Get(c.ctx(), tasktypes.AddrKey(sdk.MustAccAddressFromBech32(worker.address)))
	require.Error(c.t, err, "no timeout is on the record")
}

func (c *v1Chain) toEpoch(epoch uint64) {
	c.t.Helper()
	length := c.app.HubKeeper.GetHubParams(c.ctx()).EpochLengthBlocks
	c.runUntil(int(2*length), "the epoch", func() bool {
		pool, err := c.app.HubKeeper.CurrentCandidatePool.Get(c.ctx())
		return err == nil && pool.Epoch >= epoch && uint64(c.height+1) > pool.Epoch*length
	})
}

// A Worker is in the draw of a model from the epoch after one order that is always
// verified. An order that shows nothing good costs it nothing but time.
func TestV1ChainAdmissionCheck(t *testing.T) {
	c, err := bootV1ChainWith(t, withAdmissionCheck)
	require.NoError(t, err)
	c.run(1)
	c.register()
	c.toEpoch(1)
	session := c.openSessionFor(c.users[0])
	c.run(1)

	refused := func(worker realOperator, why string) {
		t.Helper()
		_, result := c.dispatchTaskResult(c.users[0], session, worker)
		require.NotEqualf(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, result.Status, "%s: %+v", why, result)
	}
	marked := func(task *v1Task) bool {
		record, err := c.app.TaskKeeper.DispatchRecord.Get(c.ctx(), task.id)
		require.NoError(t, err)
		return record.AdmissionCheck
	}
	good, wrong, silent, lost, unread := c.workers[0], c.workers[1], c.workers[2], c.workers[3], c.workers[4]
	before := map[string]hubtypes.ServiceBondSnapshot{}
	for _, worker := range c.workers {
		before[worker.address] = c.bond(worker.address)
	}

	refused(good, "a Worker that asked for no check gets no order")
	require.Error(t, c.requestCheck(c.verifiers[0]), "a Verifier takes no order")
	for _, worker := range []realOperator{good, wrong, silent, lost, unread} {
		require.NoError(t, c.requestCheck(worker))
		require.Error(t, c.requestCheck(worker), "one request is enough")
		require.Equal(t, hubtypes.AdmissionCheckStatus_ADMISSION_CHECK_STATUS_PENDING, c.check(worker).Status)
	}

	// ---- the check order is audited whatever the draw says, and passes ----
	probe := c.dispatchTask(c.users[0], session, good)
	require.True(t, marked(probe))
	require.Equal(t, hubtypes.AdmissionCheckStatus_ADMISSION_CHECK_STATUS_TESTING, c.check(good).Status)
	require.Equal(t, probe.id, c.check(good).ProbeTaskId)
	refused(good, "one check order at a time")
	c.run(1)
	c.receipt(probe)
	meta := c.drawn(probe)
	require.True(t, meta.Sampled)
	require.Equal(t, tasktypes.AuditTriggerKindV1_AUDIT_TRIGGER_KIND_V1_OPS_FORCE, meta.TriggerKind)
	c.runUntil(10, "the panel", func() bool { return c.hasPanel(probe) })
	c.attest(probe)
	c.restart()
	c.passAll(probe)
	require.Equal(t, hubtypes.AdmissionCheckStatus_ADMISSION_CHECK_STATUS_PASSED, c.check(good).Status)
	_, settled := c.settlement(probe.realTask)
	require.True(t, settled)
	refused(good, "the draw counts the Worker from the next epoch on")

	// ---- a refused result ----
	probe = c.dispatchTask(c.users[0], session, wrong)
	c.run(1)
	c.receipt(probe)
	require.True(t, c.drawn(probe).Sampled)
	c.runUntil(10, "the panel", func() bool { return c.hasPanel(probe) })
	c.attest(probe)
	c.votePanel(probe, c.allVotes(probe, v1HardRejectVote()))
	c.runUntil(20, "the conclusion", func() bool { return c.concluded(probe) })
	require.Equal(t, tasktypes.AuditConclusionV1_AUDIT_CONCLUSION_V1_HARD_REJECT, c.meta(probe).Conclusion)
	row := c.check(wrong)
	require.Equal(t, hubtypes.AdmissionCheckStatus_ADMISSION_CHECK_STATUS_FAILED, row.Status)
	require.Equal(t, hubtypes.AdmissionCheckReason_ADMISSION_CHECK_REASON_RESULT_REFUSED, row.Reason)
	require.ErrorContains(t, c.requestCheck(wrong), "again from height")
	require.Zero(t, c.earned(wrong.address))

	// ---- no receipt ----
	probe = c.dispatchTask(c.users[0], session, silent)
	c.runUntil(700, "the end of the wait", func() bool {
		return c.check(silent).Status != hubtypes.AdmissionCheckStatus_ADMISSION_CHECK_STATUS_TESTING
	})
	require.Equal(t, hubtypes.AdmissionCheckStatus_ADMISSION_CHECK_STATUS_FAILED, c.check(silent).Status)
	require.Equal(t, hubtypes.AdmissionCheckReason_ADMISSION_CHECK_REASON_NO_RESULT, c.check(silent).Reason)

	// ---- a receipt, but nothing to verify it with ----
	c.toEpoch(2)
	probe = c.dispatchTask(c.users[0], session, lost)
	c.run(1)
	c.receipt(probe)
	c.runUntil(700, "the end of the wait", func() bool {
		return c.check(lost).Status != hubtypes.AdmissionCheckStatus_ADMISSION_CHECK_STATUS_TESTING
	})
	require.Equal(t, hubtypes.AdmissionCheckStatus_ADMISSION_CHECK_STATUS_FAILED, c.check(lost).Status)
	require.Equal(t, hubtypes.AdmissionCheckReason_ADMISSION_CHECK_REASON_NO_RESULT, c.check(lost).Reason)

	// ---- nobody verifies it: the Worker waits for another order ----
	probe = c.dispatchTask(c.users[0], session, unread)
	c.run(1)
	c.receipt(probe)
	c.runUntil(100, "the panel", func() bool { return c.hasPanel(probe) })
	c.attest(probe)
	c.runUntil(700, "the end of the wait", func() bool {
		return c.check(unread).Status != hubtypes.AdmissionCheckStatus_ADMISSION_CHECK_STATUS_TESTING
	})
	row = c.check(unread)
	require.Equal(t, hubtypes.AdmissionCheckStatus_ADMISSION_CHECK_STATUS_PENDING, row.Status)
	t.Logf("unverified check order: %s", row.Reason)

	for _, worker := range []realOperator{wrong, silent, lost} {
		refused(worker, "no pass, no order")
		c.runUntil(700, "the height from which it may try again", func() bool { return c.requestCheck(worker) == nil })
	}

	// ---- in the draw ----
	ordinary := c.dispatchTask(c.users[0], session, good)
	require.False(t, marked(ordinary))
	c.run(1)
	c.receipt(ordinary)
	c.run(int(v1cPublication) + 20)
	for _, worker := range []realOperator{wrong, silent, lost, unread} {
		c.requireUnhurt(worker, before[worker.address])
	}
	c.runUntil(int(3*v1cPeriod), "the payout", func() bool { return c.earned(good.address) > 0 })
	c.restart()
	require.Equal(t, hubtypes.AdmissionCheckStatus_ADMISSION_CHECK_STATUS_PASSED, c.check(good).Status)
	require.Zero(t, c.earned(wrong.address))
	c.requireConserved(session)

	// ---- another environment class needs another check ----
	c.mustExec(&hubtypes.MsgSetModelAuditConfig{Authority: c.authority, Config: hubtypes.ModelAuditConfigState{
		ModelId: c.modelID, OverrideFloorTier: true, FloorTierAmount: shared.NewAmount(0), PanelVerifyRatioBps: v1cPanelRatio,
		V1AuditMaterialSupported: true, AllowedEnvClassIds: []string{v1cEnv, "gpu.other.vllm-031"},
		DeviationConfig: &hubtypes.VerifierDeviationConfigV1{TolMeanLogprobDiffFp_1E6: v1cDeviationTolLog, TolRankDeltaRateFp_1E6: 50_000,
			TolTopkJaccardMeanFp_1E6: 50_000},
	}}, nil)
	spare := c.workers[5]
	require.NoError(t, c.requestCheck(spare))
	c.mustExec(&tasktypes.MsgDeclareOperatorEnvClass{OperatorAddress: spare.address, EnvClassId: "gpu.other.vllm-031", ModelId: c.modelID}, nil)
	_, err = c.app.HubKeeper.AdmissionCheck.Get(c.ctx(), hubtypes.NewAdmissionCheckKey(spare.address, c.modelID))
	require.Error(t, err)
	require.NoError(t, c.requestCheck(spare))
}

func TestV1ChainNoBondNeedsTheV1Protocol(t *testing.T) {
	_, err := bootV1ChainWith(t, func(task *tasktypes.GenesisState, hub *hubtypes.GenesisState) {
		withAdmissionCheck(task, hub)
		task.Params.Verification.V1ProtocolEnabled = false
	})
	require.ErrorContains(t, err, "needs the V1 protocol")
}
