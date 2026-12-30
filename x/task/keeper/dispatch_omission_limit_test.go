package keeper

import (
	"bytes"
	"context"
	"math"
	"sort"
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/gogoproto/proto"
	secp "github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/wire/dispatch"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

const omissionKind = shared.DispatchChallengeKindV1_DISPATCH_CHALLENGE_KIND_V1_OMISSION

func limitOmissions(penalties, compensations uint32) func(*types.TaskParamsV1) {
	return func(p *types.TaskParamsV1) {
		p.Dispatch.MaxOmissionPenaltiesPerOrder, p.Dispatch.MaxOmissionCompensationsPerOrder = penalties, compensations
	}
}

// omittedMembers records a task whose roster leaves out count members of the signed
// handraise root, and returns the claim of each. Every one of them ranks before the last
// attempt if entitled is set, and none otherwise.
func omittedMembers(t *testing.T, f *dispatchFixture, count int, entitled bool) (*types.DispatchEntryV1, []*types.MsgChallengeDispatchOmission) {
	t.Helper()
	entry := f.entry(t, f.signedOrder(t, 0, f.delegateKey), f.hub.builders[0])
	type raised struct {
		handraise *types.StandingHandraiseV1
		digest    [32]byte
	}
	var all []raised
	for i, slot := range []uint32{0, 2, 3, 4, 5}[:count] {
		key := secp.PrivKeyFromBytes(bytes32(byte(0x31 + i)))
		address := shared.EVMAddressFromSecp256k1PublicKey(key.PubKey())
		operator, err := f.keeper.addressCodec.BytesToString(address[:])
		require.NoError(t, err)
		extra := f.hub.member
		extra.Slot, extra.OperatorAddress, extra.BindingHash = slot, operator, bytes32(byte(0x71+i))
		f.hub.extraMembers = append(f.hub.extraMembers, extra)
		handraise := &types.StandingHandraiseV1{SchemaVersion: 1, ChainId: "dispatch-test", BuilderAddress: entry.Record.BuilderAddress, Member: &types.CandidateMemberRefV1{CandidatePoolSnapshotId: f.hub.pool.SnapshotId, Slot: slot, SlotVersion: 1, OperatorAddress: operator}, Profiles: []*types.DispatchProfileV1{{ModelId: entry.SignedOrder.Order.ModelId, ProfileVersion: 1}}, FreeSlotCount: 1, IssuedHeight: 121, ExpiryHeight: 180, HandraiseNonce: 1, ServiceAuthorizationNonce: 1}
		signDispatchTestMaterial(t, "task.v1.StandingHandraiseV1", handraise, key, func(s []byte) { handraise.ServiceSignature = s })
		digest, err := dispatchMaterialDigest("task.v1.StandingHandraiseV1", handraise)
		require.NoError(t, err)
		all = append(all, raised{handraise, digest})
	}
	f.hub.pool.ActiveCount = uint32(count) + 1
	sort.Slice(all, func(i, j int) bool { return bytes.Compare(all[i].digest[:], all[j].digest[:]) < 0 })
	leaves := make([][32]byte, count)
	for i, one := range all {
		var err error
		leaves[i], err = dispatch.HandraiseLeafDigest(one.digest, true, uint32(types.AdmitRejectReasonV1_ADMIT_REJECT_REASON_V1_NONE), 0)
		require.NoError(t, err)
	}
	rootHash := dispatch.HandraiseRoot(leaves)
	root := &types.SignedHandraiseRootV1{ServiceAuthorizationNonce: 1, ChainId: "dispatch-test", BuilderAddress: entry.Record.BuilderAddress, RootHeight: 122, RootVersion: 1, LeafCount: uint32(count), Root: rootHash[:]}
	signDispatchTestMaterial(t, dispatchHandraiseRootMessageName, root, f.hub.keys[entry.Record.BuilderAddress], func(s []byte) { root.BuilderServiceSignature = s })
	rootDigest, err := dispatchMaterialDigest(dispatchHandraiseRootMessageName, root)
	require.NoError(t, err)
	entry.Record.Rounds[0].HandraiseRootDigest, entry.WinnerTicket.HandraiseRootDigest = rootDigest[:], rootDigest[:]
	rank := uint32(0)
	if entitled {
		rank = uint32(count) + 1
	}
	entry.Record.Rounds[0].Attempts[0].Rank, entry.WinnerTicket.Rank = rank, rank
	roster := f.committedRoster(t, entry, 0)
	f.record(t, entry)
	requests := make([]*types.MsgChallengeDispatchOmission, count)
	for i, one := range all {
		siblings, err := dispatch.HandraiseProof(leaves, uint32(i))
		require.NoError(t, err)
		proof := &types.HandraiseInclusionProofV1{LeafIndex: uint32(i), Leaf: &types.HandraiseRootLeafV1{Handraise: one.handraise, Admitted: true, AdmitRejectReason: types.AdmitRejectReasonV1_ADMIT_REJECT_REASON_V1_NONE}}
		for _, sibling := range siblings {
			proof.Siblings = append(proof.Siblings, bytes.Clone(sibling[:]))
		}
		absence := &types.DispatchRosterNonInclusionProofV1{}
		if one.handraise.Member.Slot < roster.Members[0].Slot {
			absence.XSuccessor = &types.DispatchRosterNonInclusionProofV1_Successor{Successor: roster.Members[0]}
		} else {
			absence.XPredecessor = &types.DispatchRosterNonInclusionProofV1_Predecessor{Predecessor: roster.Members[0]}
		}
		requests[i] = &types.MsgChallengeDispatchOmission{TaskId: entry.Record.TaskId, Roster: roster, HandraiseRoot: root, InclusionProof: proof, NonInclusionProof: absence, ChallengerAddress: f.owner}
	}
	return entry, requests
}

// omissionUnits is the OMISSION penalty and what a Worker can earn from the task.
func (f *dispatchFixture) omissionUnits(t *testing.T, taskID []byte) (penalty, workerMax uint64) {
	t.Helper()
	params, err := f.keeper.ParamsForTask(f.ctx, taskID)
	require.NoError(t, err)
	for _, policy := range params.Dispatch.DispatchFaultPenaltyByKind {
		if policy.Kind == omissionKind {
			penalty, err = shared.ParseAmount(policy.Amount)
			require.NoError(t, err)
		}
	}
	budget, err := f.keeper.TaskBudget.Get(f.ctx, taskID)
	require.NoError(t, err)
	workerMax, err = shared.ParseAmount(budget.WorkerMax)
	require.NoError(t, err)
	require.NotZero(t, penalty)
	require.NotZero(t, workerMax)
	return penalty, workerMax
}

type omissionResult struct {
	penalty, unfilled, paid           uint64
	penaltyCapped, compensationCapped bool
}

func (f *dispatchFixture) challengeOmission(t *testing.T, request *types.MsgChallengeDispatchOmission) omissionResult {
	t.Helper()
	ctx := sdk.UnwrapSDKContext(f.ctx).WithEventManager(sdk.NewEventManager())
	response, err := NewMsgServerImpl(f.keeper).ChallengeDispatchOmission(ctx, request)
	require.NoError(t, err)
	require.Equal(t, types.DispatchChallengeStatusV1_DISPATCH_CHALLENGE_STATUS_V1_UPHELD, response.Challenge.Status)
	fault, found, err := f.hub.GetDispatchFault(ctx, response.Challenge.BuilderAddress, response.Challenge.GetFaultId())
	require.NoError(t, err)
	require.True(t, found)
	var result omissionResult
	for _, event := range ctx.EventManager().ABCIEvents() {
		if event.Type != proto.MessageName(&types.EventBuilderDispatchFaultRecorded{}) {
			continue
		}
		typed, err := sdk.ParseTypedEvent(event)
		require.NoError(t, err)
		recorded := typed.(*types.EventBuilderDispatchFaultRecorded)
		require.Equal(t, fault.PenaltyAmount, recorded.PenaltyAmount)
		require.Equal(t, fault.CompensatedAmount, recorded.CompensatedAmount)
		result.penaltyCapped, result.compensationCapped = recorded.PenaltyCapped, recorded.CompensationCapped
	}
	for amount, to := range map[*uint64]shared.Amount{&result.penalty: fault.PenaltyAmount, &result.unfilled: fault.UnfilledAmount, &result.paid: fault.CompensatedAmount} {
		*amount, err = shared.ParseAmount(to)
		require.NoError(t, err)
	}
	require.True(t, result.paid == 0 || fault.GetCompensatedWorker() != "")
	require.NoError(t, f.keeper.EnsureDispatchInvariant(ctx))
	return result
}

// Three members left out of one order challenge in one block and in different blocks.
// The charges stop at the limits, each limit by itself, and every challenge is upheld.
func TestOmissionLimitsHoldForAllMembersOfAnOrder(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		penalties, compensations uint32
		wantPenalties, wantPaid  []uint64
	}{
		{"no limit", 0, 0, []uint64{1, 1, 1}, []uint64{1, 1, 1}},
		{"one each", 1, 1, []uint64{1, 0, 0}, []uint64{1, 0, 0}},
		{"used up exactly", 2, 3, []uint64{1, 1, 0}, []uint64{1, 1, 1}},
		{"penalties only", 1, 0, []uint64{1, 0, 0}, []uint64{1, 1, 1}},
		{"compensations only", 0, 2, []uint64{1, 1, 1}, []uint64{1, 1, 0}},
	} {
		for _, blocks := range []int64{0, 1} {
			t.Run(tc.name, func(t *testing.T) {
				f := newDispatchFixture(t, limitOmissions(tc.penalties, tc.compensations))
				entry, requests := omittedMembers(t, f, 3, true)
				penalty, workerMax := f.omissionUnits(t, entry.Record.TaskId)
				for i, request := range requests {
					got := f.challengeOmission(t, request)
					require.Equal(t, omissionResult{
						penalty: tc.wantPenalties[i] * penalty, paid: tc.wantPaid[i] * workerMax,
						penaltyCapped: tc.wantPenalties[i] == 0, compensationCapped: tc.wantPaid[i] == 0,
					}, got, "challenge %d", i)
					f.ctx = sdk.WrapSDKContext(sdk.UnwrapSDKContext(f.ctx).WithBlockHeight(sdk.UnwrapSDKContext(f.ctx).BlockHeight() + blocks))
				}
				// A member is charged for once, whoever submits it and with or without
				// something left.
				again := *requests[2]
				again.ChallengerAddress = f.worker
				_, err := NewMsgServerImpl(f.keeper).ChallengeDispatchOmission(f.ctx, &again)
				require.Error(t, err)
			})
		}
	}
}

// What the Builder account could not pay is left for the next member.
func TestOmissionLimitsCountWhatWasPaid(t *testing.T) {
	f := newDispatchFixture(t, limitOmissions(1, 1))
	entry, requests := omittedMembers(t, f, 3, true)
	penalty, workerMax := f.omissionUnits(t, entry.Record.TaskId)
	balance := workerMax - 1
	f.hub.faultBalance = &balance
	require.Equal(t, omissionResult{paid: workerMax - 1, unfilled: penalty}, f.challengeOmission(t, requests[0]))
	balance = 10 * (penalty + workerMax)
	require.Equal(t, omissionResult{paid: 1, penalty: penalty, compensationCapped: true}, f.challengeOmission(t, requests[1]))
	require.Equal(t, omissionResult{penaltyCapped: true, compensationCapped: true}, f.challengeOmission(t, requests[2]))
}

// A member that would not have been asked is owed nothing. Its challenge uses the
// penalty and leaves the compensation, and is not marked as compensated less.
func TestOmissionWithoutAVictimLeavesTheCompensation(t *testing.T) {
	f := newDispatchFixture(t, limitOmissions(1, 1))
	entry, requests := omittedMembers(t, f, 2, false)
	penalty, workerMax := f.omissionUnits(t, entry.Record.TaskId)
	require.Equal(t, omissionResult{penalty: penalty}, f.challengeOmission(t, requests[0]))
	row := types.DispatchChallengeState{Kind: omissionKind, TaskId: entry.Record.TaskId, BuilderAddress: entry.Record.BuilderAddress}
	params, err := f.keeper.ParamsForTask(f.ctx, entry.Record.TaskId)
	require.NoError(t, err)
	left, err := f.keeper.limitOmissionCharge(f.ctx, row, omissionCharge{penalty: penalty, compensation: workerMax}, params.Dispatch)
	require.NoError(t, err)
	require.Equal(t, omissionCharge{compensation: workerMax, penaltyCapped: true}, left)
}

// The rounds of an order count together. Another order, another kind of challenge and
// neighbouring keys do not count.
func TestOmissionLimitsCountOneOrderOverItsRounds(t *testing.T) {
	f := newDispatchFixture(t)
	builder, taskID := f.hub.builders[0], bytes32(0xff)
	charge := omissionCharge{penalty: 10, compensation: 100}
	id := byte(0)
	uphold := func(kind shared.DispatchChallengeKindV1, task []byte, round uint32) {
		id++
		row := types.DispatchChallengeState{Kind: kind, TaskId: task, BuilderAddress: builder,
			XDispatchRound:         &types.DispatchChallengeState_DispatchRound{DispatchRound: round},
			XVictimOperatorAddress: &types.DispatchChallengeState_VictimOperatorAddress{VictimOperatorAddress: f.worker}}
		scope, err := f.keeper.dispatchUpheldScopeKey(row)
		require.NoError(t, err)
		require.NoError(t, f.keeper.DispatchUpheldScope.Set(f.ctx, scope, bytes32(id)))
		_, _, err = f.hub.ApplyDispatchFault(f.ctx, hubtypes.DispatchFaultRequest{Penalty: charge.penalty, Compensation: charge.compensation, Fault: hubtypes.DispatchFaultState{BuilderAddress: builder, FaultId: bytes32(id), Kind: kind, TaskId: task}})
		require.NoError(t, err)
	}
	limited := func(penalties, compensations uint32, charge omissionCharge) omissionCharge {
		got, err := f.keeper.limitOmissionCharge(f.ctx, types.DispatchChallengeState{Kind: omissionKind, TaskId: taskID, BuilderAddress: builder}, charge, types.DispatchParamsV1{MaxOmissionPenaltiesPerOrder: penalties, MaxOmissionCompensationsPerOrder: compensations})
		require.NoError(t, err)
		return got
	}
	uphold(omissionKind, bytes32(0xfe), 0)
	uphold(shared.DispatchChallengeKindV1_DISPATCH_CHALLENGE_KIND_V1_SKIP, taskID, 0)
	require.Equal(t, charge, limited(1, 1, charge))
	uphold(omissionKind, taskID, 0)
	require.Equal(t, omissionCharge{penaltyCapped: true, compensationCapped: true}, limited(1, 1, charge))
	require.Equal(t, charge, limited(2, 2, charge))
	uphold(omissionKind, taskID, math.MaxUint32)
	require.Equal(t, omissionCharge{penaltyCapped: true, compensationCapped: true}, limited(2, 2, charge))
	require.Equal(t, charge, limited(3, 3, charge))
	require.Equal(t, charge, limited(0, 0, charge))

	// A limit whose amount does not fit is as good as none.
	large := omissionCharge{penalty: math.MaxUint64 - 20, compensation: 100}
	require.Equal(t, omissionCharge{penalty: large.penalty, compensation: 100}, limited(1_000, 3, large))
}

// A task keeps the limits it was recorded with.
func TestOmissionLimitsAreThoseOfTheTask(t *testing.T) {
	f := newDispatchFixture(t, limitOmissions(1, 1))
	entry, requests := omittedMembers(t, f, 2, true)
	penalty, workerMax := f.omissionUnits(t, entry.Record.TaskId)
	f.bumpTaskParams(t, limitOmissions(0, 0))
	require.Equal(t, omissionResult{penalty: penalty, paid: workerMax}, f.challengeOmission(t, requests[0]))
	require.Equal(t, omissionResult{penaltyCapped: true, compensationCapped: true}, f.challengeOmission(t, requests[1]))
}

// Without a limit no earlier charge is read, so a challenge uses the gas it did.
func TestOmissionWithoutLimitsReadsNothing(t *testing.T) {
	gas := func(penalties, compensations uint32) uint64 {
		f := newDispatchFixture(t)
		row := types.DispatchChallengeState{Kind: omissionKind, TaskId: bytes32(1), BuilderAddress: f.hub.builders[0]}
		before := sdk.UnwrapSDKContext(f.ctx).GasMeter().GasConsumed()
		_, err := f.keeper.limitOmissionCharge(f.ctx, row, omissionCharge{penalty: 1}, types.DispatchParamsV1{MaxOmissionPenaltiesPerOrder: penalties, MaxOmissionCompensationsPerOrder: compensations})
		require.NoError(t, err)
		return sdk.UnwrapSDKContext(f.ctx).GasMeter().GasConsumed() - before
	}
	require.Zero(t, gas(0, 0))
	require.NotZero(t, gas(1, 0))
	require.NotZero(t, gas(0, 1))
}

// importTestHub knows the task references a genesis import asks for.
type importTestHub struct{ *dispatchTestHub }

func (importTestHub) HasCandidatePoolTaskRef(context.Context, []byte, []byte) (bool, error) {
	return true, nil
}

func (importTestHub) HasBuilderSetTaskRef(context.Context, []byte, string) (bool, error) {
	return true, nil
}

func (h importTestHub) GetParameterBucketVersion(ctx context.Context, kind shared.BucketKind, key string, version uint64) (hubtypes.ParameterBucketVersionState, error) {
	row, err := h.dispatchTestHub.GetParameterBucketVersion(ctx, kind, key, version)
	row.BucketKind, row.BucketKey, row.Version = kind, key, version
	row.SchemaVersion, row.TaskRefCount = hubtypes.ParameterBucketSchemaVersionV1, 1
	return row, err
}

// The count goes on after a genesis export and import. An omission challenge is no
// dispatch claim: it leaves no row in the claim index.
func TestOmissionLimitsSurviveGenesis(t *testing.T) {
	f := newDispatchFixture(t, limitOmissions(1, 1))
	_, requests := omittedMembers(t, f, 2, true)
	f.challengeOmission(t, requests[0])
	require.Zero(t, f.claimWorkerRows(t))
	genesis, err := f.keeper.ExportGenesis(f.ctx)
	require.NoError(t, err)
	faultID := genesis.DispatchChallenges[0].GetFaultId()
	fault, found, err := f.hub.GetDispatchFault(f.ctx, "", faultID)
	require.NoError(t, err)
	require.True(t, found)

	fresh := initInternalFixtureWithHub(t, importTestHub{f.hub})
	require.NoError(t, fresh.keeper.Params.Remove(fresh.ctx))
	fresh.ctx = sdk.WrapSDKContext(sdk.UnwrapSDKContext(fresh.ctx).WithChainID("dispatch-test").WithBlockHeight(sdk.UnwrapSDKContext(f.ctx).BlockHeight() + 1))
	require.NoError(t, fresh.keeper.InitGenesis(fresh.ctx, *genesis))
	f.hub.store = fresh.keeper.storeService
	raw, err := fault.Marshal()
	require.NoError(t, err)
	require.NoError(t, f.hub.store.OpenKVStore(fresh.ctx).Set(append([]byte("dispatch-test/fault/"), faultID...), raw))
	f.internalFixture = fresh
	f.keeper.hubKeeper = f.hub
	require.Equal(t, omissionResult{penaltyCapped: true, compensationCapped: true}, f.challengeOmission(t, requests[1]))
}
