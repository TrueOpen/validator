package keeper

import (
	"context"
	"testing"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// Tests of the verification fee a rechecked order gives back
// (v1_recheck_verify_fee.go). The order is settled as not drawn through the real
// settlement, so its fee is in the pool, and then put under the audit of a recheck.

const (
	vfHeight = uint64(60)

	vfPassed      = types.AuditConclusionV1_AUDIT_CONCLUSION_V1_PASS
	vfUnverified  = types.AuditConclusionV1_AUDIT_CONCLUSION_V1_UNVERIFIED_TIMEOUT
	vfUnavailable = types.AuditConclusionV1_AUDIT_CONCLUSION_V1_MATERIAL_UNAVAILABLE
)

// vfFixture is one rechecked order. net and fee are what its settlement paid to the
// Worker's batch and to the pool as the verification fee.
type vfFixture struct {
	*v1Fixture
	net, fee uint64
	trigger  []byte
	// paid is what the user paid at the settlement.
	paid uint64
}

func newVFFixture(t *testing.T) *vfFixture {
	t.Helper()
	f := newV1FixtureUndispatched(t, false)
	f.settleUnselected(t)
	return f.recheck(t)
}

// recheck puts the fixture's settled order under the audit of a recheck.
func (f *v1Fixture) recheck(t *testing.T) *vfFixture {
	t.Helper()
	settlement, err := f.keeper.ReadTaskSettlement(f.ctx, f.taskKey)
	require.NoError(t, err)
	fee, err := types.SettledVerifyFee(settlement)
	require.NoError(t, err)
	out := &vfFixture{v1Fixture: f, fee: fee, trigger: bytes32(0x90), paid: mustAmount(settlement.OriginalReservedAmount) - mustAmount(settlement.RefundAmount)}
	held, net, err := f.keeper.v1RecheckHoldEarnings(f.at(40), f.taskKey)
	require.NoError(t, err)
	require.True(t, held)
	out.net = net
	meta := f.meta(t)
	meta.RecheckOpen, meta.Sampled, meta.DrawHeight = true, true, 40
	meta.Conclusion, meta.ConclusionHeight = types.AuditConclusionV1_AUDIT_CONCLUSION_V1_UNSPECIFIED, 0
	meta.TriggerKind = types.AuditTriggerKindV1_AUDIT_TRIGGER_KIND_V1_RECHECK
	require.NoError(t, f.keeper.V1.AuditMeta.Set(f.ctx, f.taskKey, meta))
	require.NoError(t, f.keeper.V1RC.Trigger.Set(f.ctx, types.NewTaskKey(out.trigger), types.RecheckTriggerState{
		TaskId: out.trigger, Worker: f.worker, Reason: types.RecheckReasonV1_RECHECK_REASON_V1_NOT_REGISTERED, Status: rcAuditing,
		TriggerHeight: 30, HeldOrders: 1, NewlyHeldOrders: 1, OriginClosed: true, OpenOrders: 1, AuditedOrders: 1,
	}))
	require.NoError(t, f.keeper.V1RC.Order.Set(f.ctx, f.taskKey, types.RecheckOrderState{
		TaskId: f.taskID, Worker: f.worker, Period: meta.DispatchPeriod, HeldAmount: shared.NewAmount(net), Status: rcOrderAuditing,
		TriggerTaskId: out.trigger, AuditHeight: 40, DueHeight: 900,
	}))
	require.NoError(t, f.keeper.V1RC.OrderDue.Set(f.ctx, types.NewDeadlineIndexKey(900, f.taskKey)))
	return out
}

func (f *vfFixture) row(t *testing.T) types.RecheckOrderState {
	t.Helper()
	row, err := f.keeper.V1RC.Order.Get(f.ctx, f.taskKey)
	require.NoError(t, err)
	return row
}

// end ends the audit of the recheck and returns what it emitted.
func (f *vfFixture) end(t *testing.T, conclusion types.AuditConclusionV1, fees ...V1VerifierFee) ([]*types.EventRecheckOrderEnded, []*types.EventVerificationFeeRefunded) {
	t.Helper()
	outcome := V1AuditOutcome{Conclusion: conclusion, Fees: fees}
	if conclusion == vfUnavailable {
		outcome.UnavailableReason = types.V1MaterialUnavailableReasonV1_V1_MATERIAL_UNAVAILABLE_REASON_V1_NOT_REGISTERED
	}
	ctx := sdk.UnwrapSDKContext(f.at(int64(vfHeight))).WithEventManager(sdk.NewEventManager())
	require.NoError(t, f.keeper.v1ApplyConclusion(ctx, f.taskKey, outcome))
	var ended []*types.EventRecheckOrderEnded
	var refunded []*types.EventVerificationFeeRefunded
	for _, event := range ctx.EventManager().Events() {
		typed, err := sdk.ParseTypedEvent(abciEvent(event))
		if err != nil {
			continue
		}
		switch e := typed.(type) {
		case *types.EventRecheckOrderEnded:
			ended = append(ended, e)
		case *types.EventVerificationFeeRefunded:
			refunded = append(refunded, e)
		}
	}
	return ended, refunded
}

// payArrears runs the arrears step of a block.
func (f *vfFixture) payArrears(t *testing.T, height uint64) []*types.EventVerificationFeeRefunded {
	t.Helper()
	return typedEventsOf[*types.EventVerificationFeeRefunded](t, sdk.UnwrapSDKContext(f.at(int64(height))), func(ctx sdk.Context) error {
		return f.keeper.v1PoolPayArrears(ctx, height, 16)
	})
}

func (f *vfFixture) pool(t *testing.T) (balance, arrears uint64) {
	t.Helper()
	_, balance, arrears, err := f.keeper.v1PoolLedger(f.ctx)
	require.NoError(t, err)
	return balance, arrears
}

// fillPool and fillFund put money into a module account and its ledger.
func (f *vfFixture) fillPool(t *testing.T, amount uint64) {
	t.Helper()
	ledger, balance, arrears, err := f.keeper.v1PoolLedger(f.ctx)
	require.NoError(t, err)
	require.NoError(t, f.keeper.v1SetPoolLedger(f.ctx, ledger, balance+amount, arrears))
	f.bank.fund(types.AuditPoolModuleName, int64(amount))
	f.total += int64(amount)
}

func (f *vfFixture) fillFund(amount uint64) {
	f.st.c2.securityFund += amount
	f.bank.fund(hubtypes.SecurityFundModuleName, int64(amount))
	f.total += int64(amount)
}

// emptyPool has the pool pay all but left to a Verifier.
func (f *vfFixture) emptyPool(t *testing.T, left uint64) {
	t.Helper()
	balance, _ := f.pool(t)
	require.NoError(t, f.keeper.v1PoolPayFees(f.at(50), f.taskID, bytes32(0x61),
		[]V1VerifierFee{{Verifier: f.verifiers[0], Beneficiary: f.verifiers[0], Gross: balance - left}}, 0, 50))
}

// requireBooks checks every ledger against its account and the rows against the
// genesis rules.
func (f *vfFixture) requireBooks(t *testing.T) {
	t.Helper()
	f.requireConserved(t)
	require.Equal(t, int64(f.st.c2.securityFund), f.securityFundBalance())
	f.requireGenesis(t)
}

func (f *vfFixture) requireGenesis(t *testing.T) types.GenesisState {
	t.Helper()
	genesis := types.GenesisState{}
	require.NoError(t, f.keeper.exportV1Genesis(f.ctx, &genesis))
	require.NoError(t, types.ValidateV1Genesis(genesis))
	recheck := types.GenesisState{}
	require.NoError(t, f.keeper.exportV1RecheckGenesis(f.ctx, &recheck))
	if recheck.Recheck != nil {
		require.NoError(t, types.ValidateRecheckGenesis(*recheck.Recheck))
	}
	genesis.Recheck = recheck.Recheck
	return genesis
}

func vfAmountOf(t *testing.T, row types.RecheckOrderState) uint64 {
	t.Helper()
	value, err := v1OptionalAmount(row.VerificationFeeRefund)
	require.NoError(t, err)
	return value
}

// requireRecheckEnd ends the recheck and checks what became of the Worker's
// earnings W and the verification fee V.
func (f *vfFixture) requireRecheckEnd(t *testing.T, conclusion types.AuditConclusionV1, refundsW, refundsV bool) {
	t.Helper()
	before, _ := f.sessionBalance(t)
	reserved := before + f.paid
	pool, _ := f.pool(t)
	ended, refunded := f.end(t, conclusion)
	want, fee := uint64(0), uint64(0)
	if refundsW {
		want += f.net
	}
	if refundsV {
		fee = f.fee
		want += fee
	}
	after, _ := f.sessionBalance(t)
	require.Equal(t, before+want, after)
	require.Equal(t, reserved, after+f.paid-want, "what the user paid in the end and got back is what was reserved")
	left, arrears := f.pool(t)
	require.Equal(t, pool-fee, left)
	require.Zero(t, arrears)

	row := f.row(t)
	require.Equal(t, fee, vfAmountOf(t, row))
	require.Equal(t, refundsV, row.VerificationFeeRefundStatus == vfPaid)
	require.Len(t, ended, 1)
	require.Equal(t, shared.NewAmount(f.net), ended[0].Amount)
	require.Equal(t, shared.NewAmount(fee), ended[0].VerificationFeeRefund)
	require.Equal(t, shared.NewAmount(0), ended[0].VerificationFeeRefundArrears)
	if refundsV {
		require.Equal(t, []*types.EventVerificationFeeRefunded{{
			TaskId: f.taskID, SessionId: refunded[0].SessionId, Amount: shared.NewAmount(fee), Source: vfFromPool, ToSessionBalance: true,
		}}, refunded)
	} else {
		require.Empty(t, refunded)
	}
	batch, _, _, err := f.keeper.v1RecheckBatch(f.ctx, row)
	require.NoError(t, err)
	if refundsW {
		require.Equal(t, rcOrderRefunded, row.Status)
		require.Equal(t, shared.NewAmount(0), batch.WorkerDue)
	} else {
		require.Equal(t, rcOrderReleased, row.Status)
		require.Equal(t, shared.NewAmount(f.net), batch.WorkerDue)
	}
	f.requireBooks(t)

	// The audit ends once, and ending the row again gives nothing more.
	require.Error(t, f.keeper.v1ApplyConclusion(f.at(int64(vfHeight)+1), f.taskKey, V1AuditOutcome{Conclusion: conclusion}))
	require.NoError(t, f.keeper.v1RecheckEndOrder(f.at(int64(vfHeight)+1), f.taskKey, row, row.Status))
	again, _ := f.sessionBalance(t)
	require.Equal(t, after, again)
	f.requireBooks(t)
}

// vfBothRules runs a case on an order of fee rule 3 and one of fee rule 5.
func vfBothRules(t *testing.T, run func(t *testing.T, f *vfFixture)) {
	t.Run("fee rule 3", func(t *testing.T) {
		f := newVFFixture(t)
		require.Equal(t, v1VerifyShare, f.fee)
		run(t, f)
	})
	t.Run("fee rule 5", func(t *testing.T) {
		five, _ := newFeeRule5Fixture(t, 10_000_000_000, 0)
		five.settleUnselected(t)
		f := five.recheck(t)
		require.Equal(t, uint64(2_000), f.fee)
		run(t, f)
	})
}

func TestRecheckedOrderThatPassesKeepsItsVerifyFee(t *testing.T) {
	vfBothRules(t, func(t *testing.T, f *vfFixture) { f.requireRecheckEnd(t, vfPassed, false, false) })
}

// Nobody could verify it: the Worker is paid, the user gets the fee back.
func TestRecheckedOrderThatStaysUnverifiedReturnsItsVerifyFee(t *testing.T) {
	vfBothRules(t, func(t *testing.T, f *vfFixture) { f.requireRecheckEnd(t, vfUnverified, false, true) })
}

func TestRecheckedOrderWithoutMaterialReturnsEverything(t *testing.T) {
	vfBothRules(t, func(t *testing.T, f *vfFixture) { f.requireRecheckEnd(t, vfUnavailable, true, true) })
}

// A speech order gives back what its settlement paid into the pool. The receipt
// counts milliseconds, the price work units: the fee is not derived again.
func TestRecheckedSpeechOrderReturnsWhatItsSettlementPaid(t *testing.T) {
	speech := newV1SpeechFixture(t, shared.TaskType_TASK_TYPE_SPEECH_GENERATION)
	speech.seedPriorReceipt(t, 0, types.RecommendedDefaultFloorTierAmount)
	speech.dispatch(t, 5)
	require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED,
		speech.speechBatch(t, 10, c6SpeechMs, types.BillingCheckStatusV1_BILLING_CHECK_STATUS_V1_VERIFIED, c6SpeechMs).Status)
	events := speech.drawWith(t, 10, types.RecommendedTier3AuditRateBps, false)
	funded := uint64(0)
	for _, event := range events {
		if typed, err := sdk.ParseTypedEvent(abciEvent(event)); err == nil {
			if e, ok := typed.(*types.EventAuditPoolFunded); ok {
				funded += mustAmount(e.VerifyShare)
			}
		}
	}
	gross := c6SpeechWorkUnits * v1Price / 1_000_000
	require.Equal(t, gross*2500/10_000, funded)
	f := speech.recheck(t)
	require.Equal(t, funded, f.fee)
	f.requireRecheckEnd(t, vfUnverified, false, true)
	require.Equal(t, funded, vfAmountOf(t, f.row(t)))
}

// An order without a fee: decided, nothing paid and nothing said.
func TestRecheckedOrderWithoutAVerifyFee(t *testing.T) {
	five, _ := newFeeRule5Fixture(t, v1Price, 0)
	budget, err := five.keeper.TaskBudget.Get(five.ctx, five.taskKey)
	require.NoError(t, err)
	budget.WorkerMax = shared.NewAmount(mustAmount(budget.WorkerMax) + mustAmount(budget.VerifyMax))
	budget.VerifyMax, budget.VerifyRatioBpsSnapshot = shared.NewAmount(0), 0
	require.NoError(t, five.keeper.TaskBudget.Set(five.ctx, five.taskKey, budget))
	five.settleUnselected(t)
	f := five.recheck(t)
	require.Zero(t, f.fee)
	before, _ := f.sessionBalance(t)
	ended, refunded := f.end(t, vfUnavailable)
	require.Empty(t, refunded)
	require.Equal(t, shared.NewAmount(0), ended[0].VerificationFeeRefund)
	after, _ := f.sessionBalance(t)
	require.Equal(t, before+f.net, after)
	require.Equal(t, vfPaid, f.row(t).VerificationFeeRefundStatus)
	require.NotNil(t, f.row(t).VerificationFeeRefund)
	f.requireBooks(t)
}

// ---- where the money comes from ---------------------------------------------------------

// The pool pays if it owes nothing and covers the whole fee, else the security fund if
// it covers the whole fee, else it is owed. No refund is split.
func TestVerifyFeeRefundIsPaidFromOneSource(t *testing.T) {
	for name, tc := range map[string]struct {
		pool, arrears, fund uint64
		source              types.VerificationFeeRefundSourceV1
	}{
		"the pool covers it":                  {pool: v1VerifyShare, fund: 1_000, source: vfFromPool},
		"the pool is one short":               {pool: v1VerifyShare - 1, fund: v1VerifyShare, source: vfFromFund},
		"the pool owes arrears":               {pool: 40, arrears: 700, fund: 1_000, source: vfFromFund},
		"both are one short":                  {pool: v1VerifyShare - 1, fund: v1VerifyShare - 1},
		"the pool owes and the fund is empty": {pool: 40, arrears: 700},
	} {
		t.Run(name, func(t *testing.T) {
			f := newVFFixture(t)
			f.emptyPool(t, tc.pool)
			if tc.arrears != 0 {
				require.NoError(t, f.keeper.v1PoolPayFees(f.at(51), f.taskID, bytes32(0x61),
					[]V1VerifierFee{{Verifier: f.verifiers[1], Beneficiary: f.verifiers[1], Gross: tc.arrears}}, 0, 51))
			}
			f.fillFund(tc.fund)
			before, _ := f.sessionBalance(t)
			ended, refunded := f.end(t, vfUnverified)
			after, _ := f.sessionBalance(t)
			pool, arrears := f.pool(t)
			row := f.row(t)
			require.Equal(t, rcOrderReleased, row.Status, "the earnings do not wait for the fee")
			require.Equal(t, f.fee, vfAmountOf(t, row))
			require.Equal(t, shared.NewAmount(f.fee), ended[0].VerificationFeeRefund)
			fund := tc.fund
			switch tc.source {
			case vfFromPool:
				require.Equal(t, tc.pool-f.fee, pool)
			case vfFromFund:
				fund -= f.fee
				require.Equal(t, tc.pool, pool)
			}
			require.Equal(t, fund, f.st.c2.securityFund)
			if tc.source != 0 {
				require.Equal(t, before+f.fee, after)
				require.Equal(t, tc.arrears, arrears)
				require.Equal(t, vfPaid, row.VerificationFeeRefundStatus)
				require.Zero(t, row.VerificationFeeArrearsSeq)
				require.Len(t, refunded, 1)
				require.Equal(t, tc.source, refunded[0].Source)
				require.Equal(t, shared.NewAmount(0), ended[0].VerificationFeeRefundArrears)
			} else {
				require.Equal(t, before, after)
				require.Equal(t, tc.arrears+f.fee, arrears)
				require.Equal(t, vfOwed, row.VerificationFeeRefundStatus)
				require.NotZero(t, row.VerificationFeeArrearsSeq)
				require.Empty(t, refunded)
				require.Equal(t, shared.NewAmount(f.fee), ended[0].VerificationFeeRefundArrears)
			}
			f.requireBooks(t)
		})
	}
}

// owed ends the recheck with nothing to pay the fee from.
func (f *vfFixture) owed(t *testing.T, conclusion types.AuditConclusionV1) types.VerifierArrearsState {
	t.Helper()
	f.emptyPool(t, 0)
	_, refunded := f.end(t, conclusion)
	require.Empty(t, refunded)
	row, err := f.keeper.V1.Arrears.Get(f.ctx, f.row(t).VerificationFeeArrearsSeq)
	require.NoError(t, err)
	require.Equal(t, types.ArrearsKindV1_ARREARS_KIND_V1_USER_REFUND, row.Kind)
	require.Equal(t, shared.NewAmount(f.fee), row.NetDue)
	require.Equal(t, shared.NewAmount(0), row.MaintDue)
	require.Empty(t, row.Verifier+row.Beneficiary)
	require.NotNil(t, row.RefundTarget)
	f.requireBooks(t)
	return row
}

// An owed fee is paid in the order of the queue it shares with the seats, once.
func TestOwedVerifyFeeIsPaidInItsTurn(t *testing.T) {
	f := newVFFixture(t)
	f.emptyPool(t, 0)
	seat := func(verifier string, gross uint64) {
		require.NoError(t, f.keeper.v1PoolPayFees(f.at(55), f.taskID, bytes32(0x61),
			[]V1VerifierFee{{Verifier: verifier, Beneficiary: verifier, Gross: gross}}, 0, 55))
	}
	seat(f.verifiers[1], 30)
	before, _ := f.sessionBalance(t)
	f.end(t, vfUnverified)
	seq := f.row(t).VerificationFeeArrearsSeq
	seat(f.verifiers[2], 5)
	_, arrears := f.pool(t)
	require.Equal(t, 30+f.fee+5, arrears)

	// Enough for the seat before it and one short of the fee: the seat behind waits.
	f.fillPool(t, 30+f.fee-1)
	require.Empty(t, f.payArrears(t, 70))
	require.Equal(t, uint64(30), f.st.earnings[f.verifiers[1]])
	require.Zero(t, f.st.earnings[f.verifiers[2]])
	balance, arrears := f.pool(t)
	require.Equal(t, f.fee-1, balance)
	require.Equal(t, f.fee+5, arrears)
	unpaid, _ := f.sessionBalance(t)
	require.Equal(t, before, unpaid)
	f.requireBooks(t)

	f.fillPool(t, 6)
	refunded := f.payArrears(t, 71)
	require.Len(t, refunded, 1)
	require.Equal(t, seq, refunded[0].ArrearsSeq)
	require.Equal(t, vfFromPool, refunded[0].Source)
	require.Equal(t, shared.NewAmount(f.fee), refunded[0].Amount)
	require.True(t, refunded[0].ToSessionBalance)
	require.Equal(t, uint64(5), f.st.earnings[f.verifiers[2]])
	paid, _ := f.sessionBalance(t)
	require.Equal(t, before+f.fee, paid)
	row := f.row(t)
	require.Equal(t, vfPaid, row.VerificationFeeRefundStatus)
	require.Equal(t, seq, row.VerificationFeeArrearsSeq, "it stays")
	f.requireBooks(t)

	f.fillPool(t, 1_000)
	require.Empty(t, f.payArrears(t, 72))
	again, _ := f.sessionBalance(t)
	require.Equal(t, paid, again)
}

// ---- where the money goes -----------------------------------------------------------------

func (f *vfFixture) close(t *testing.T, target *types.SessionRefundTargetV1) types.StreamState {
	t.Helper()
	balance, _ := f.sessionBalance(t)
	require.NoError(t, f.bank.move(v1ModuleAddr(types.EscrowModuleName), v1TestAddress(0x99), sdk.NewCoins(sdk.NewInt64Coin(v1TestDenom, int64(balance)))))
	rc := &rcFixture{v1C3Fixture: &v1C3Fixture{v1Fixture: f.v1Fixture}}
	_, stream := rc.closeSession(t, target, v1TestAddress(0x5c))
	return stream
}

// A closed session has no balance: the fee goes where the session refunds. Paid
// late, it still gets there after the order and the session were cleaned up.
func TestVerifyFeeRefundOfAClosedSession(t *testing.T) {
	account, note := v1TestAddress(0x5c), bytes32(0x5d)
	for name, target := range map[string]*types.SessionRefundTargetV1{
		"the owner":  nil,
		"an account": {Kind: types.SessionRefundKindV1_SESSION_REFUND_KIND_V1_ACCOUNT, Destination: &types.SessionRefundTargetV1_AccountAddress{AccountAddress: account}},
		"a note":     {Kind: types.SessionRefundKindV1_SESSION_REFUND_KIND_V1_SHIELD_NOTE, Destination: &types.SessionRefundTargetV1_NoteCommitment{NoteCommitment: note}},
	} {
		check := func(t *testing.T, f *vfFixture, stream types.StreamState, hook *mockShieldRefundHook, refunded []*types.EventVerificationFeeRefunded) {
			t.Helper()
			require.Len(t, refunded, 1)
			require.False(t, refunded[0].ToSessionBalance)
			require.Equal(t, stream.SessionId, refunded[0].SessionId)
			switch name {
			case "a note":
				require.Equal(t, int64(f.fee), f.bank.module(shared.ShieldPoolModuleName))
				require.Equal(t, []mockShieldRefundCall{{sessionID: stream.SessionId, refundOwnerBinding: note, amount: f.fee}}, hook.calls)
			case "an account":
				require.Equal(t, int64(f.fee), f.bank.balances[account])
			default:
				require.Equal(t, int64(f.fee), f.bank.balances[stream.OwnerUserAddress])
			}
			require.Equal(t, f.total, f.bank.total())
			require.NoError(t, f.keeper.EnsureAuditPoolCustodyInvariant(f.ctx, true))
			require.Equal(t, int64(f.st.c2.securityFund), f.securityFundBalance())
		}
		for _, source := range []string{"from the pool", "from the fund", "late", "late, after the cleanup"} {
			t.Run(name+"/"+source, func(t *testing.T) {
				f := newVFFixture(t)
				hook := &mockShieldRefundHook{}
				f.keeper.SetShieldRefundHook(hook)
				stream := f.close(t, target)
				switch source {
				case "from the fund":
					f.emptyPool(t, 0)
					f.fillFund(f.fee)
					fallthrough
				case "from the pool":
					_, refunded := f.end(t, vfUnverified)
					check(t, f, stream, hook, refunded)
					return
				}
				f.owed(t, vfUnverified)
				if source == "late, after the cleanup" {
					require.NoError(t, f.keeper.V1RC.Order.Remove(f.ctx, f.taskKey))
					require.NoError(t, f.keeper.TaskCore.Remove(f.ctx, f.taskKey))
					require.NoError(t, f.keeper.TaskSettlement.Remove(f.ctx, f.taskKey))
					sessionKey, err := sessionStoreKey(stream.SessionId)
					require.NoError(t, err)
					require.NoError(t, f.keeper.Stream.Remove(f.ctx, sessionKey))
				}
				f.fillPool(t, f.fee)
				check(t, f, stream, hook, f.payArrears(t, 70))
			})
		}
	}
}

// A session that closes between the end of the audit and the payment is paid at its
// target.
func TestOwedVerifyFeeOfASessionThatClosesMeanwhile(t *testing.T) {
	f := newVFFixture(t)
	f.owed(t, vfUnverified)
	stream := f.close(t, nil)
	f.fillPool(t, f.fee)
	refunded := f.payArrears(t, 70)
	require.Len(t, refunded, 1)
	require.False(t, refunded[0].ToSessionBalance)
	require.Equal(t, int64(f.fee), f.bank.balances[stream.OwnerUserAddress])
	f.requireBooks(t)
}

// A refund the note tree does not take is owed, not lost: the audit ends, the row
// goes to quarantine like any other that keeps failing, and is paid after it.
func TestVerifyFeeRefundThatFailsIsOwedAndRetried(t *testing.T) {
	f := newVFFixture(t)
	hook := &mockShieldRefundHook{}
	f.keeper.SetShieldRefundHook(fullNoteTree{hook})
	f.close(t, &types.SessionRefundTargetV1{Kind: types.SessionRefundKindV1_SESSION_REFUND_KIND_V1_SHIELD_NOTE,
		Destination: &types.SessionRefundTargetV1_NoteCommitment{NoteCommitment: bytes32(0x5d)}})
	pool, _ := f.pool(t)
	ended, refunded := f.end(t, vfUnverified)
	require.Empty(t, refunded)
	require.Equal(t, shared.NewAmount(f.fee), ended[0].VerificationFeeRefundArrears)
	row := f.row(t)
	require.Equal(t, rcOrderReleased, row.Status)
	require.Equal(t, vfOwed, row.VerificationFeeRefundStatus)
	balance, arrears := f.pool(t)
	require.Equal(t, pool, balance)
	require.Equal(t, f.fee, arrears)

	height := uint64(70)
	for i := uint32(0); i < types.V1QueueFailureQuarantineThreshold; i++ {
		require.Empty(t, f.payArrears(t, height))
		height++
	}
	held, err := f.keeper.V1.ArrearsQuarantine.Get(f.ctx, row.VerificationFeeArrearsSeq)
	require.NoError(t, err)
	require.Equal(t, types.ArrearsKindV1_ARREARS_KIND_V1_USER_REFUND, held.Kind)
	require.NotNil(t, held.RefundTarget)
	f.requireBooks(t)

	f.keeper.SetShieldRefundHook(hook)
	require.NoError(t, f.keeper.v1RetryQuarantinedArrears(f.at(int64(height)), held.Seq, height, true))
	refunded = f.payArrears(t, height)
	require.Len(t, refunded, 1)
	require.Equal(t, int64(f.fee), f.bank.module(shared.ShieldPoolModuleName))
	require.Equal(t, vfPaid, f.row(t).VerificationFeeRefundStatus)
	balance, arrears = f.pool(t)
	require.Equal(t, pool-f.fee, balance)
	require.Zero(t, arrears)
	f.requireBooks(t)
}

// ---- it does not depend on the earnings ------------------------------------------------------

// The earnings of an order wait while a pending penalty can take its batch back, or
// are gone with the batch. The fee is returned with the end of the audit either way.
func TestVerifyFeeDoesNotWaitForTheEarnings(t *testing.T) {
	f := newVFFixture(t)
	_, key, _, err := f.keeper.v1RecheckBatch(f.ctx, f.row(t))
	require.NoError(t, err)
	batch, err := f.keeper.WorkerBatch.Get(f.ctx, key)
	require.NoError(t, err)
	batch.Status = batchSettled
	require.NoError(t, f.keeper.WriteWorkerBatch(f.ctx, key, batch))
	const effect = uint64(77)
	require.NoError(t, f.keeper.V1C2.PendingEffect.Set(f.ctx, effect, types.PendingCheatEffectState{TriggerPeriod: key.K2()}))
	require.NoError(t, f.keeper.V1C2.WorkerPendingIdx.Set(f.ctx, collections.Join(key.K1(), effect)))

	before, _ := f.sessionBalance(t)
	ended, refunded := f.end(t, vfUnverified)
	require.Empty(t, ended)
	require.Len(t, refunded, 1)
	row := f.row(t)
	require.Equal(t, rcOrderReleaseWait, row.Status)
	require.Equal(t, vfPaid, row.VerificationFeeRefundStatus)
	after, _ := f.sessionBalance(t)
	require.Equal(t, before+f.fee, after)

	require.NoError(t, f.keeper.V1C2.WorkerPendingIdx.Remove(f.ctx, collections.Join(key.K1(), effect)))
	late := typedEventsOf[*types.EventRecheckOrderEnded](t, sdk.UnwrapSDKContext(f.at(80)), func(ctx sdk.Context) error {
		return f.keeper.v1RecheckReleaseWaiting(ctx, key, 80)
	})
	require.Len(t, late, 1)
	require.Equal(t, shared.NewAmount(f.fee), late[0].VerificationFeeRefund, "the event tells what was returned before it")
	require.Equal(t, rcOrderReleased, f.row(t).Status)
	again, _ := f.sessionBalance(t)
	require.Equal(t, after, again)
}

func TestVerifyFeeIsReturnedWhenTheEarningsWereForfeited(t *testing.T) {
	for _, conclusion := range []types.AuditConclusionV1{vfUnverified, vfUnavailable} {
		f := newVFFixture(t)
		_, key, _, err := f.keeper.v1RecheckBatch(f.ctx, f.row(t))
		require.NoError(t, err)
		batch, err := f.keeper.WorkerBatch.Get(f.ctx, key)
		require.NoError(t, err)
		_, err = f.keeper.v1RecheckForfeitHeld(f.ctx, &batch)
		require.NoError(t, err)
		require.NoError(t, f.keeper.WriteWorkerBatch(f.ctx, key, batch))
		before, _ := f.sessionBalance(t)
		_, refunded := f.end(t, conclusion)
		require.Len(t, refunded, 1)
		require.Equal(t, rcOrderForfeited, f.row(t).Status)
		after, _ := f.sessionBalance(t)
		require.Equal(t, before+f.fee, after)
		f.requireBooks(t)
	}
}

// A settlement that cannot be read does not keep the audit from ending.
func TestVerifyFeeThatCannotBeReadDoesNotStopTheAudit(t *testing.T) {
	f := newVFFixture(t)
	require.NoError(t, f.keeper.TaskSettlement.Remove(f.ctx, f.taskKey))
	ended, refunded := f.end(t, vfUnavailable)
	require.Len(t, ended, 1)
	require.Empty(t, refunded)
	row := f.row(t)
	require.Equal(t, rcOrderRefunded, row.Status)
	require.Zero(t, row.VerificationFeeRefundStatus)
	require.Nil(t, row.VerificationFeeRefund)
}

// The seats that voted are paid by the pool beside the refund.
func TestSeatsOfAnUnverifiedRecheckArePaidBesideTheRefund(t *testing.T) {
	f := newVFFixture(t)
	f.fillPool(t, 1_000)
	before, _ := f.sessionBalance(t)
	pool, _ := f.pool(t)
	f.end(t, vfUnverified, f.seatFees()[:1]...)
	after, _ := f.sessionBalance(t)
	require.Equal(t, before+f.fee, after)
	balance, arrears := f.pool(t)
	require.Equal(t, pool-f.fee-v1SeatGross, balance)
	require.Zero(t, arrears)
	require.Equal(t, v1SeatGross-v1SeatMaint, f.st.earnings[f.verifiers[0]])
	require.Zero(t, f.st.earnings[f.verifiers[1]])
	f.requireBooks(t)
}

// ---- genesis ----------------------------------------------------------------------------------

// An owed fee survives an export and an import, queued or quarantined, and is paid
// afterwards.
func TestOwedVerifyFeeGenesisRoundTrip(t *testing.T) {
	for _, quarantined := range []bool{false, true} {
		f := newVFFixture(t)
		row := f.owed(t, vfUnverified)
		if quarantined {
			ledger, balance, arrears, err := f.keeper.v1PoolLedger(f.ctx)
			require.NoError(t, err)
			require.NoError(t, f.keeper.v1QuarantineArrears(f.ctx, &ledger, row, f.fee, 65))
			require.NoError(t, f.keeper.v1SetPoolLedger(f.ctx, ledger, balance, arrears-f.fee))
		}
		genesis := f.requireGenesis(t)
		batch, _, _, err := f.keeper.v1RecheckBatch(f.ctx, f.row(t))
		require.NoError(t, err)
		genesis.WorkerBatches = []types.WorkerBatchState{batch}

		clear := func() {
			for _, step := range []func(context.Context, collections.Ranger[uint64]) error{f.keeper.V1.Arrears.Clear, f.keeper.V1.ArrearsQuarantine.Clear} {
				require.NoError(t, step(f.ctx, nil))
			}
			require.NoError(t, f.keeper.V1.ArrearsRetryDue.Clear(f.ctx, nil))
			(&rcFixture{v1C3Fixture: &v1C3Fixture{v1Fixture: f.v1Fixture}}).clearRecheck(t)
		}
		clear()
		require.ErrorContains(t, f.keeper.initV1RecheckGenesis(f.ctx, genesis), "has no arrears row")
		clear()
		require.NoError(t, f.keeper.initV1Genesis(f.ctx, genesis))
		require.NoError(t, f.keeper.initV1RecheckGenesis(f.ctx, genesis))
		again := f.requireGenesis(t)
		require.Equal(t, genesis.VerifierArrears, again.VerifierArrears)
		require.Equal(t, genesis.QuarantinedVerifierArrears, again.QuarantinedVerifierArrears)
		require.Equal(t, genesis.Recheck, again.Recheck)

		f.fillPool(t, f.fee)
		if quarantined {
			require.NoError(t, f.keeper.v1RetryQuarantinedArrears(f.at(70), row.Seq, 70, true))
		}
		before, _ := f.sessionBalance(t)
		require.Len(t, f.payArrears(t, 70), 1)
		after, _ := f.sessionBalance(t)
		require.Equal(t, before+f.fee, after)
		f.requireBooks(t)
	}
}
