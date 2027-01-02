package cmd

import (
	"testing"

	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	tasktypes "github.com/TrueOpen/node/x/task/types"
)

// A chain whose Worker and Verifiers all join by their own messages, without a
// reference Verifier. The genesis seed writes its nodes with an ACTIVE bond, which no
// message does, so a test that starts from seeded nodes does not show that a new chain
// can verify its first order.

func withIndependentVerifiers(task *tasktypes.GenesisState, hub *hubtypes.GenesisState) {
	withAdmissionCheck(task, hub)
	task.Params.Verification.ForceReferenceMajority = false
	task.Params.Verification.MinIndependentVerifiersPure = 4
}

// bondStatus is the status of the operator's service bond.
func (c *v1Chain) bondStatus(operator realOperator) hubtypes.ServiceBondStatus {
	c.t.Helper()
	bond, err := c.app.HubKeeper.GetServiceBondState(c.ctx(), operator.address)
	require.NoError(c.t, err)
	return bond.Status
}

// join registers a new node with the bond of its role and declares what it does, each
// step by the message the node sends. The bond counts from the next epoch on. classFirst
// has it declare its environment class before it locks its role.
func (c *v1Chain) join(index int, role hubtypes.ServiceRoleLockV1, bond uint64, classFirst bool) realOperator {
	t := c.t
	t.Helper()
	node := newRealOperator(index)
	c.operators = append(c.operators, node)
	address := sdk.MustAccAddressFromBech32(node.address)
	if bond != 0 {
		c.must(func(ctx sdk.Context) error {
			return c.app.BankKeeper.SendCoins(ctx, c.user, address, sdk.NewCoins(sdk.NewCoin(realDenom, sdkmath.NewIntFromUint64(bond))))
		})
	}
	pubkey := node.priv.PubKey().Bytes()
	var digest [32]byte
	copy(digest[:], shared.CanonicalHashBytes(shared.MustDomain(shared.DomainServiceRegistrationV1), []byte(realPanelChainID),
		shared.EnumBE(uint32(shared.ParticipantType_PARTICIPANT_TYPE_CORTEX)), address, pubkey, shared.Uint64BE(1)))
	c.mustExec(&hubtypes.MsgStakeService{OperatorAddress: node.address, Action: hubtypes.ServiceStakeActionV1{Action: &hubtypes.ServiceStakeActionV1_Register{
		Register: &hubtypes.RegisterServiceV1{ServicePubkey: pubkey, ServiceKeyProof: c.sign(node, digest), Amount: shared.NewAmount(bond)},
	}}}, nil)
	lock := func() {
		c.mustExec(&hubtypes.MsgSwitchServiceRoleLock{OperatorAddress: node.address, NewRole: role}, nil)
	}
	if !classFirst {
		lock()
	}
	worker := role == hubtypes.ServiceRoleLockV1_SERVICE_ROLE_LOCK_V1_WORKER
	c.mustExec(&hubtypes.MsgDeclareModelSupport{OperatorAddress: node.address, ModelId: c.modelID, InferenceCapability: worker, AuditCapability: !worker}, nil)
	c.mustExec(&tasktypes.MsgDeclareOperatorEnvClass{OperatorAddress: node.address, EnvClassId: v1cEnv, ModelId: c.modelID}, nil)
	if classFirst {
		lock()
	}
	return node
}

func (c *v1Chain) seated(task *v1Task) bool {
	return c.hasPanel(task) && len(c.panel(task).PrimaryVerifiers) == 3
}

// The first orders of a chain whose nodes joined by message: an admission check, and an
// order its seats disagree on.
func TestV1ChainVerifiesItsFirstOrderWithNodesThatJoinedByMessage(t *testing.T) {
	c, err := bootV1ChainWith(t, withIndependentVerifiers)
	require.NoError(t, err)
	c.run(1)
	c.mustExec(&hubtypes.MsgSetModelAuditConfig{Authority: c.authority, Config: hubtypes.ModelAuditConfigState{
		ModelId: c.modelID, OverrideFloorTier: true, FloorTierAmount: shared.NewAmount(0), PanelVerifyRatioBps: v1cPanelRatio,
		V1AuditMaterialSupported: true, AllowedEnvClassIds: []string{v1cEnv},
		DeviationConfig: &hubtypes.VerifierDeviationConfigV1{TolMeanLogprobDiffFp_1E6: v1cDeviationTolLog, TolRankDeltaRateFp_1E6: 50_000,
			TolTopkJaccardMeanFp_1E6: 50_000},
	}}, nil)
	hubParams, err := c.app.HubKeeper.V1HubParams(c.ctx())
	require.NoError(t, err)
	minimum, err := shared.ParseAmount(hubParams.Service.ServiceBondMinInitial)
	require.NoError(t, err)

	worker := c.join(600, hubtypes.ServiceRoleLockV1_SERVICE_ROLE_LOCK_V1_WORKER, 0, false)
	var verifiers []realOperator
	// Four are needed: without those that declared their class first the pair is short.
	for i := 0; i < 6; i++ {
		verifiers = append(verifiers, c.join(610+i, hubtypes.ServiceRoleLockV1_SERVICE_ROLE_LOCK_V1_VERIFIER, minimum, i%2 == 1))
	}
	joined := map[string]bool{}
	for _, verifier := range verifiers {
		joined[verifier.address] = true
		require.Equal(t, hubtypes.ServiceBondStatusRegistered, c.bondStatus(verifier), "no message makes the bond of a new node ACTIVE")
	}
	require.NoError(t, c.requestCheck(worker))
	pool, err := c.app.HubKeeper.CurrentCandidatePool.Get(c.ctx())
	next := uint64(2)
	if err == nil {
		next = pool.Epoch + 2
	}
	c.toEpoch(next)

	// ---- the admission check is the first order the chain verifies ----
	session := c.openSessionFor(c.users[0])
	c.run(1)
	first := c.dispatchTask(c.users[0], session, worker)
	c.run(1)
	c.receipt(first)
	require.True(t, c.drawn(first).Sampled)
	c.attest(first)
	c.runUntil(20, "the seats", func() bool { return c.seated(first) })
	for i, member := range c.panel(first).PrimaryVerifiers {
		require.True(t, joined[member])
		require.False(t, c.panel(first).PrimaryIsReference[i])
	}
	c.restart()
	c.passAll(first)
	require.Equal(t, tasktypes.AuditConclusionV1_AUDIT_CONCLUSION_V1_PASS, c.meta(first).Conclusion)
	_, settled := c.settlement(first.realTask)
	require.True(t, settled)
	require.Equal(t, hubtypes.AdmissionCheckStatus_ADMISSION_CHECK_STATUS_PASSED, c.check(worker).Status)
	for _, verifier := range verifiers {
		t.Logf("%s after the first order: %s, earned %d", verifier.address, c.bondStatus(verifier), c.earned(verifier.address))
	}

	// ---- an order of the draw, one vote to one: the fourth seat decides ----
	pool, err = c.app.HubKeeper.CurrentCandidatePool.Get(c.ctx())
	require.NoError(t, err)
	c.toEpoch(pool.Epoch + 1)
	split := c.dispatchTask(c.users[0], session, worker)
	c.run(1)
	c.receiptWith(split, true)
	require.True(t, c.drawn(split).Sampled)
	c.attest(split)
	c.runUntil(20, "the seats", func() bool { return c.seated(split) })
	seats := c.panel(split).PrimaryVerifiers
	votes := []v1Vote{v1PassVote(), v1HardRejectVote(), v1PassVote()}
	for i, member := range seats {
		require.NoError(t, c.commitVote(split, c.operatorByAddress(member), votes[i]))
	}
	c.run(1)
	require.True(t, c.panel(split).EarlyRevealOpen)
	// The third seat stays silent.
	for i, member := range seats[:2] {
		require.NoError(t, c.revealVote(split, c.operatorByAddress(member), votes[i]))
	}
	c.runUntil(int(v1cVerify)+5, "the end of the reveals", func() bool { return c.concluded(split) || !c.panel(split).EarlyRevealOpen })
	require.False(t, c.concluded(split))
	fourth := c.wokenSubstitute(split)
	require.True(t, joined[fourth.address])
	before := c.earned(fourth.address)
	require.NoError(t, c.commitVote(split, fourth, v1PassVote()))
	c.run(1)
	require.NoError(t, c.revealVote(split, fourth, v1PassVote()))
	c.runUntil(5, "the conclusion", func() bool { return c.concluded(split) })
	require.Equal(t, tasktypes.AuditConclusionV1_AUDIT_CONCLUSION_V1_PASS, c.meta(split).Conclusion)
	_, settled = c.settlement(split.realTask)
	require.True(t, settled)
	c.run(2)
	require.Greater(t, c.earned(fourth.address)+uint64(c.arrearsCount()), before, "the deciding seat is paid or owed its fee")
	c.requireConserved(session)
}

// The pool of an environment class and the bond of its members, on the whole chain: who
// joins, who can be taken out after a partial unstake, and that an export keeps both.
func TestV1ChainPoolMembersHoldTheMinimumBond(t *testing.T) {
	c, err := bootV1ChainWith(t, withIndependentVerifiers)
	require.NoError(t, err)
	c.run(1)
	c.mustExec(&hubtypes.MsgSetModelAuditConfig{Authority: c.authority, Config: hubtypes.ModelAuditConfigState{
		ModelId: c.modelID, OverrideFloorTier: true, FloorTierAmount: shared.NewAmount(0), PanelVerifyRatioBps: v1cPanelRatio,
		V1AuditMaterialSupported: true, AllowedEnvClassIds: []string{v1cEnv},
		DeviationConfig: &hubtypes.VerifierDeviationConfigV1{TolMeanLogprobDiffFp_1E6: v1cDeviationTolLog, TolRankDeltaRateFp_1E6: 50_000,
			TolTopkJaccardMeanFp_1E6: 50_000},
	}}, nil)
	hubParams, err := c.app.HubKeeper.V1HubParams(c.ctx())
	require.NoError(t, err)
	minimum, err := shared.ParseAmount(hubParams.Service.ServiceBondMinInitial)
	require.NoError(t, err)
	const verifier = hubtypes.ServiceRoleLockV1_SERVICE_ROLE_LOCK_V1_VERIFIER
	declare := func(node realOperator) error {
		_, err := c.exec(&tasktypes.MsgDeclareOperatorEnvClass{OperatorAddress: node.address, EnvClassId: v1cEnv, ModelId: c.modelID})
		return err
	}
	prune := func(node realOperator) error {
		_, err := c.exec(&tasktypes.MsgPruneEnvPoolMember{OperatorAddress: node.address, SubmitterAddress: c.users[0].address})
		return err
	}
	member := func(node realOperator) bool {
		t.Helper()
		state, err := c.app.TaskKeeper.V1C3.EnvClass.Get(c.ctx(), tasktypes.AddrKey(sdk.MustAccAddressFromBech32(node.address)))
		require.NoError(t, err)
		return state.InPool
	}

	// Its own bond has just been paid and is not in force yet: it joins all the same.
	paid := c.join(630, verifier, minimum+1, true)
	require.True(t, member(paid))
	require.ErrorContains(t, prune(paid), "can still serve")
	// The waived bond alone is no bond of its own.
	waived := c.join(631, hubtypes.ServiceRoleLockV1_SERVICE_ROLE_LOCK_V1_WORKER, 0, false)
	_, err = c.exec(&hubtypes.MsgSwitchServiceRoleLock{OperatorAddress: waived.address, NewRole: verifier})
	require.ErrorContains(t, err, "needs a bond of its own")
	require.False(t, member(waived))

	c.toEpoch(2)
	c.mustExec(&hubtypes.MsgBeginServiceUnstake{OperatorAddress: paid.address, Amount: shared.NewAmount(1)}, nil)
	require.ErrorContains(t, prune(paid), "can still serve", "the minimum itself is enough")
	c.mustExec(&hubtypes.MsgBeginServiceUnstake{OperatorAddress: paid.address, Amount: shared.NewAmount(1)}, nil)
	c.run(1)
	c.restart()
	require.True(t, member(paid), "an import takes the members as they are")
	require.NoError(t, prune(paid))
	require.False(t, member(paid))
	c.run(1)
	c.restart()
	require.ErrorContains(t, declare(paid), "needs a bond of its own")
	c.must(func(ctx sdk.Context) error {
		return c.app.BankKeeper.SendCoins(ctx, c.user, sdk.MustAccAddressFromBech32(paid.address), sdk.NewCoins(sdk.NewCoin(realDenom, sdkmath.NewInt(1))))
	})
	c.mustExec(&hubtypes.MsgStakeService{OperatorAddress: paid.address, Action: hubtypes.ServiceStakeActionV1{Action: &hubtypes.ServiceStakeActionV1_TopUp{
		TopUp: &hubtypes.TopUpServiceV1{Amount: shared.NewAmount(1)}}}}, nil)
	require.False(t, member(paid), "it comes back by declaring its class")
	require.NoError(t, declare(paid))
	require.True(t, member(paid))
	c.run(1)
	c.requireSound()
}
