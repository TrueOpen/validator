package keeper

import (
	"context"
	"testing"

	"cosmossdk.io/collections"
	abci "github.com/cometbft/cometbft/abci/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

func (f *v1C3Fixture) setMaxConcurrent(operator string, cap uint32) {
	row := f.c3.rows[operator]
	row.MaxConcurrentVerifications = cap
	f.c3.rows[operator] = row
}

func voidEventsIn(t *testing.T, events sdk.Events) []*types.EventV1PanelDrawRoundVoid {
	t.Helper()
	var out []*types.EventV1PanelDrawRoundVoid
	for _, event := range events {
		if event.Type != "task.v1.EventV1PanelDrawRoundVoid" {
			continue
		}
		parsed, err := sdk.ParseTypedEvent(abci.Event(event))
		require.NoError(t, err)
		out = append(out, parsed.(*types.EventV1PanelDrawRoundVoid))
	}
	return out
}

// Until a sampled task locks its audit material, it holds zero Verifier seats,
// zero draw-queue rows, zero open rounds, zero seat-wait deadlines and zero
// reference backlog; if the Worker never uploads material, it expires cleanly
// without ever occupying an independent seat.
func TestUncommittedMaterialHoldsNoSeatsAndNoBacklogUntilExpiry(t *testing.T) {
	f := &rcFixture{v1C3Fixture: newV1C3Fixture(t)}
	f.independentOnly(t)
	f.shortWindows(t)
	params, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	params.Verification.UploadWindowBlocks = 25
	params.Verification.AnchorLateWindowBlocks = 40
	params.Verification.Tier2AuditRateBps = types.BasisPointsMaximum
	params.Verification.Tier3AuditRateBps = types.BasisPointsMaximum
	require.NoError(t, f.keeper.Params.Set(f.ctx, params))
	f.v1Params = params

	verifiers := []string{c3Addr(0xb1), c3Addr(0xb2), c3Addr(0xb3), c3Addr(0xb4)}
	for _, v := range verifiers {
		f.addVerifier(t, v)
		f.setMaxConcurrent(v, 1)
	}
	for h := uint64(14); h <= 200; h++ {
		f.setBeacon(h, []string{"valcons-a", "valcons-b"}[h%2], bytes32(byte(h%251+1)))
	}

	f.origin = f.taskID
	f.dispatch(t, 5)
	for i := range 3 {
		f.cloneOrder(t, rcOrderID(i))
	}
	allTasks := append([][]byte{f.origin}, f.orders...)
	core, err := f.keeper.TaskCore.Get(f.ctx, f.origin2key())
	require.NoError(t, err)
	sessionKey, err := sessionStoreKey(core.SessionId)
	require.NoError(t, err)
	stream, err := f.keeper.ReadStream(f.ctx, sessionKey)
	require.NoError(t, err)
	prevStream := stream
	totalReserved := uint64(len(allTasks)) * v1Reserved
	stream.Balance, stream.FrozenTotal = shared.NewAmount(totalReserved), shared.NewAmount(totalReserved)
	stream.OpenPendingCount = uint32(len(allTasks))
	stream.NextExpectedSequence = uint64(len(allTasks) + 1)
	require.NoError(t, f.keeper.replaceStreamState(f.ctx, prevStream, stream))
	for i, id := range f.orders {
		seq := uint64(i + 2)
		c, err := f.keeper.TaskCore.Get(f.ctx, types.NewTaskKey(id))
		require.NoError(t, err)
		c.OrderSequence = seq
		require.NoError(t, f.keeper.TaskCore.Set(f.ctx, types.NewTaskKey(id), c))
		require.NoError(t, f.keeper.OrderSequence.Set(f.ctx, types.NewOrderSequenceStateKey(sessionKey, seq), types.OrderSequenceState{
			SessionId: c.SessionId, OrderSequence: seq, Status: types.OrderSequenceStatus_ORDER_SEQUENCE_STATUS_CONSUMED,
			TaskId: id, ConsumedHeight: 5,
		}))
		require.NoError(t, f.keeper.TaskBucketRef.Walk(f.ctx, nil, func(_ types.TaskBucketRefKeyTriple, ref types.TaskBucketRefState) (bool, error) {
			if string(ref.TaskId) == string(f.origin) {
				cloned := ref
				cloned.TaskId = id
				return false, f.keeper.TaskBucketRef.Set(f.ctx, types.NewTaskBucketRefKey(types.NewTaskKey(id), int32(cloned.BucketKind), cloned.BucketKey), cloned)
			}
			return false, nil
		}))
	}
	f.bank.fund(types.EscrowModuleName, int64(uint64(len(f.orders))*v1Reserved))
	f.total = f.bank.total()
	for i, id := range allTasks {
		f.on(id, func() {
			if i > 0 {
				f.verifiedReceipt(t, 10)
			} else {
				f.verifiedReceipt(t, 10)
			}
		})
	}
	f.on(f.origin, func() {
		f.drawWith(t, 10, types.BasisPointsMaximum, true)
	})
	for _, id := range allTasks {
		f.on(id, func() {
			require.True(t, f.meta(t).Sampled)
			panel := f.panel(t)
			require.Equal(t, types.V1PanelDrawRuleRounds, panel.DrawRule)
			require.Equal(t, stageAwaitingSeats, panel.Stage)
			require.Zero(t, panel.QueuedHeight)
			require.Zero(t, panel.NextDueHeight)
			require.Zero(t, panel.ReferenceArbDeadlineHeight)
			require.Zero(t, panel.ReferenceRequestedHeight)
			require.Empty(t, panel.PrimaryVerifiers)
		})
	}
	require.Zero(t, f.backlog(t).RefArbInflight)
	require.Equal(t, uint64(len(allTasks)), f.backlog(t).InflightPanels)

	pair := types.V1PanelPairID(f.modelID, c3Env)
	_, hasQueued, err := f.keeper.v1DrawQueueFirst(f.ctx, pair)
	require.NoError(t, err)
	require.False(t, hasQueued, "unlocked tasks must not enter the draw queue")
	hasRound, err := f.keeper.V1C3.DrawRound.Has(f.ctx, pair)
	require.NoError(t, err)
	require.False(t, hasRound, "no draw round opens before a task locks material")

	// Run all the way past upload + late window without submitting material:
	// at every block all four cap=1 independent Verifiers stay 100% free.
	sawLate := false
	for h := uint64(14); h <= 250; h++ {
		f.quietBlocks(t, h, h)
		for _, v := range verifiers {
			require.Zerof(t, f.inflight(t, v), "height %d verifier %s must hold 0 seats", h, v)
		}
		require.Zero(t, f.backlog(t).RefArbInflight)
		open := 0
		for _, id := range allTasks {
			f.on(id, func() {
				if f.hasPanel(t) {
					open++
					if lock, err := f.keeper.V1C2.MaterialLock.Get(f.ctx, f.taskKey); err == nil &&
						lock.Phase == types.V1MaterialPhaseV1_V1_MATERIAL_PHASE_V1_AWAITING_LATE {
						sawLate = true
					}
				}
			})
		}
		if open == 0 {
			break
		}
	}
	require.True(t, sawLate, "tasks pass through AWAITING_LATE before expiring")
	for _, id := range allTasks {
		f.on(id, func() {
			require.Equal(t, types.AuditConclusionV1_AUDIT_CONCLUSION_V1_WORKER_MATERIAL_EXPIRED, f.meta(t).Conclusion)
			require.False(t, f.hasPanel(t))
		})
	}
	f.on(f.origin, func() {
		f.requirePanelGone(t, verifiers...)
	})
}

// Independent Verifiers that were full when the order was dispatched (Idle=false
// in the task's pool snapshot) and become free later are drawn and seated in
// the next round once their slots free up.
func TestBusyIndependentVerifiersFreedAfterDispatchGetDrawnInNextRound(t *testing.T) {
	f := newV1C3Fixture(t)
	f.independentOnly(t)
	f.shortWindows(t)

	verifiers := []string{c3Addr(0xb1), c3Addr(0xb2), c3Addr(0xb3), c3Addr(0xb4)}
	for _, v := range verifiers {
		f.addVerifier(t, v)
		f.fill(t, v) // cap=1, inflight=1 at dispatch height 5!
	}

	require.NoError(t, f.keeper.v1AdmitDispatch(f.ctx, f.taskKey, f.worker, f.modelID, 5, 5, f.v1Params))
	f.dispatch(t, 5)

	// Confirm the pool snapshot recorded all 4 Verifiers with Idle=false.
	snap, found, err := f.keeper.v1LatestPoolSnapshot(f.ctx, f.modelID, c3Env)
	require.NoError(t, err)
	require.True(t, found)
	require.Len(t, snap.Entries, 4)
	for _, entry := range snap.Entries {
		require.False(t, entry.Idle, "all verifiers were busy at dispatch")
	}

	f.sample(t)
	f.compareLogprob()
	for h := uint64(15); h <= 120; h++ {
		f.setBeacon(h, []string{"valcons-a", "valcons-b"}[h%2], bytes32(byte(h%251+1)))
	}

	// Lock material at 15 while all 4 Verifiers are still full.
	require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, f.attest(t, 15, 0xa1, false))
	require.Equal(t, uint64(15), f.panel(t).QueuedHeight)

	// Block 15 opens round 1 (0 free entries); block 18 draws round 1 -> enters backlog, opens round 2 (anchor 18, still 0 free).
	f.quietBlocks(t, 15, 18)
	panel := f.panel(t)
	require.Equal(t, stageAwaitingSeats, panel.Stage)
	require.Equal(t, uint32(1), panel.DrawCount)
	require.Equal(t, uint64(18), panel.ReferenceRequestedHeight)
	require.Equal(t, uint64(1), f.backlog(t).RefArbInflight)

	// At height 19, three independent Verifiers finish their earlier audits and release their slots.
	for _, v := range verifiers[:3] {
		raw, err := f.keeper.addressCodec.StringToBytes(v)
		require.NoError(t, err)
		require.NoError(t, f.keeper.v1AddInflight(f.ctx, raw, -1))
		require.Zero(t, f.inflight(t, v))
	}

	// Round 2 (anchored at 18 before the slots freed) finishes at 21 without seating,
	// and opens round 3 at 21 listing the three newly free independent Verifiers!
	f.quietBlocks(t, 19, 21)
	require.Equal(t, stageAwaitingSeats, f.panel(t).Stage, "slots freed after round 2's anchor wait for round 3")
	pair := types.V1PanelPairID(f.modelID, c3Env)
	round3, err := f.keeper.V1C3.DrawRound.Get(f.ctx, pair)
	require.NoError(t, err)
	require.Equal(t, uint64(21), round3.AnchorHeight)
	require.Len(t, round3.Entries, 3)

	// Round 3 draws at 24: the queued task seats onto the 3 newly freed Verifiers,
	// with the 4th still-busy Verifier standing as substitute!
	f.quietBlocks(t, 22, 24)
	panel = f.panel(t)
	require.Equal(t, stageVerifying, panel.Stage)
	require.ElementsMatch(t, verifiers[:3], panel.PrimaryVerifiers)
	require.Equal(t, []string{verifiers[3]}, panel.BackupIndependentVerifiers)
	require.Zero(t, f.backlog(t).RefArbInflight, "backlog wait clears upon seating")
	require.Equal(t, uint64(15), panel.MaterialLockedHeight, "locked height matches the material lock")

	// Release the 4th verifier too before concluding so requirePanelGone sees all 4 at 0.
	raw4, err := f.keeper.addressCodec.StringToBytes(verifiers[3])
	require.NoError(t, err)
	require.NoError(t, f.keeper.v1AddInflight(f.ctx, raw4, -1))

	run := f.play(t, 25, seatPass, seatPass, seatHard)
	require.Zero(t, run.woken)
	require.Equal(t, concludedPass, f.meta(t).Conclusion)
	f.requirePanelGone(t, verifiers...)
	f.requireC2Conserved(t)
}

// Pure independent Verifier panels of 4, 5 and 6 entities without any reference
// Verifier seat, vote (majority and split-waking-4th-seat) and pay at most 3
// seats agreeing with the final verdict.
func TestFourToSixIndependentEntitiesSettleWithoutReferenceVerifiers(t *testing.T) {
	for _, total := range []int{4, 5, 6} {
		for _, tc := range []struct {
			name      string
			acts      []string
			want      types.AuditConclusionV1
			wantWoken int
			wantPaid  int
		}{
			{"unanimous_pass", []string{seatPass, seatPass, seatPass}, concludedPass, 0, 3},
			{"two_to_one_pass", []string{seatPass, seatHard, seatPass}, concludedPass, 0, 2},
			{"hard_and_gray_conclude_gray_without_fourth", []string{seatPass, seatHard, seatGray}, concludedGray, 0, 2},
			{"one_to_one_split_wakes_fourth_seat", []string{seatPass, seatHard, seatSilent, seatPass}, concludedPass, 1, 2},
			{"absent_wakes_fourth_seat_three_paid", []string{seatPass, seatPass, seatAbsent, seatPass}, concludedPass, 1, 3},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newV1C3Fixture(t)
				f.independentOnly(t)
				f.shortWindows(t)
				f.bank.fund(types.AuditPoolModuleName, 10_000)
				f.total = f.bank.total()
				require.NoError(t, f.keeper.V1.PoolLedger.Set(f.ctx, types.AuditPoolLedgerState{
					BalanceTotal: shared.NewAmount(10_000), ArrearsTotal: shared.NewAmount(0), NextSeq: 1, HeadSeq: 1,
				}))
				var verifiers []string
				for i := range total {
					v := c3Addr(0xb1 + byte(i))
					f.addVerifier(t, v)
					verifiers = append(verifiers, v)
				}
				require.NoError(t, f.keeper.v1AdmitDispatch(f.ctx, f.taskKey, f.worker, f.modelID, 5, 5, f.v1Params))
				f.sampleAndLock(t)
				panel := f.panel(t)
				require.False(t, panel.IsReferenceMajority)
				require.Empty(t, panel.BackupReferenceVerifier)
				require.Len(t, panel.PrimaryVerifiers, 3)

				run := f.play(t, 20, tc.acts...)
				require.Equal(t, tc.want, f.meta(t).Conclusion)
				require.Equal(t, tc.wantWoken, run.woken)
				paidVerifiers := 0
				for _, v := range verifiers {
					if f.st.earnings[v] > 0 {
						paidVerifiers++
						require.True(t, run.earns(v, tc.want), "paid verifier %s must agree with verdict", v)
					} else {
						require.False(t, run.earns(v, tc.want), "agreeing verifier %s must be paid", v)
					}
				}
				require.Equal(t, tc.wantPaid, paidVerifiers, "only seats agreeing with the verdict (at most 3) are paid")
				f.requirePanelGone(t, verifiers...)
				f.requireC2Conserved(t)
			})
		}
	}
}

// Transitive address linkage through a busy Verifier (Worker <-> V_busy <-> V_free)
// still links V_free to the Worker and keeps V_free off the Worker's panel.
func TestTransitiveWorkerLinkThroughBusyVerifierExcludesLinkedComponent(t *testing.T) {
	f := newV1C3Fixture(t)
	f.independentOnly(t)
	f.shortWindows(t)
	for tag := byte(0xb1); tag <= 0xb6; tag++ {
		f.addVerifier(t, c3Addr(tag))
	}
	busyBridge, linkedFree := c3Addr(0xb5), c3Addr(0xb6)
	// Worker shares funder f1 with busyBridge; busyBridge shares funder f2 with linkedFree.
	wRow := f.c3.rows[f.worker]
	wRow.BondFunderAddresses = []string{c3Addr(0xf1)}
	f.c3.rows[f.worker] = wRow
	bRow := f.c3.rows[busyBridge]
	bRow.BondFunderAddresses = []string{c3Addr(0xf1), c3Addr(0xf2)}
	f.c3.rows[busyBridge] = bRow
	lRow := f.c3.rows[linkedFree]
	lRow.BondFunderAddresses = []string{c3Addr(0xf2)}
	f.c3.rows[linkedFree] = lRow
	f.fill(t, busyBridge)

	require.NoError(t, f.keeper.v1AdmitDispatch(f.ctx, f.taskKey, f.worker, f.modelID, 5, 5, f.v1Params))
	f.sampleAndLock(t)
	panel := f.panel(t)
	require.NotContains(t, panel.PrimaryVerifiers, busyBridge)
	require.NotContains(t, panel.PrimaryVerifiers, linkedFree)
	require.NotContains(t, panel.BackupIndependentVerifiers, busyBridge)
	require.NotContains(t, panel.BackupIndependentVerifiers, linkedFree)
}

// Negative / edge requirement: when a billing-disputed order without a gateway
// attestation (slow receipt -> mandatory BILLING_PENDING draw) locks material
// but times out waiting for seats (NO_SEATS), the Worker receives 0 payment,
// incurs 0 faults/penalties, and once the billing hold expires the user is
// refunded 100% in full (including the verification fee share).
func TestNoSeatsTimeoutOnBillingPendingWithoutBuilderAttestationRefundsUserWithNoFault(t *testing.T) {
	f := newV1C3Fixture(t)
	f.independentOnly(t)
	f.shortWindows(t)
	params, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	params.Verification.BillingAttestMaxHoldBlocks = 40
	require.NoError(t, f.keeper.Params.Set(f.ctx, params))
	f.v1Params = params

	verifiers := []string{c3Addr(0xb1), c3Addr(0xb2), c3Addr(0xb3), c3Addr(0xb4)}
	for _, v := range verifiers {
		f.addVerifier(t, v)
		f.fill(t, v) // all 4 independent seats remain busy
	}
	for h := uint64(5); h <= 300; h++ {
		f.setBeacon(h, []string{"valcons-a", "valcons-b"}[h%2], bytes32(byte(h%251+1)))
	}

	f.seedPriorReceipt(t, 0, types.RecommendedDefaultFloorTierAmount)
	require.NoError(t, f.keeper.v1AdmitDispatch(f.ctx, f.taskKey, f.worker, f.modelID, 5, 5, f.v1Params))
	f.dispatch(t, 5)
	// Worker submits receipt directly without Task Builder attestation; slow window expires at 30.
	f.slowReceipt(t, 10)
	f.quietBlocks(t, 10, 29)
	f.drawWith(t, 30, types.RecommendedTier3AuditRateBps, false)

	meta := f.meta(t)
	require.True(t, meta.Sampled)
	require.Equal(t, types.AuditTriggerKindV1_AUDIT_TRIGGER_KIND_V1_BILLING_PENDING, meta.TriggerKind)
	require.False(t, meta.HasBuilderAttestation)
	f.compareLogprob()

	// Worker locks audit material at height 35.
	require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, f.attest(t, 35, 0xa1, false))
	deadline := 35 + f.v1Params.Verification.ReferenceWindowBlocks
	require.Equal(t, deadline, f.panel(t).NextDueHeight)

	var unresolved []*types.EventV1PanelUnresolved
	for h := uint64(35); h <= deadline; h++ {
		unresolved = append(unresolved, f.step(t, h)...)
	}
	require.Len(t, unresolved, 1)
	require.Equal(t, panelNoSeats, unresolved[0].Reason)
	require.Zero(t, unresolved[0].ValidVotes)

	meta = f.meta(t)
	require.Equal(t, concludedUnverified, meta.Conclusion)
	require.True(t, meta.SettlementHeldForBilling, "no gateway figure: settlement enters billing hold")
	require.Zero(t, f.backlog(t).RefArbInflight, "held panel leaves the seat-wait backlog")

	// Genesis validates cleanly while held, and subsequent blocks trigger zero PanelDue retries.
	exported := types.GenesisState{Params: f.v1Params}
	require.NoError(t, f.keeper.exportV1Genesis(f.ctx, &exported))
	require.NoError(t, types.ValidateV1Genesis(exported))
	require.NotNil(t, exported.V1Consequences)
	require.NotNil(t, exported.V1Consequences.V1Panel)
	require.NoError(t, types.ValidateV1C3Genesis(*exported.V1Consequences.V1Panel))

	expire := meta.HoldExpireHeight
	earningsBefore := len(f.st.earnings)
	for h := deadline + 1; h <= expire; h++ {
		require.Empty(t, f.step(t, h), "no duplicate unresolved events during billing hold")
	}

	meta = f.meta(t)
	require.False(t, meta.SettlementHeldForBilling)
	require.Zero(t, meta.SettledUnits)
	require.Equal(t, earningsBefore, len(f.st.earnings), "no Verifier or Worker earnings credited")

	settlement, err := f.keeper.ReadTaskSettlement(f.ctx, f.taskKey)
	require.NoError(t, err)
	require.Equal(t, shared.NewAmount(v1Reserved), settlement.RefundAmount, "user refunded 100% in full")
	require.Equal(t, shared.NewAmount(0), settlement.WorkerGross)
	require.Equal(t, shared.NewAmount(0), settlement.WorkerNet)
	balance, frozen := f.sessionBalance(t)
	require.Equal(t, v1Reserved, balance)
	require.Zero(t, frozen)

	// Zero faults, penalties or escalations on the Worker.
	workerKey, err := f.keeper.v1WorkerKey(f.worker)
	require.NoError(t, err)
	_, escActive, err := f.keeper.v1Escalation(f.ctx, workerKey)
	require.NoError(t, err)
	require.False(t, escActive)
	var cheatCount int
	require.NoError(t, f.keeper.V1C2.PendingEffect.Walk(f.ctx, nil, func(_ uint64, _ types.PendingCheatEffectState) (bool, error) {
		cheatCount++
		return false, nil
	}))
	require.Zero(t, cheatCount)

	// Release our synthetic inflight slots and verify all C3 stores are empty.
	for _, v := range verifiers {
		raw, err := f.keeper.addressCodec.StringToBytes(v)
		require.NoError(t, err)
		require.NoError(t, f.keeper.v1AddInflight(f.ctx, raw, -1))
	}
	f.requirePanelGone(t, verifiers...)
	f.requireC2Conserved(t)
}

// A round whose beacons degrade (only one proposer or none across max_vrf_wait_blocks)
// emits EventV1PanelDrawRoundVoid, draws zero panels, and immediately opens a
// new round that seats the panel once two distinct proposers produce beacons.
func TestDegradedRandomnessVoidsTheDrawRoundWithoutSeatingAndReopens(t *testing.T) {
	f := newV1C3Fixture(t)
	f.independentOnly(t)
	params, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	params.Verification.MaxVrfWaitBlocks = 6
	require.NoError(t, f.keeper.Params.Set(f.ctx, params))
	f.v1Params = params

	for tag := byte(0xb1); tag <= 0xb4; tag++ {
		f.addVerifier(t, c3Addr(tag))
	}
	f.dispatch(t, 5)
	f.sample(t)
	f.compareLogprob()
	require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, f.attest(t, 15, 0xa1, false))

	// Only one proposer ("valcons-a") produces beacons for round 1 (anchor 15, wait ends at 15+2+6 = 23).
	for h := uint64(17); h <= 23; h++ {
		f.setBeacon(h, "valcons-a", bytes32(byte(h)))
	}
	f.quietBlocks(t, 15, 22)
	require.Equal(t, stageAwaitingSeats, f.panel(t).Stage)
	require.Zero(t, f.panel(t).DrawCount)

	events := f.block(t, 23)
	voids := voidEventsIn(t, events)
	require.Len(t, voids, 1)
	require.Equal(t, uint64(15), voids[0].AnchorHeight)
	require.Equal(t, types.V1PanelDrawVoidReasonV1_V1_PANEL_DRAW_VOID_REASON_V1_RANDOMNESS_UNAVAILABLE, voids[0].Reason)
	require.Equal(t, stageAwaitingSeats, f.panel(t).Stage, "never draws on a degraded seed")
	require.Zero(t, f.panel(t).DrawCount)

	pair := types.V1PanelPairID(f.modelID, c3Env)
	reopened, err := f.keeper.V1C3.DrawRound.Get(f.ctx, pair)
	require.NoError(t, err)
	require.Equal(t, uint64(23), reopened.AnchorHeight)

	// Two distinct proposers produce beacons at 25 and 26 -> reopened round seats at 26.
	f.setBeacon(25, "valcons-a", bytes32(0x25))
	f.setBeacon(26, "valcons-b", bytes32(0x26))
	f.quietBlocks(t, 24, 26)
	require.Equal(t, stageVerifying, f.panel(t).Stage)
	require.Equal(t, uint32(1), f.panel(t).DrawCount)
}

// Who may sit: (1) a Verifier joining after the task's draw anchor
// snapshot cannot sit on its panel even if present when the round opens; (2) a
// Verifier that was full at the round's anchor height A and frees its slot at
// A+1 cannot take a primary seat in round A.
func TestPostAnchorVerifierAndPostRoundFreeSlotCannotEnterPanel(t *testing.T) {
	f := newV1C3Fixture(t)
	f.independentOnly(t)
	for tag := byte(0xb1); tag <= 0xb4; tag++ {
		f.addVerifier(t, c3Addr(tag))
	}
	busyAtRoundOpen := c3Addr(0xb4)
	f.fill(t, busyAtRoundOpen)

	f.dispatch(t, 5)
	f.sample(t) // anchor 10, drawn 13
	f.compareLogprob()

	// Late Verifier joins at height 14 (after anchor 10, before lock 15) and forces a newer pool snapshot.
	lateVerifier := c3Addr(0xb9)
	f.addVerifier(t, lateVerifier)
	require.NoError(t, f.keeper.v1RefreshPoolSnapshot(f.ctx, f.modelID, c3Env, f.v1Params, 14+types.V1PoolSnapshotIntervalBlocks))

	lockH := uint64(15 + types.V1PoolSnapshotIntervalBlocks)
	require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, f.attest(t, lockH, 0xa1, false))
	// Block lockH opens the round: lateVerifier IS in round.Entries, busyAtRoundOpen is NOT.
	f.quietBlocks(t, lockH, lockH)
	pair := types.V1PanelPairID(f.modelID, c3Env)
	round, err := f.keeper.V1C3.DrawRound.Get(f.ctx, pair)
	require.NoError(t, err)
	var inRound []string
	for _, e := range round.Entries {
		inRound = append(inRound, e.OperatorAddress)
	}
	require.Contains(t, inRound, lateVerifier)
	require.NotContains(t, inRound, busyAtRoundOpen)

	// busyAtRoundOpen frees its slot at lockH+1 (after the round opened!).
	rawBusy, err := f.keeper.addressCodec.StringToBytes(busyAtRoundOpen)
	require.NoError(t, err)
	require.NoError(t, f.keeper.v1AddInflight(f.ctx, rawBusy, -1))

	f.setBeacon(lockH+2, "valcons-a", bytes32(0x31))
	f.setBeacon(lockH+3, "valcons-b", bytes32(0x32))
	f.quietBlocks(t, lockH+1, lockH+3)

	panel := f.panel(t)
	require.Equal(t, stageVerifying, panel.Stage)
	require.ElementsMatch(t, []string{c3Addr(0xb1), c3Addr(0xb2), c3Addr(0xb3)}, panel.PrimaryVerifiers,
		"neither the post-anchor Verifier nor the Verifier freed after round anchor A may take a primary seat")
	require.NotContains(t, panel.BackupIndependentVerifiers, lateVerifier,
		"post-anchor Verifier cannot even stand as a substitute")
}

// Resume cursor rotation and mixed transition fairness: when legacy draw_rule=0
// tasks and round-drawn draw_rule=1 tasks coexist in the same blocks, both
// queues share V1PanelAssignPerBlock without starving each other across even
// and odd heights, and remaining draw_rule=1 tasks rotate cleanly in the next
// round.
func TestRoundRotationCursorAndMixedTransitionFairness(t *testing.T) {
	f := &rcFixture{v1C3Fixture: newV1C3Fixture(t)}
	f.independentOnly(t)
	for tag := byte(0xb1); tag <= 0xb8; tag++ {
		f.addVerifier(t, c3Addr(tag))
		f.setMaxConcurrent(c3Addr(tag), 100)
	}
	f.references(t, 3)
	for ref := byte(0xe1); ref <= 0xe3; ref++ {
		row := f.c3.rows[c3Addr(ref)]
		row.MaxConcurrentVerifications = 100
		f.c3.rows[c3Addr(ref)] = row
	}
	for h := uint64(14); h <= 60; h++ {
		f.setBeacon(h, []string{"valcons-a", "valcons-b"}[h%2], bytes32(byte(h%251+1)))
	}

	f.origin = f.taskID
	f.dispatch(t, 5)
	const legacyCount = 20
	const roundCount = 40
	for i := range legacyCount + roundCount {
		id := rcOrderID(i)
		id[1] = byte(i >> 8)
		f.cloneOrder(t, id)
	}

	// Stage 20 legacy (draw_rule=0, waiting in AssignQueue) and 40 round-drawn (draw_rule=1, locked at 15) tasks.
	for i, id := range f.orders {
		f.on(id, func() {
			meta := f.meta(t)
			meta.Sampled, meta.AnchorHeight, meta.DrawHeight, meta.DrawSeed = true, 5, 13, c3Seed(i)
			require.NoError(t, f.keeper.V1.AuditMeta.Set(f.ctx, f.taskKey, meta))
			_, err := f.keeper.v1OpenMaterialWindow(f.at(13), meta, v1PanelHooks{k: f.keeper})
			require.NoError(t, err)
			if i < legacyCount {
				// Simulate a task whose frozen params still had ForceReferenceMajority=true.
				p := types.V1PanelAssignmentState{
					TaskId: v1CloneBytes(id), RequiredEnvClassId: c3Env, Worker: f.worker, ModelId: v1CloneBytes(f.modelID),
					Stage: stageAwaitingSeats, SampledHeight: 18, DrawRule: types.V1PanelDrawRuleSampled,
					Judge: &types.V1JudgeSnapshotV1{},
				}
				require.NoError(t, f.keeper.V1C3.AssignQueue.Set(f.ctx, types.NewV1PanelQueueKey(p)))
				require.NoError(t, f.keeper.v1SavePanel(f.ctx, p, 0))
			} else {
				require.NoError(t, f.keeper.v1PanelOnSampled(f.at(13), meta))
				require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, f.attest(t, 15, 0xa1, false))
			}
		})
	}

	// Block 15 opens the draw round for the 40 round-drawn tasks (legacy tasks have SampledHeight=18 so aren't due until 18).
	f.quietBlocks(t, 15, 17)
	// At block 18, BOTH 20 legacy tasks in AssignQueue AND 40 round tasks in DrawRound compete for V1PanelAssignPerBlock (32)!
	f.quietBlocks(t, 18, 18)

	countSeated := func(from, to int) int {
		n := 0
		for i := from; i < to; i++ {
			f.on(f.orders[i], func() {
				if f.panel(t).Stage != stageAwaitingSeats {
					n++
				}
			})
		}
		return n
	}
	legacySeated := countSeated(0, legacyCount)
	roundSeated := countSeated(legacyCount, legacyCount+roundCount)
	require.Equal(t, types.V1PanelAssignPerBlock, legacySeated+roundSeated, "shared block budget of 32 draws is respected")
	require.Equal(t, 16, legacySeated, "neither queue starves the other")
	require.Equal(t, 16, roundSeated, "neither queue starves the other")

	// Check that the reopened round at 18 recorded ResumeAfter* pointing to the 16th round task!
	pair := types.V1PanelPairID(f.modelID, c3Env)
	nextRound, err := f.keeper.V1C3.DrawRound.Get(f.ctx, pair)
	require.NoError(t, err)
	require.Equal(t, uint64(18), nextRound.AnchorHeight)
	require.Equal(t, uint64(15), nextRound.ResumeAfterQueuedHeight)
	require.Len(t, nextRound.ResumeAfterTaskId, types.Hash32Len)

	// Remaining 4 legacy tasks seat at 19; remaining 24 round tasks seat at 21!
	f.quietBlocks(t, 19, 21)
	require.Equal(t, legacyCount, countSeated(0, legacyCount))
	require.Equal(t, roundCount, countSeated(legacyCount, legacyCount+roundCount))
	hasRound, err := f.keeper.V1C3.DrawRound.Has(f.ctx, pair)
	require.NoError(t, err)
	require.False(t, hasRound, "round closes once the draw queue drains")
}

// A step-sampled task drawn in rounds locks material at 15, seats at 18
// (anchoring its step seed at 18 while keeping MaterialLockedHeight=15), and
// draws its step seed from beacons at 20 and 21.
func TestStepSampledRoundPanelDrawsStepSeedFromSeatingHeight(t *testing.T) {
	f := newV1C3Fixture(t)
	cf1StepSampled(f)
	f.independentOnly(t)
	for tag := byte(0xb1); tag <= 0xb4; tag++ {
		f.addVerifier(t, c3Addr(tag))
	}
	require.NoError(t, f.keeper.v1AdmitDispatch(f.ctx, f.taskKey, f.worker, f.modelID, 5, 5, f.v1Params))
	f.dispatch(t, 5)
	f.sample(t)
	require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, f.attest(t, 15, 0xa1, false))
	f.drawRound(t, 15)

	panel := f.panel(t)
	require.Equal(t, types.V1PanelStageV1_V1_PANEL_STAGE_V1_AWAITING_MATERIAL, panel.Stage)
	require.Equal(t, uint64(15), panel.MaterialLockedHeight)
	require.Equal(t, uint64(18), panel.StepSeedHeight)
	require.Empty(t, panel.StepSeed)

	f.setBeacon(20, "valcons-a", bytes32(0x20))
	f.setBeacon(21, "valcons-b", bytes32(0x21))
	f.quietBlocks(t, 19, 21)
	panel = f.panel(t)
	require.Equal(t, stageVerifying, panel.Stage)
	require.Len(t, panel.StepSeed, types.Hash32Len)
}

// Genesis round-trip, waiting-round voiding after import, and negative validation
// checks for DrawRule and DrawRounds.
func TestGenesisRoundTripAndValidationForDrawRounds(t *testing.T) {
	f := &rcFixture{v1C3Fixture: newV1C3Fixture(t)}
	f.independentOnly(t)
	params, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	params.Verification.MaxVrfWaitBlocks = 4
	require.NoError(t, f.keeper.Params.Set(f.ctx, params))
	f.v1Params = params

	for tag := byte(0xb1); tag <= 0xb4; tag++ {
		f.addVerifier(t, c3Addr(tag))
	}
	f.origin = f.taskID
	f.dispatch(t, 5)
	f.cloneOrder(t, rcOrderID(0))

	// Origin locks material at 15 (queued + open DrawRound at 15); clone stays unqueued (Unseated only).
	f.on(f.origin, func() {
		f.sample(t)
		f.compareLogprob()
		require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, f.attest(t, 15, 0xa1, false))
	})
	f.on(f.orders[0], func() {
		meta := f.meta(t)
		meta.Sampled, meta.AnchorHeight, meta.DrawHeight, meta.DrawSeed = true, 10, 13, c3Seed(2)
		require.NoError(t, f.keeper.V1.AuditMeta.Set(f.ctx, f.taskKey, meta))
		_, err := f.keeper.v1OpenMaterialWindow(f.at(13), meta, v1PanelHooks{k: f.keeper})
		require.NoError(t, err)
		require.NoError(t, f.keeper.v1PanelOnSampled(f.at(13), meta))
	})
	f.on(f.origin, func() { f.quietBlocks(t, 15, 16) })

	var exported types.GenesisState
	require.NoError(t, f.keeper.exportV1C3Genesis(f.ctx, &exported))
	require.NotNil(t, exported.V1Consequences)
	c3Gen := *exported.V1Consequences.V1Panel
	require.Len(t, c3Gen.DrawRounds, 1)
	require.NoError(t, types.ValidateV1C3Genesis(c3Gen))

	// Import into a fresh fixture at block height 17 (stateHeight = 16 >= AnchorHeight 15).
	g := newV1C3Fixture(t)
	g.independentOnly(t)
	require.NoError(t, g.keeper.V1C3.EnvClass.Clear(g.ctx, nil))
	require.NoError(t, g.keeper.V1C3.EnvPool.Clear(g.ctx, nil))
	require.NoError(t, g.keeper.V1C3.TaskEnv.Clear(g.ctx, nil))
	require.NoError(t, g.keeper.V1C3.PoolSnapshot.Clear(g.ctx, nil))
	require.NoError(t, g.keeper.initV1C3Genesis(g.at(17), exported))

	var again types.GenesisState
	require.NoError(t, g.keeper.exportV1C3Genesis(g.ctx, &again))
	require.Equal(t, exported.V1Consequences.V1Panel, again.V1Consequences.V1Panel)

	// Verify Unseated has both tasks and DrawQueue has only the locked origin task.
	pair := types.V1PanelPairID(f.modelID, c3Env)
	hasOriginDraw, err := g.keeper.V1C3.DrawQueue.Has(g.ctx, collections.Join3(pair, uint64(15), types.Hash32Key(f.origin)))
	require.NoError(t, err)
	require.True(t, hasOriginDraw)
	hasCloneUnseated, err := g.keeper.V1C3.Unseated.Has(g.ctx, collections.Join3(pair, uint64(13), types.Hash32Key(f.orders[0])))
	require.NoError(t, err)
	require.True(t, hasCloneUnseated)

	// Negative ValidateV1C3Genesis cases.
	badRule := c3Gen
	badRule.Panels = append([]types.V1PanelAssignmentState(nil), c3Gen.Panels...)
	badRule.Panels[0].DrawRule = 2
	require.ErrorContains(t, types.ValidateV1C3Genesis(badRule), "draw_rule")

	badSampled := c3Gen
	badSampled.Panels = append([]types.V1PanelAssignmentState(nil), c3Gen.Panels...)
	for i := range badSampled.Panels {
		if badSampled.Panels[i].QueuedHeight != 0 {
			badSampled.Panels[i].DrawRule = types.V1PanelDrawRuleSampled
		}
	}
	require.ErrorContains(t, types.ValidateV1C3Genesis(badSampled), "round draw fields")

	orphanRound := c3Gen
	orphanRound.Panels = nil
	require.ErrorContains(t, types.ValidateV1C3Genesis(orphanRound), "no queued panel")

	// Negative initV1C3Genesis: AnchorHeight > stateHeight, and draw_rule=1 under ForceReferenceMajority=true.
	h := newV1C3Fixture(t)
	h.independentOnly(t)
	require.ErrorContains(t, h.keeper.initV1C3Genesis(h.at(15), exported), "exceeds genesis state height")

	refChain := newV1C3Fixture(t) // ForceReferenceMajority = true!
	refChain.dispatch(t, 5)
	single := exported
	single.Params = refChain.v1Params
	singlePanel := *exported.V1Consequences.V1Panel
	singlePanel.Panels = []types.V1PanelAssignmentState{{
		TaskId: f.origin, ModelId: f.modelID, RequiredEnvClassId: c3Env, Worker: f.worker,
		Stage: stageAwaitingSeats, SampledHeight: 13, DrawRule: types.V1PanelDrawRuleRounds,
	}}
	singlePanel.DrawRounds = nil
	singleConseq := *exported.V1Consequences
	singleConseq.V1Panel = &singlePanel
	single.V1Consequences = &singleConseq
	require.ErrorContains(t, refChain.keeper.initV1C3Genesis(refChain.at(20), single), "force_reference_majority")
}

// Query/V1PanelDrawRound contract check.
func TestV1PanelDrawRoundQueryContract(t *testing.T) {
	f := newV1C3Fixture(t)
	f.independentOnly(t)
	for tag := byte(0xb1); tag <= 0xb4; tag++ {
		f.addVerifier(t, c3Addr(tag))
	}
	q := &queryServer{k: f.keeper}

	_, err := q.V1PanelDrawRound(f.ctx, nil)
	require.Equal(t, codes.InvalidArgument, status.Code(err))
	_, err = q.V1PanelDrawRound(f.ctx, &types.QueryV1PanelDrawRoundRequest{ModelId: []byte{1}, EnvClassId: c3Env})
	require.Equal(t, codes.InvalidArgument, status.Code(err))
	_, err = q.V1PanelDrawRound(f.ctx, &types.QueryV1PanelDrawRoundRequest{ModelId: f.modelID, EnvClassId: ""})
	require.Equal(t, codes.InvalidArgument, status.Code(err))

	resp, err := q.V1PanelDrawRound(f.at(10), &types.QueryV1PanelDrawRoundRequest{ModelId: f.modelID, EnvClassId: c3Env})
	require.NoError(t, err)
	require.False(t, resp.Found)
	require.Equal(t, uint64(10), resp.Height)

	f.dispatch(t, 5)
	f.sample(t)
	f.compareLogprob()
	require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, f.attest(t, 15, 0xa1, false))
	f.quietBlocks(t, 15, 15)

	resp, err = q.V1PanelDrawRound(f.at(16), &types.QueryV1PanelDrawRoundRequest{ModelId: f.modelID, EnvClassId: c3Env})
	require.NoError(t, err)
	require.True(t, resp.Found)
	require.Equal(t, uint64(15), resp.Round.AnchorHeight)
	require.Equal(t, c3Env, resp.Round.EnvClassId)
	require.Len(t, resp.Round.Entries, 4)

	f.setBeacon(17, "valcons-a", bytes32(0x17))
	f.setBeacon(18, "valcons-b", bytes32(0x18))
	f.quietBlocks(t, 16, 18)

	resp, err = q.V1PanelDrawRound(f.at(18), &types.QueryV1PanelDrawRoundRequest{ModelId: f.modelID, EnvClassId: c3Env})
	require.NoError(t, err)
	require.False(t, resp.Found, "round is removed once the last queued panel is seated")
}

// v1RunDrawRounds runs the rounds step on its own when tests invoke it
// directly.
func (k Keeper) v1RunDrawRounds(ctx context.Context, height uint64, draws *int) error {
	drawing, params, err := k.v1PrepareDrawRounds(ctx, height)
	if err != nil || len(drawing) == 0 {
		return err
	}
	cursor, reads := 0, 0
	for {
		progressed, err := k.v1DrawRoundStep(ctx, drawing, &cursor, &reads, draws, height)
		if err != nil {
			return err
		}
		if !progressed {
			break
		}
	}
	return k.v1FinishDrawRounds(ctx, drawing, params, height)
}
