package keeper

import (
	"bytes"
	"fmt"
	"testing"

	"github.com/TrueOpen/wire/dispatch"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

func (f *dispatchFixture) challengeDraw(entry *types.DispatchEntryV1, roster *types.DispatchRosterV1) error {
	_, err := NewMsgServerImpl(f.keeper).ChallengeDispatchDraw(f.ctx, &types.MsgChallengeDispatchDraw{TaskId: entry.Record.TaskId, Roster: roster, ChallengerAddress: f.owner})
	return err
}

// Being paid without emission does not excuse an order that does not follow the draw:
// whatever its basis, it can be challenged. Only the gateway answers for it.
func TestEveryOrderAnswersForItsDraw(t *testing.T) {
	for _, kind := range []types.DispatchBasisKindV1{basisDrawn, basisRenewal, basisCommercial, types.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_UNSPECIFIED} {
		for _, honest := range []bool{true, false} {
			t.Run(fmt.Sprint(kind, " honest=", honest), func(t *testing.T) {
				f, _ := newFeeRule5DispatchFixture(t)
				entry := f.entry(t, f.feeRule5Order(t, 0, 0), f.hub.builders[0])
				delta := uint64(1) // a wrong weight in the roster
				if honest {
					delta = 0
				}
				roster := f.committedRoster(t, entry, delta)
				_, err := f.recordEntry(entry)
				require.NoError(t, err)
				key := types.NewTaskKey(entry.Record.TaskId)
				basis, err := f.keeper.Econ.DispatchBasis.Get(f.ctx, key)
				require.NoError(t, err)
				basis.Kind = kind
				if kind == types.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_UNSPECIFIED {
					require.NoError(t, f.keeper.Econ.DispatchBasis.Remove(f.ctx, key))
				} else {
					require.NoError(t, f.keeper.Econ.DispatchBasis.Set(f.ctx, key, basis))
				}
				f.requireDrawChallenge(t, entry, roster, !honest)
			})
		}
	}
}

// requireDrawChallenge challenges the draw. An upheld challenge leaves the budget and
// the Worker alone.
func (f *dispatchFixture) requireDrawChallenge(t *testing.T, entry *types.DispatchEntryV1, roster *types.DispatchRosterV1, upheld bool) {
	t.Helper()
	budget, err := f.keeper.TaskBudget.Get(f.ctx, entry.Record.TaskId)
	require.NoError(t, err)
	err = f.challengeDraw(entry, roster)
	if !upheld {
		require.ErrorContains(t, err, "follows the frozen pool order")
		return
	}
	require.NoError(t, err)
	after, err := f.keeper.TaskBudget.Get(f.ctx, entry.Record.TaskId)
	require.NoError(t, err)
	require.Equal(t, budget, after)
	require.Empty(t, f.hub.roleFaults)
}

// A gateway that puts its own Worker first is recorded as commercial and loses the
// challenge.
func TestAssignedWorkerIsChallenged(t *testing.T) {
	for _, assigned := range []bool{false, true} {
		t.Run(fmt.Sprint("assigned=", assigned), func(t *testing.T) {
			f, _ := newFeeRule5DispatchFixture(t)
			entry := f.entry(t, f.feeRule5Order(t, 0, 0), f.hub.builders[0])
			rank, other := f.twoMemberPool(t, entry)
			want := basisDrawn
			if assigned {
				rank, want = other, basisCommercial
			}
			entry.WinnerTicket.Rank, entry.Record.Rounds[0].Attempts[0].Rank = rank, rank
			roster := f.committedRoster(t, entry, 0)
			result, err := f.recordEntry(entry)
			require.NoError(t, err)
			require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, result.Status)
			require.Equal(t, want, basisKind(t, f.keeper, f.ctx, entry.Record.TaskId))
			f.requireDrawChallenge(t, entry, roster, assigned)
		})
	}
}

// A timeout says nothing about a member unless the draw put it there to be asked.
func TestTimeoutOffTheDrawCountsForNobody(t *testing.T) {
	for _, offDraw := range []bool{false, true} {
		t.Run(fmt.Sprint("offDraw=", offDraw), func(t *testing.T) {
			f, _ := newFeeRule5DispatchFixture(t)
			entry := f.entry(t, f.feeRule5Order(t, 0, 0), f.hub.builders[0])
			worker, other := f.twoMemberPool(t, entry)
			for sequence := uint64(1); worker != 1; sequence++ {
				// The draw put the Worker first. Record the order and try the next one.
				require.Less(t, sequence, uint64(20))
				f.hub.extraMembers, f.hub.pool.ActiveCount = nil, 1
				_, err := f.recordEntry(entry)
				require.NoError(t, err)
				entry = f.entry(t, f.feeRule5Order(t, sequence, 0), f.hub.builders[0])
				worker, other = f.twoMemberPool(t, entry)
			}
			accepted := entry.Record.Rounds[0].Attempts[0]
			named := *accepted
			named.Member = &types.CandidateMemberRefV1{CandidatePoolSnapshotId: accepted.Member.CandidatePoolSnapshotId, Slot: 0, SlotVersion: 1, OperatorAddress: f.hub.builders[2]}
			named.Outcome, named.TimeoutTierOrZero = types.DispatchAttemptOutcomeV1_DISPATCH_ATTEMPT_OUTCOME_V1_TIMEOUT, 1
			named.DispatchTicketHash, named.Rank = bytes32(0x94), other
			want := hubtypes.DispatchAttemptRejected
			if offDraw {
				worker, want = 2, hubtypes.DispatchAttemptUncounted
			}
			entry.Record.Rounds[0].Attempts = []*types.DispatchAttemptV1{&named, accepted}
			entry.WinnerTicket.Rank, accepted.Rank = worker, worker
			f.resignEntry(t, entry)
			f.hub.attemptFacts = nil
			result, err := f.recordEntry(entry)
			require.NoError(t, err)
			require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, result.Status, result.String())
			require.Len(t, f.hub.attemptFacts, 1)
			require.Equal(t, []hubtypes.DispatchAttemptFact{
				{Operator: f.hub.builders[2], Count: want}, {Operator: f.worker, Count: hubtypes.DispatchAttemptAccepted},
			}, f.hub.attemptFacts[0].Attempts)
		})
	}
}

// A gateway that did not promote the last winner, because it was busy, drew without
// favor: DRAWN, and no fault. A promotion the chain does not allow stays one.
func TestUnclaimedStickyIsNoFault(t *testing.T) {
	record := types.DispatchRecordState{StickySnapshot: &types.DispatchStickySnapshotV1{XLastRecordWinner: &types.DispatchStickySnapshotV1_LastRecordWinner{LastRecordWinner: "w"}}}
	require.Empty(t, withoutUnclaimedSticky(record).StickySnapshot.GetLastRecordWinner())
	require.Equal(t, "w", record.StickySnapshot.GetLastRecordWinner(), "the stored record is not changed")
	record.StickyApplied = true
	require.Equal(t, "w", withoutUnclaimedSticky(record).StickySnapshot.GetLastRecordWinner())
}

// The last winner was asked first and did not take the order. Its limits were lowered
// between the draw and the record: no fault. A member put at another place than the
// claimed order gives it stays one, and so does a claim that names nobody.
func TestClaimedStickyOutlivesLoweredLimits(t *testing.T) {
	pool := make([]dispatch.RosterMember, 4)
	for i := range pool {
		pool[i] = dispatch.RosterMember{Slot: uint32(i), SlotVersion: 1, OperatorAddress: fmt.Sprintf("op%d", i), CandidateWeight: uint64(i + 1)}
	}
	params := types.DefaultTaskParams()
	params.Dispatch.StickyWindowBlocks, params.Dispatch.StickyMaxOrders = 10, 5
	order, _, err := dispatchExpectedOrder("chain", types.DispatchRecordState{VrfOutput: bytes32(0x21), StickySnapshot: &types.DispatchStickySnapshotV1{}}, pool, pool, dispatchClasses{}, params, 2)
	require.NoError(t, err)
	ref := func(slot uint32) *types.CandidateMemberRefV1 {
		return &types.CandidateMemberRefV1{Slot: slot, SlotVersion: 1, OperatorAddress: pool[slot].OperatorAddress}
	}
	last, next := order[2], order[0]
	claimed := func(second uint32) types.DispatchRecordState {
		return types.DispatchRecordState{
			VrfOutput: bytes32(0x21), EarliestSubmitHeight: 108, StickyApplied: true, StickyAnchorSequence: 2, StickyRunCount: 1, Winner: ref(second),
			StickySnapshot: &types.DispatchStickySnapshotV1{XLastRecordWinner: &types.DispatchStickySnapshotV1_LastRecordWinner{LastRecordWinner: pool[last].OperatorAddress}, AnchorSequence: 1, AnchorHeight: 100, RunCount: 3},
			Rounds:         []*types.DispatchRoundV1{{Attempts: []*types.DispatchAttemptV1{{Rank: 0, Member: ref(last)}, {Rank: 1, Member: ref(second)}}}},
		}
	}
	wrong := func(record types.DispatchRecordState, params types.TaskParamsV1) bool {
		in := dispatchDrawInputs{roster: pool, first: pool, pool: pool, params: params}
		expected, sticky, err := dispatchExpectedOrder("chain", record, pool, pool, dispatchClasses{}, params, 2)
		require.NoError(t, err)
		return dispatchDrawIsWrong(record, 2, 0, in, expected, sticky)
	}
	honest := claimed(next)
	require.False(t, wrong(honest, params))
	for name, lower := range map[string]func(*types.DispatchParamsV1){
		"window": func(p *types.DispatchParamsV1) { p.StickyWindowBlocks = 7 },
		"orders": func(p *types.DispatchParamsV1) { p.StickyMaxOrders = 3 },
	} {
		t.Run(name, func(t *testing.T) {
			lowered := params
			lower(&lowered.Dispatch)
			require.True(t, wrong(honest, lowered), "without the change")
			require.False(t, wrong(honest, claimedStickyParams(honest, lowered)))
			assigned := claimed(order[1])
			require.True(t, wrong(assigned, claimedStickyParams(assigned, lowered)))
			nobody := claimed(next)
			nobody.StickySnapshot = &types.DispatchStickySnapshotV1{}
			require.True(t, wrong(nobody, claimedStickyParams(nobody, lowered)))
			unclaimed := claimed(next)
			unclaimed.StickyApplied = false
			require.Equal(t, lowered, claimedStickyParams(unclaimed, lowered))
			require.True(t, wrong(withoutUnclaimedSticky(unclaimed), lowered), "promoted without a claim")
		})
	}
}

// An order sent again after a failed round has a new signature and so another task
// hash. The reject of the earlier round still answers a skip challenge on it, one
// the record does not hold does not.
func TestRejectOfAnEarlierRoundAnswersASkipChallenge(t *testing.T) {
	for _, rule5 := range []bool{false, true} {
		t.Run(fmt.Sprint("rule5=", rule5), func(t *testing.T) {
			f := newDispatchFixture(t)
			order := f.signedOrder(t, 0, f.delegateKey)
			if rule5 {
				f, _ = newFeeRule5DispatchFixture(t)
				order = f.feeRule5Order(t, 0, 0)
			}
			entry, reject := f.rejectedEntryOf(t, order, func(r *types.DispatchRejectV1) { r.TaskHash = bytes32(0x77) })
			result, err := f.recordEntry(entry)
			require.NoError(t, err)
			require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, result.Status, result.String())
			server := NewMsgServerImpl(f.keeper)
			opened, err := server.ChallengeDispatchSkip(f.ctx, &types.MsgChallengeDispatchSkip{TaskId: entry.Record.TaskId, AttemptRank: 0, ChallengerAddress: f.owner})
			require.NoError(t, err)
			answer := func(r *types.DispatchRejectV1) error {
				_, err := server.RespondDispatchChallenge(f.ctx, &types.MsgRespondDispatchChallenge{ChallengeId: opened.Challenge.ChallengeId, ResponderAddress: f.hub.builders[0], Response: &types.MsgRespondDispatchChallenge_Reject{Reject: r}})
				return err
			}
			other := *reject
			other.TaskHash, other.ServiceSignature = bytes32(0x78), nil
			signDispatchTestMaterial(t, dispatchRejectMessageName, &other, f.hub.keys[reject.Member.OperatorAddress], func(s []byte) { other.ServiceSignature = s })
			require.Error(t, answer(&other))
			if rule5 {
				require.NoError(t, answer(reject))
			} else {
				require.Error(t, answer(reject), "older orders are judged as before")
			}
		})
	}
}

// An order found dispatched twice before it was recorded earns no emission when a
// clean record of it follows. Another gateway's record of the same order is not
// touched, and the row goes when no record can come any more.
func TestDoubleDispatchBeforeTheRecordBarsEmission(t *testing.T) {
	f, stub := newFeeRule5DispatchFixture(t)
	entry := f.entry(t, f.feeRule5Order(t, 0, 0), f.hub.builders[0])
	double := *entry.Record
	round := *entry.Record.Rounds[0]
	second := *round.Attempts[0]
	second.Rank, second.DispatchTicketHash = 1, bytes32(0x94)
	round.Attempts = append(append([]*types.DispatchAttemptV1(nil), round.Attempts...), &second)
	double.Rounds = []*types.DispatchRoundV1{&round}
	double.BuilderServiceSignature = nil
	signDispatchTestMaterial(t, dispatchRecordMessageName, &double, f.hub.keys[double.BuilderAddress], func(s []byte) { double.BuilderServiceSignature = s })
	response, err := NewMsgServerImpl(f.keeper).ChallengeDispatchDoubleDispatch(f.ctx, &types.MsgChallengeDispatchDoubleDispatch{Order: entry.SignedOrder, Record: &double, ChallengerAddress: f.owner})
	require.NoError(t, err)
	require.Equal(t, types.DispatchChallengeStatusV1_DISPATCH_CHALLENGE_STATUS_V1_UPHELD, response.Challenge.Status)
	for builder, want := range map[string]bool{f.hub.builders[0]: true, f.hub.builders[1]: false} {
		barred, err := f.keeper.barredFromEmission(f.ctx, entry.Record.TaskId, builder)
		require.NoError(t, err)
		require.Equal(t, want, barred)
	}
	result, err := f.recordEntry(entry)
	require.NoError(t, err)
	require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, result.Status, "the order is served and paid")
	require.Equal(t, basisCommercial, basisKind(t, f.keeper, f.ctx, entry.Record.TaskId))

	due := pendingRevocations(t, f.keeper, f.ctx)
	require.Len(t, due, 1)
	require.NoError(t, f.keeper.processRevocations(f.ctx, due[0]-1))
	require.Len(t, pendingRevocations(t, f.keeper, f.ctx), 1)
	require.NoError(t, f.keeper.processRevocations(f.ctx, due[0]))
	require.Empty(t, pendingRevocations(t, f.keeper, f.ctx))
	barred, err := f.keeper.barredFromEmission(f.ctx, entry.Record.TaskId, f.hub.builders[0])
	require.NoError(t, err)
	require.False(t, barred)
	require.NotContains(t, stub.calls, "RevokeOrderFlow")
}

// The row of a barred gateway leaves the renewals of an order another gateway
// recorded alone.
func TestBarredGatewayDoesNotHurtTheOneThatRecorded(t *testing.T) {
	f, _ := newFeeRule5DispatchFixture(t)
	first := f.entry(t, f.feeRule5Order(t, 0, 0), f.hub.builders[0])
	height := uint64(sdk.UnwrapSDKContext(f.ctx).BlockHeight())
	f.keeper.barFromEmission(f.ctx, first.Record.TaskId, f.hub.builders[1], height)
	_, err := f.recordEntry(first)
	require.NoError(t, err)
	require.Equal(t, basisDrawn, basisKind(t, f.keeper, f.ctx, first.Record.TaskId))
	second := f.entry(t, f.feeRule5Order(t, 1, 0), f.hub.builders[0])
	_, err = f.recordEntry(second)
	require.NoError(t, err)
	require.NoError(t, f.keeper.Econ.DispatchBasis.Set(f.ctx, second.Record.TaskId, types.TaskDispatchBasisState{
		TaskId: bytes.Clone(second.Record.TaskId), Kind: basisRenewal, AnchorTaskIdOrZero32: first.Record.TaskId,
	}))
	require.NoError(t, f.keeper.processRevocations(f.ctx, height+1))
	require.Equal(t, basisDrawn, basisKind(t, f.keeper, f.ctx, first.Record.TaskId))
	require.Equal(t, basisRenewal, basisKind(t, f.keeper, f.ctx, second.Record.TaskId))
}

// Fee rule 5 does not come into force with a challenge window that closes before
// anybody can use it.
func TestFeeRule5NeedsLongChallengeWindows(t *testing.T) {
	f, _ := newFeeRule5DispatchFixture(t)
	params, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	params.Dispatch.DispatchChallengeWindowBlocks = types.MinFeeRule5DispatchChallengeWindowBlocks
	params.Dispatch.DispatchChallengeResponseBlocks = types.MinFeeRule5DispatchChallengeResponseBlocks
	require.NoError(t, f.keeper.checkFeeRule5Params(f.ctx, params))
	for _, shorten := range []func(*types.DispatchParamsV1){
		func(p *types.DispatchParamsV1) { p.DispatchChallengeWindowBlocks-- },
		func(p *types.DispatchParamsV1) { p.DispatchChallengeResponseBlocks-- },
	} {
		short := params
		shorten(&short.Dispatch)
		require.ErrorIs(t, f.keeper.checkFeeRule5Params(f.ctx, short), types.ErrFeeRule5Unavailable)
		require.Error(t, f.keeper.initFeeRule5Genesis(f.ctx, types.GenesisState{Params: short}))
		short.Fee.FeeRuleVersion = types.TaskFeeRuleVersionV3
		require.NoError(t, f.keeper.checkFeeRule5Params(f.ctx, short), "an older fee rule keeps its windows")
	}
}
