package cmd

import (
	"testing"
	"time"

	"cosmossdk.io/collections"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	"github.com/stretchr/testify/require"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	tasktypes "github.com/TrueOpen/node/x/task/types"
	timelocktypes "github.com/TrueOpen/node/x/timelock/types"
)

// pass submits message inside MsgQueueTimelocked, votes yes and ends the vote. It
// returns the number of the operation that now waits.
func (c *v1Chain) pass(message sdk.Msg) uint64 {
	t := c.t
	t.Helper()
	packed, err := codectypes.NewAnyWithValue(message)
	require.NoError(t, err)
	ctx, gov := c.ctx(), c.app.GovKeeper
	// The first user delegates to the only validator.
	voter := sdk.MustAccAddressFromBech32(c.users[0].address)
	queue := &timelocktypes.MsgQueueTimelocked{Authority: c.authority, Messages: []*codectypes.Any{packed}}
	proposal, err := gov.SubmitProposal(ctx, []sdk.Msg{queue}, "", "parameters", "parameters", voter, false)
	require.NoError(t, err)
	require.NoError(t, gov.ActivateVotingPeriod(ctx, proposal))
	require.NoError(t, gov.Votes.Set(ctx, collections.Join(proposal.Id, voter),
		govv1.Vote{ProposalId: proposal.Id, Voter: voter.String(), Options: govv1.NewNonSplitVoteOption(govv1.OptionYes)}))
	params, err := gov.Params.Get(ctx)
	require.NoError(t, err)
	c.now = c.now.Add(*params.VotingPeriod + time.Second)
	c.run(1)
	stored, err := gov.Proposals.Get(c.ctx(), proposal.Id)
	require.NoError(t, err)
	require.Equal(t, govv1.ProposalStatus_PROPOSAL_STATUS_PASSED, stored.Status, stored.FailedReason)
	operation := uint64(0)
	require.NoError(t, c.app.TimelockKeeper.Operations.Walk(c.ctx(), nil, func(id uint64, _ timelocktypes.QueuedOperation) (bool, error) {
		operation = max(operation, id)
		return false, nil
	}))
	return operation
}

func (c *v1Chain) operationStatus(id uint64) (timelocktypes.OperationStatus, string) {
	c.t.Helper()
	operation, err := c.app.TimelockKeeper.Operations.Get(c.ctx(), id)
	require.NoError(c.t, err)
	return operation.Status, operation.FailureReason
}

// v1Purse is where the money of an order can be: with the user, in the Treasury, in the
// audit pool, or owed to the Verifiers.
type v1Purse struct{ user, treasury, pool, verifiers uint64 }

func (c *v1Chain) purse(session []byte) v1Purse {
	purse := v1Purse{user: c.sessionBalance(session), treasury: c.treasury(), pool: c.moduleBalance(tasktypes.AuditPoolModuleName)}
	for _, operator := range append(append([]realOperator(nil), c.verifiers...), c.references...) {
		purse.verifiers += c.earned(operator.address)
	}
	return purse
}

// requireSplit checks that the settled order paid the network fee at rateBps out of what
// the Worker earned, and nothing else. It returns what the Worker keeps.
func (c *v1Chain) requireSplit(task *v1Task, rateBps uint64) (net, pooled, treasury uint64) {
	t := c.t
	t.Helper()
	amount := func(a shared.Amount) uint64 {
		value, err := shared.ParseAmount(a)
		require.NoError(t, err)
		return value
	}
	settlement, ok := c.settlement(task.realTask)
	require.True(t, ok)
	gross := amount(settlement.WorkerGross)
	require.Equal(t, v1cGenerated*v1cPriceBid/1_000_000, gross)
	fee := gross * rateBps / 10_000
	require.Equal(t, fee, amount(settlement.WorkerMaintenance))
	require.Equal(t, gross-fee, amount(settlement.WorkerNet))
	require.Zero(t, amount(settlement.RoutingFee))
	require.Zero(t, amount(settlement.ModelRevenue))
	require.Zero(t, amount(settlement.GasReimbursedTotal))
	toPool := fee * uint64(tasktypes.RecommendedAuditPoolNetworkFeeShareBps) / 10_000
	return gross - fee, amount(settlement.UnpaidSeatTotal) + toPool, fee - toPool
}

// Governance changes the network fee, the audit rate and the settlement period. Nothing
// changes while the proposal waits; an order dispatched before keeps its fee and its audit
// rate, one dispatched after has the new ones, and the money of both adds up.
func TestV1ChainGovernedParametersReachNewOrdersOnly(t *testing.T) {
	const oldFee, newFee, oldRate, newRate = uint64(333), uint64(1_000), uint32(1), uint32(10_000)
	c, err := bootV1ChainWith(t, func(task *tasktypes.GenesisState, _ *hubtypes.GenesisState) {
		task.Params.Fee.MaintenanceRateBps = uint32(oldFee)
	})
	require.NoError(t, err)
	c.run(1)
	c.register()
	c.toEpoch(1)
	session, worker := c.openSessionFor(c.users[0]), c.workers[0]
	c.run(1)

	// The first order of a period is audited whatever the rate.
	first := c.sampledWithPanel(session, worker, false)
	c.attest(first)
	c.passAll(first)
	c.run(2)
	earned, _, _ := c.requireSplit(first, oldFee)

	before := c.dispatchTask(c.users[0], session, worker)
	params, err := c.app.TaskKeeper.Params.Get(c.ctx())
	require.NoError(t, err)
	meta, err := c.app.TaskKeeper.GetTaskParamsMeta(c.ctx())
	require.NoError(t, err)
	next := params
	next.Fee.MaintenanceRateBps = uint32(newFee)
	next.Verification.Tier2AuditRateBps, next.Verification.Tier3AuditRateBps = newRate, newRate
	next.Verification.BatchSettlementPeriodBlocks = v1cPeriod - 100
	c.now = time.Unix(1_800_000_000, 0).UTC()
	c.run(1)
	operation := c.pass(&tasktypes.MsgUpdateTaskParams{Authority: c.authority, ExpectedVersion: meta.ParamsVersion, Params: next})
	inForce := func() tasktypes.TaskParamsV1 {
		stored, err := c.app.TaskKeeper.Params.Get(c.ctx())
		require.NoError(t, err)
		return stored
	}
	delay, err := c.app.TimelockKeeper.Params.Get(c.ctx())
	require.NoError(t, err)
	c.now = c.now.Add(time.Duration(delay.DelaySeconds)*time.Second - time.Second)
	c.run(1)
	status, _ := c.operationStatus(operation)
	require.Equal(t, timelocktypes.OperationStatus_OPERATION_STATUS_QUEUED, status)
	require.Equal(t, params, inForce(), "nothing changes one second before the end of the wait")
	c.now = c.now.Add(time.Second)
	c.run(1)
	status, reason := c.operationStatus(operation)
	require.Equal(t, timelocktypes.OperationStatus_OPERATION_STATUS_EXECUTED, status, reason)
	require.Equal(t, next, inForce())

	// Before: the old fee and the old audit rate.
	purse := c.purse(session)
	c.receipt(before)
	drawn := c.drawn(before)
	require.Equal(t, oldRate, drawn.AuditRateBps)
	require.False(t, drawn.Sampled)
	net, pooled, treasury := c.requireSplit(before, oldFee)
	earned += net
	require.Equal(t, v1Purse{user: purse.user - net - pooled - treasury, treasury: purse.treasury + treasury, pool: purse.pool + pooled, verifiers: purse.verifiers},
		c.purse(session), "the user pays the Worker, the audit pool and the Treasury, and nobody else")
	c.requireConserved(session)

	// After: a new period, so the first order is audited anyway; the second shows the rate.
	for i := range 2 {
		purse = c.purse(session)
		after := c.sampledWithPanel(session, worker, false)
		if i == 1 {
			require.Equal(t, newRate, c.meta(after).AuditRateBps)
			require.Equal(t, tasktypes.AuditTriggerKindV1_AUDIT_TRIGGER_KIND_V1_RANDOM_TIER, c.meta(after).TriggerKind)
		}
		c.attest(after)
		c.passAll(after)
		c.run(2)
		net, pooled, treasury = c.requireSplit(after, newFee)
		earned += net
		now := c.purse(session)
		require.Equal(t, purse.user-net-pooled-treasury, now.user)
		require.Equal(t, purse.treasury+purse.pool+purse.verifiers+pooled+treasury, now.treasury+now.pool+now.verifiers,
			"the Verifiers are paid out of the pool, less the network fee")
		c.requireConserved(session)
	}
	c.runUntil(int(2*v1cPeriod), "the payout of every batch", func() bool { return c.earned(worker.address) >= earned })
	require.Equal(t, earned, c.earned(worker.address), "the Worker is paid the net of its four orders")
	c.requireConserved(session)
}
