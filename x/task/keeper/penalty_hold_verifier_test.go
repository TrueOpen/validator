package keeper

import (
	"math/rand"
	"testing"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

const wrongVote = types.V1VerifierFaultKindV1_V1_VERIFIER_FAULT_KIND_V1_WRONG_VOTE

func newVerifierPenaltyFixture(t *testing.T) (f *v1C3Fixture, verifier, review string) {
	t.Helper()
	f = newV1C3Fixture(t)
	verifier, review = c3Addr(0xb1), v1TestAddress(0xc7)
	v := &f.v1Params.Verification
	v.WithdrawHoldMaxBlocks, v.PenaltyLockMaxBlocks, v.CheatReviewAuthority = testHold, testLock, review
	require.NoError(t, f.v1Params.Validate())
	require.NoError(t, f.keeper.Params.Set(f.ctx, f.v1Params))
	f.addVerifier(t, verifier)
	return f, verifier, review
}

func (f *v1C3Fixture) verifierBranch(verifier string, bond uint64) (restore func()) {
	ctx, row := f.ctx, f.c3.rows[verifier]
	cached, _ := sdk.UnwrapSDKContext(ctx).CacheContext()
	f.ctx = sdk.WrapSDKContext(cached)
	f.st.c2.bonds[verifier], f.c3.slashes = bond, nil
	f.bank.balances[v1ModuleAddr(hubtypes.ServiceBondModuleName)] = int64(bond)
	return func() { f.ctx, f.c3.rows[verifier] = ctx, row }
}

func (f *v1C3Fixture) verifierPenalty(t *testing.T, verifier string, bps uint32, height uint64) types.V1VerifierPendingPenaltyState {
	t.Helper()
	_, err := f.keeper.v1QueuePenalty(f.at(int64(height)), verifier, f.taskID, wrongVote, bps, bps == 10_000, f.v1Params, height)
	require.NoError(t, err)
	return f.penalties(t)[0]
}

func (f *v1C3Fixture) resolveVerifier(height uint64, authority string, action types.PendingCheatResolutionActionV1, id uint64) error {
	_, err := f.server.ResolveVerifierPenalty(f.at(int64(height)), &types.MsgResolveVerifierPenalty{PenaltyIds: []uint64{id}, Action: action, Authority: authority})
	return err
}

func (f *v1C3Fixture) verifierTurn(t *testing.T, height uint64) {
	t.Helper()
	require.NoError(t, f.keeper.endVerifierWaits(f.at(int64(height)), f.v1Params, height, 100))
	require.NoError(t, f.keeper.v1RunPenalties(f.at(int64(height)), height))
}

func (f *v1C3Fixture) verifierLock(t *testing.T, verifier string, height uint64) (uint64, bool) {
	t.Helper()
	locked, blocked, err := f.keeper.WorkerWithdrawalLock(f.at(int64(height)), verifier)
	require.NoError(t, err)
	return locked, blocked
}

// The limit of a hold is that of a Worker's effect.
func TestExpiredHoldWithdrawsAVerifierPenalty(t *testing.T) {
	f, verifier, review := newVerifierPenaltyFixture(t)
	r := rand.New(rand.NewSource(11))
	for i := 0; i < 500; i++ {
		restore := f.verifierBranch(verifier, 5_000)
		penalty := f.verifierPenalty(t, verifier, []uint32{2_000, 10_000}[i%2], 1_000)
		id, at := penalty.PenaltyId, 1_000+uint64(r.Intn(int(penalty.ExecuteAtHeight-1_000)))
		setter := []string{f.authority, review}[r.Intn(2)]
		require.NoError(t, f.resolveVerifier(at, setter, actHold, id))
		require.Error(t, f.resolveVerifier(at, review, actExtend, id), "only governance extends")
		end := at + testHold
		if r.Intn(2) == 0 {
			require.NoError(t, f.resolveVerifier(at+uint64(r.Intn(int(testHold))), f.authority, actExtend, id))
			require.Error(t, f.resolveVerifier(at+1, f.authority, actExtend, id), "once")
			f.verifierTurn(t, end)
			require.Len(t, f.penalties(t), 1)
			end += testHold
		}
		f.verifierTurn(t, end-1)
		require.Len(t, f.penalties(t), 1, "a held penalty is never executed")
		_, blocked := f.verifierLock(t, verifier, end-1)
		require.True(t, blocked)
		f.verifierTurn(t, end)
		require.Empty(t, f.penalties(t))
		require.Empty(t, f.c3.slashes)
		_, blocked = f.verifierLock(t, verifier, end)
		require.False(t, blocked)
		answer, err := NewQueryServerImpl(f.keeper).PenaltyHoldCount(f.ctx, &types.QueryPenaltyHoldCountRequest{AuthorityAddress: setter})
		require.NoError(t, err)
		require.Equal(t, uint64(1), answer.Count.ExpiredTotal)
		restore()
	}
	f.v1Params.Verification.CheatReviewAuthority = verifier
	require.NoError(t, f.keeper.Params.Set(f.ctx, f.v1Params))
	penalty := f.verifierPenalty(t, verifier, 2_000, 1_000)
	for _, action := range []types.PendingCheatResolutionActionV1{actHold, actCancel} {
		require.Equal(t, codes.PermissionDenied, status.Code(f.resolveVerifier(1_001, verifier, action, penalty.PenaltyId)), action)
	}
	require.Len(t, f.penalties(t), 1)
	f.v1Params.Verification.WithdrawHoldMaxBlocks, f.v1Params.Verification.PenaltyLockMaxBlocks = 0, 0
	require.NoError(t, f.keeper.Params.Set(f.ctx, f.v1Params))
	require.NoError(t, f.resolveVerifier(1_001, verifier, actCancel, penalty.PenaltyId))
}

// A penalty that cannot be executed keeps its amount only, or all of the bond for a
// limited time. The suspension of the Verifier does not keep it longer.
func TestUnexecutedVerifierPenaltyKeepsItsAmountOnly(t *testing.T) {
	f, verifier, _ := newVerifierPenaltyFixture(t)
	r := rand.New(rand.NewSource(12))
	for i := 0; i < 500; i++ {
		bond := 10_000 + uint64(r.Intn(1_000_000))
		restore := f.verifierBranch(verifier, bond)
		whole, extended := i%2 == 1, r.Intn(2) == 0
		bps := uint32(1 + r.Intn(9_999))
		if whole {
			bps = 10_000
		}
		penalty := f.verifierPenalty(t, verifier, bps, 1_000)
		_, err := f.keeper.v1Suspend(f.at(1_000), verifier, 1_000, 1_000_000)
		require.NoError(t, err)
		id, fixed := penalty.PenaltyId, bond*uint64(bps)/10_000
		require.Equal(t, shared.NewAmount(fixed), *penalty.FixedAmount)

		f.bank.balances[v1ModuleAddr(hubtypes.ServiceBondModuleName)] = 0
		start := penalty.ExecuteAtHeight
		for h := start; h <= start+v1C3RetryBlocks*uint64(types.V1VerifierPenaltyMaxAttempts); h += v1C3RetryBlocks {
			f.verifierTurn(t, h)
		}
		penalty = f.penalties(t)[0]
		require.True(t, penalty.ManualHold)
		require.Equal(t, start, penalty.WaitingSinceHeight)
		require.Error(t, f.resolveVerifier(start+300, f.authority, actHold, id), "no second wait")

		end := start + testHold
		if whole {
			end = start + testLock
			if extended {
				require.NoError(t, f.resolveVerifier(start+300, f.authority, actExtend, id))
				f.verifierTurn(t, end)
				end += testLock
			}
		} else {
			require.Error(t, f.resolveVerifier(start+300, f.authority, actExtend, id))
		}
		_, blocked := f.verifierLock(t, verifier, end-1)
		require.True(t, blocked)
		f.verifierTurn(t, end)
		require.Len(t, f.penalties(t), 1, "it is not withdrawn")
		locked, blocked := f.verifierLock(t, verifier, end)
		require.False(t, blocked)
		if whole {
			require.Zero(t, locked)
		} else {
			require.Equal(t, fixed, locked)
			f.st.c2.bonds[verifier] = locked
		}
		f.bank.balances[v1ModuleAddr(hubtypes.ServiceBondModuleName)] = int64(bond)
		require.NoError(t, f.resolveVerifier(end+7, f.authority, actApply, id))
		require.Equal(t, []c3Slash{{operator: verifier, requested: fixed, applied: fixed}}, f.c3.slashes)
		require.Empty(t, f.penalties(t))
		restore()
	}
}

func TestVerifierWaitSurvivesGenesis(t *testing.T) {
	f, verifier, review := newVerifierPenaltyFixture(t)
	penalty := f.verifierPenalty(t, verifier, 2_000, 1_000)
	require.NoError(t, f.resolveVerifier(1_010, review, actHold, penalty.PenaltyId))
	exported := types.GenesisState{Params: f.v1Params}
	require.NoError(t, f.keeper.exportV1C3Genesis(f.ctx, &exported))
	raw, err := exported.Marshal()
	require.NoError(t, err)
	var restored types.GenesisState
	require.NoError(t, restored.Unmarshal(raw))

	g, _, _ := newVerifierPenaltyFixture(t)
	require.NoError(t, g.keeper.V1C3.EnvClass.Clear(g.ctx, nil))
	require.NoError(t, g.keeper.initV1C3Genesis(g.ctx, restored))
	require.Equal(t, f.penalties(t), g.penalties(t))
	due, err := g.keeper.Penalty.VerifierWaitDue.Has(g.ctx, collections.Join(1_010+testHold, penalty.PenaltyId))
	require.NoError(t, err)
	require.True(t, due)
	g.verifierTurn(t, 1_010+testHold)
	require.Empty(t, g.penalties(t))
}

func TestVerifierPenaltyWithoutLimitsHasNoField(t *testing.T) {
	f := newV1C3Fixture(t)
	verifier := c3Addr(0xb1)
	f.addVerifier(t, verifier)
	penalty := f.verifierPenalty(t, verifier, 2_000, 100)
	require.Nil(t, penalty.FixedAmount)
	require.NoError(t, f.resolveVerifier(110, f.authority, actHold, penalty.PenaltyId))
	require.Error(t, f.resolveVerifier(111, f.authority, actExtend, penalty.PenaltyId))
	f.verifierTurn(t, 1_000_000)
	penalty.ManualHold = true
	require.Equal(t, penalty, f.penalties(t)[0])
}

// A penalty that let go lifts the suspension only. Every other penalty, seat or audit of
// the same address still keeps the bond in until it has its own outcome.
func TestReleasedVerifierPenaltyLeavesTheOtherDuties(t *testing.T) {
	f, verifier, _ := newVerifierPenaltyFixture(t)
	raw, err := f.keeper.v1C3AddrKey("verifier", verifier)
	require.NoError(t, err)
	r := rand.New(rand.NewSource(13))
	for i := 0; i < 400; i++ {
		restore := f.verifierBranch(verifier, 5_000)
		penalty := f.verifierPenalty(t, verifier, []uint32{2_000, 10_000}[r.Intn(2)], 1_000)
		_, err := f.keeper.v1Suspend(f.at(1_000), verifier, 1_000, 1_000_000)
		require.NoError(t, err)
		_, blocked := f.verifierLock(t, verifier, 1_001)
		require.True(t, blocked)
		// The end of its wait, whichever it was.
		require.NoError(t, f.keeper.V1C3.PenaltyDue.Remove(f.ctx, collections.Join(penalty.ExecuteAtHeight, penalty.PenaltyId)))
		penalty.ManualHold, penalty.WaitingSinceHeight = true, 1_000
		penalty.LockReduced, penalty.LockReleased = !penalty.Tombstone, penalty.Tombstone
		require.NoError(t, f.keeper.V1C3.Penalty.Set(f.ctx, penalty.PenaltyId, penalty))
		_, blocked = f.verifierLock(t, verifier, 7_000)
		require.False(t, blocked, "the suspension alone does not keep it")

		switch i % 4 {
		case 0: // Another fault as a Verifier.
			id, err := f.keeper.v1QueuePenalty(f.at(7_000), verifier, f.taskID, wrongVote, 2_000, false, f.v1Params, 7_000)
			require.NoError(t, err)
			_, blocked = f.verifierLock(t, verifier, 7_001)
			require.True(t, blocked)
			require.NoError(t, f.resolveVerifier(7_002, f.authority, actCancel, id))
		case 1: // An open seat.
			seat := collections.Join(raw, types.Hash32Key(bytes32(0x33)))
			require.NoError(t, f.keeper.V1C3.VerifierTaskIdx.Set(f.ctx, seat))
			_, blocked = f.verifierLock(t, verifier, 7_001)
			require.True(t, blocked)
			require.NoError(t, f.keeper.V1C3.VerifierTaskIdx.Remove(f.ctx, seat))
		case 2: // An audit of its own work as a Worker.
			audit := collections.Join(raw, types.Hash32Key(bytes32(0x34)))
			require.NoError(t, f.keeper.V1C2.OpenAudit.Set(f.ctx, audit))
			_, blocked = f.verifierLock(t, verifier, 7_001)
			require.True(t, blocked)
			require.NoError(t, f.keeper.V1C2.OpenAudit.Remove(f.ctx, audit))
		case 3: // A pending effect as a Worker.
			effect := types.PendingCheatEffectState{EffectId: 77, Worker: verifier, ModelId: f.modelID, SlashBps: 500, KeepBatch: true}
			require.NoError(t, f.keeper.V1C2.PendingEffect.Set(f.ctx, effect.EffectId, effect))
			at := collections.Join(raw, effect.EffectId)
			require.NoError(t, f.keeper.V1C2.WorkerPendingIdx.Set(f.ctx, at))
			_, blocked = f.verifierLock(t, verifier, 7_001)
			require.True(t, blocked)
			require.NoError(t, f.keeper.V1C2.WorkerPendingIdx.Remove(f.ctx, at))
		}
		_, blocked = f.verifierLock(t, verifier, 7_003)
		require.False(t, blocked)
		// Role changes ask the strict question.
		open, err := f.keeper.WorkerHasOpenObligations(f.at(7_003), verifier)
		require.NoError(t, err)
		require.True(t, open)
		restore()
	}
}
